package com.agentic.inventory.data.discovery

import android.content.Context
import android.net.nsd.NsdManager
import android.net.nsd.NsdServiceInfo
import android.net.wifi.WifiManager
import android.os.Build
import android.os.ext.SdkExtensions
import androidx.annotation.RequiresApi
import java.net.Inet4Address
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

/** DNS-SD service type the agentic server advertises over mDNS. */
const val AGENTIC_SERVICE_TYPE = "_agentic._tcp"

/**
 * Runtime permission some Android 13+ devices require before NSD
 * discovery returns results. Declared in the manifest with
 * neverForLocation; requested only when the user asks to search,
 * and discovery is still attempted without it (many devices do not
 * need it for NsdManager), so denying it never blocks manual entry.
 */
const val NEARBY_WIFI_DEVICES_PERMISSION = "android.permission.NEARBY_WIFI_DEVICES"

fun needsNearbyWifiPermission(): Boolean = Build.VERSION.SDK_INT >= 33

/** A resolved agentic server found on the local network. */
data class DiscoveredServer(
    val name: String,
    val host: String,
    val port: Int,
    val version: String? = null,
) {
    /** Address to drop into the server-address field, e.g. "http://192.168.1.10:8471". */
    val address: String get() = formatServerAddress(host, port)
    val key: String get() = "$name|$host|$port"
}

/** Formats a host/port as an http origin, bracketing IPv6 literals. */
fun formatServerAddress(host: String, port: Int): String {
    // Drop any IPv6 zone id ("%wlan0"): it is not valid in a URL.
    val clean = host.substringBefore('%').trim().removeSurrounding("[", "]")
    val authority = if (clean.contains(':')) "[$clean]" else clean
    return "http://$authority:$port"
}

data class DiscoveryState(
    val searching: Boolean = false,
    val servers: List<DiscoveredServer> = emptyList(),
    val error: String? = null,
)

/**
 * Discovers agentic servers via Android NSD (mDNS/DNS-SD).
 *
 * Lifecycle is explicit: [start] begins discovery, [stop] ends it
 * and releases the Wi-Fi multicast lock. NSD callbacks arrive on
 * binder threads; all mutable state is guarded by one lock and
 * published through [state]. Resolution uses the API 34+
 * ServiceInfoCallback where available and the older serialised
 * resolveService queue before that (pre-34 Android allows only one
 * resolve at a time).
 */
class ServerDiscovery(context: Context) {

    private val appContext = context.applicationContext
    private val nsdManager =
        appContext.getSystemService(Context.NSD_SERVICE) as? NsdManager

    private val _state = MutableStateFlow(DiscoveryState())
    val state: StateFlow<DiscoveryState> = _state.asStateFlow()

    private val lock = Any()
    private val serversByKey = mutableMapOf<String, DiscoveredServer>()
    // Values are NsdManager.ServiceInfoCallback (API 34+ only);
    // typed as Any so the class loads on older devices.
    private val infoCallbacks = mutableMapOf<String, Any>()
    private val resolveQueue = ArrayDeque<NsdServiceInfo>()
    private var resolving = false
    private var active = false
    private var multicastLock: WifiManager.MulticastLock? = null

    private val discoveryListener = object : NsdManager.DiscoveryListener {
        override fun onDiscoveryStarted(serviceType: String) {
            synchronized(lock) { publish(searching = true, error = null) }
        }

        override fun onDiscoveryStopped(serviceType: String) {
            synchronized(lock) {
                active = false
                publish(searching = false)
            }
            releaseMulticastLock()
        }

        override fun onStartDiscoveryFailed(serviceType: String, errorCode: Int) {
            synchronized(lock) {
                active = false
                publish(
                    searching = false,
                    error = "Discovery could not start (error $errorCode). " +
                        "Check Wi-Fi is on, or enter the address manually.",
                )
            }
            runCatching { nsdManager?.stopServiceDiscovery(this) }
            releaseMulticastLock()
        }

        override fun onStopDiscoveryFailed(serviceType: String, errorCode: Int) {
            synchronized(lock) {
                active = false
                publish(searching = false)
            }
            releaseMulticastLock()
        }

        override fun onServiceFound(serviceInfo: NsdServiceInfo) {
            if (!isAgenticService(serviceInfo)) return
            resolve(serviceInfo)
        }

        override fun onServiceLost(serviceInfo: NsdServiceInfo) {
            val name = serviceInfo.serviceName ?: return
            synchronized(lock) {
                serversByKey.values.removeAll { it.name == name }
                infoCallbacks.remove(name)?.let { callback ->
                    unregisterInfoCallback(callback)
                }
                publish()
            }
        }
    }

    fun start() {
        val manager = nsdManager
        if (manager == null) {
            synchronized(lock) {
                publish(
                    searching = false,
                    error = "Network service discovery is not available on this device. " +
                        "Enter the address manually.",
                )
            }
            return
        }
        synchronized(lock) {
            if (active) return
            active = true
            publish(searching = true, error = null)
        }
        acquireMulticastLock()
        try {
            manager.discoverServices(
                AGENTIC_SERVICE_TYPE,
                NsdManager.PROTOCOL_DNS_SD,
                discoveryListener,
            )
        } catch (e: Exception) {
            // SecurityException on devices that gate NSD behind the
            // nearby-Wi-Fi permission, IllegalArgumentException if a
            // previous session is somehow still registered, etc.
            // Discovery is a convenience: report and let manual
            // entry carry on.
            synchronized(lock) {
                active = false
                publish(
                    searching = false,
                    error = "Discovery could not start: ${e.message ?: e.javaClass.simpleName}. " +
                        "Enter the address manually.",
                )
            }
            releaseMulticastLock()
        }
    }

    fun stop() {
        val callbacks: List<Any>
        synchronized(lock) {
            if (!active && infoCallbacks.isEmpty()) {
                publish(searching = false)
                return
            }
            active = false
            resolveQueue.clear()
            resolving = false
            callbacks = infoCallbacks.values.toList()
            infoCallbacks.clear()
            publish(searching = false)
        }
        callbacks.forEach { unregisterInfoCallback(it) }
        runCatching { nsdManager?.stopServiceDiscovery(discoveryListener) }
        releaseMulticastLock()
    }

    private fun isAgenticService(info: NsdServiceInfo): Boolean {
        // Devices variously report "_agentic._tcp", "_agentic._tcp."
        // or "_agentic._tcp.local.".
        val type = info.serviceType?.trimEnd('.')
            ?.removeSuffix(".local")?.trimEnd('.')
        return type.equals(AGENTIC_SERVICE_TYPE, ignoreCase = true) &&
            !info.serviceName.isNullOrBlank()
    }

    private fun resolve(info: NsdServiceInfo) {
        if (Build.VERSION.SDK_INT >= 34) {
            resolveWithCallback(info)
        } else {
            synchronized(lock) {
                if (resolveQueue.none { it.serviceName == info.serviceName }) {
                    resolveQueue.addLast(info)
                }
            }
            resolveNext()
        }
    }

    @RequiresApi(34)
    private fun resolveWithCallback(info: NsdServiceInfo) {
        val name = info.serviceName ?: return
        val callback = object : NsdManager.ServiceInfoCallback {
            override fun onServiceInfoCallbackRegistrationFailed(errorCode: Int) {
                synchronized(lock) {
                    infoCallbacks.remove(name)
                    publish(
                        error = "Found “$name” but could not read its address " +
                            "(error $errorCode). Enter the address manually.",
                    )
                }
            }

            override fun onServiceUpdated(serviceInfo: NsdServiceInfo) = upsert(serviceInfo)

            override fun onServiceLost() {
                synchronized(lock) {
                    serversByKey.values.removeAll { it.name == name }
                    publish()
                }
            }

            override fun onServiceInfoCallbackUnregistered() = Unit
        }
        synchronized(lock) {
            if (infoCallbacks.containsKey(name)) return
            infoCallbacks[name] = callback
        }
        try {
            nsdManager?.registerServiceInfoCallback(info, appContext.mainExecutor, callback)
        } catch (e: Exception) {
            synchronized(lock) { infoCallbacks.remove(name) }
        }
    }

    @Suppress("DEPRECATION") // resolveService is the pre-API-34 path
    private fun resolveNext() {
        val next: NsdServiceInfo
        synchronized(lock) {
            if (resolving || !active) return
            next = resolveQueue.removeFirstOrNull() ?: return
            resolving = true
        }
        val listener = object : NsdManager.ResolveListener {
            override fun onResolveFailed(serviceInfo: NsdServiceInfo, errorCode: Int) {
                synchronized(lock) { resolving = false }
                resolveNext()
            }

            override fun onServiceResolved(serviceInfo: NsdServiceInfo) {
                upsert(serviceInfo)
                synchronized(lock) { resolving = false }
                resolveNext()
            }
        }
        try {
            nsdManager?.resolveService(next, listener)
        } catch (e: Exception) {
            synchronized(lock) { resolving = false }
            resolveNext()
        }
    }

    private fun upsert(info: NsdServiceInfo) {
        val name = info.serviceName?.takeIf { it.isNotBlank() } ?: return
        val host = hostAddressOf(info) ?: return
        if (info.port !in 1..65535) return
        val version = info.attributes["version"]
            ?.toString(Charsets.UTF_8)?.takeIf { it.isNotBlank() }
        val server = DiscoveredServer(name = name, host = host, port = info.port, version = version)
        synchronized(lock) {
            // A re-resolve of the same instance replaces its old
            // address (e.g. after a DHCP change).
            serversByKey.values.removeAll { it.name == name && it.key != server.key }
            serversByKey[server.key] = server
            publish(error = null)
        }
    }

    private fun unregisterInfoCallback(callback: Any) {
        if (Build.VERSION.SDK_INT >= 34) {
            unregisterInfoCallback34(callback)
        }
    }

    @RequiresApi(34)
    private fun unregisterInfoCallback34(callback: Any) {
        runCatching {
            nsdManager?.unregisterServiceInfoCallback(
                callback as NsdManager.ServiceInfoCallback
            )
        }
    }

    @RequiresApi(34)
    private fun hostAddressOf34(info: NsdServiceInfo): String? {
        val addresses = runCatching { info.hostAddresses }.getOrNull().orEmpty()
        // The server advertises IPv4; prefer it if both appear.
        val chosen = addresses.firstOrNull { it is Inet4Address }
            ?: addresses.firstOrNull()
        return chosen?.hostAddress
    }

    private fun hostAddressOf(info: NsdServiceInfo): String? {
        if (Build.VERSION.SDK_INT >= 34) {
            hostAddressOf34(info)?.let { return it }
        }
        @Suppress("DEPRECATION") // getHost() is the pre-API-34 accessor
        return info.host?.hostAddress
    }

    /** Caller must hold [lock]. */
    private fun publish(searching: Boolean? = null, error: String? = _state.value.error) {
        _state.value = DiscoveryState(
            searching = searching ?: _state.value.searching,
            servers = serversByKey.values.sortedWith(
                compareBy({ it.name.lowercase() }, { it.host }, { it.port })
            ),
            error = error,
        )
    }

    /**
     * Before Tiramisu extension 7 (Android 12 and below, and early
     * Android 13), apps must hold a Wi-Fi multicast lock for NSD to
     * receive mDNS packets; newer systems manage it for foreground
     * apps. The lock is held only while searching.
     */
    private fun acquireMulticastLock() {
        if (!needsMulticastLock()) return
        runCatching {
            val wifi = appContext.getSystemService(Context.WIFI_SERVICE) as? WifiManager
                ?: return
            val multicast = wifi.createMulticastLock("agentic-server-discovery")
            multicast.setReferenceCounted(false)
            multicast.acquire()
            synchronized(lock) { multicastLock = multicast }
        }
    }

    private fun releaseMulticastLock() {
        val multicast = synchronized(lock) {
            val current = multicastLock
            multicastLock = null
            current
        }
        runCatching { if (multicast?.isHeld == true) multicast.release() }
    }

    private fun needsMulticastLock(): Boolean {
        if (Build.VERSION.SDK_INT < 30) return true
        return runCatching {
            SdkExtensions.getExtensionVersion(Build.VERSION_CODES.TIRAMISU) < 7
        }.getOrDefault(true)
    }
}

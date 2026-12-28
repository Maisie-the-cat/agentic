// SPDX-License-Identifier: GPL-3.0-only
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
    /** Address to drop into the server-address field (http origin). */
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
 *
 * Every [start] is a new session with its own generation number and
 * its own discovery listener, and every callback carries the
 * generation it belongs to. [stop] (or a newer [start]) bumps the
 * generation, so a late callback from a dead session — a resolve
 * finishing after the user left, a start-failure arriving after a
 * retry, a service-info registration completing after stop — is
 * recognised as stale and ignored instead of resurrecting
 * discovery, stopping the new session, leaking the multicast lock
 * or publishing servers nobody is looking at any more.
 *
 * mDNS is unauthenticated: any device on the network can advertise
 * this service type under any name. Entries are therefore kept
 * distinct by name+host+port — a second advertiser reusing a name
 * at a different address appears as its own entry rather than
 * silently replacing the first — and the UI warns the user to
 * verify the address before entering their token.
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
    // A resolveService call is in flight. Deliberately NOT cleared
    // by stop(): the platform call is still outstanding, and
    // pre-34 Android allows only one at a time, so a restarted
    // session must wait for its callback (which then kicks the
    // queue for the new session) instead of resolving in parallel
    // and failing with FAILURE_ALREADY_ACTIVE.
    private var resolving = false
    private var active = false
    private var generation = 0
    private var currentListener: NsdManager.DiscoveryListener? = null
    private var multicastLock: WifiManager.MulticastLock? = null
    private var multicastGeneration = -1

    /** Caller must hold [lock]. */
    private fun isCurrent(gen: Int): Boolean = gen == generation && active

    private fun makeDiscoveryListener(
        gen: Int,
    ): NsdManager.DiscoveryListener = object : NsdManager.DiscoveryListener {
        override fun onDiscoveryStarted(serviceType: String) {
            synchronized(lock) {
                if (isCurrent(gen)) publish(searching = true)
            }
        }

        override fun onDiscoveryStopped(serviceType: String) {
            synchronized(lock) {
                if (gen == generation) {
                    active = false
                    currentListener = null
                    publish(searching = false)
                }
            }
            releaseMulticastLock(gen)
        }

        override fun onStartDiscoveryFailed(serviceType: String, errorCode: Int) {
            val current = synchronized(lock) {
                if (gen != generation) {
                    false
                } else {
                    active = false
                    currentListener = null
                    publish(
                        searching = false,
                        error = "Discovery could not start (error $errorCode). " +
                            "Check Wi-Fi is on, or enter the address manually.",
                    )
                    true
                }
            }
            // Only tear down our own session: a stale failure must
            // not stop a newer session that has since started.
            if (current) {
                runCatching { nsdManager?.stopServiceDiscovery(this) }
                releaseMulticastLock(gen)
            }
        }

        override fun onStopDiscoveryFailed(serviceType: String, errorCode: Int) {
            synchronized(lock) {
                if (gen == generation) {
                    active = false
                    currentListener = null
                    publish(
                        searching = false,
                        error = "Discovery could not stop cleanly " +
                            "(error $errorCode). Enter the address manually.",
                    )
                }
            }
            releaseMulticastLock(gen)
        }

        override fun onServiceFound(serviceInfo: NsdServiceInfo) {
            if (!isAgenticService(serviceInfo)) return
            synchronized(lock) { if (!isCurrent(gen)) return }
            resolve(serviceInfo, gen)
        }

        override fun onServiceLost(serviceInfo: NsdServiceInfo) {
            val name = serviceInfo.serviceName ?: return
            val callback: Any?
            synchronized(lock) {
                if (gen != generation) return
                serversByKey.values.removeAll { it.name == name }
                callback = infoCallbacks.remove(name)
                publish()
            }
            // Unregister outside the lock: NSD may call back into
            // us, and holding the lock across binder calls invites
            // deadlock with callbacks waiting on it.
            callback?.let { unregisterInfoCallback(it) }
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
        val gen: Int
        val listener: NsdManager.DiscoveryListener
        synchronized(lock) {
            if (active) return
            generation++
            gen = generation
            active = true
            listener = makeDiscoveryListener(gen)
            currentListener = listener
            publish(searching = true, error = null)
        }
        acquireMulticastLock(gen)
        try {
            manager.discoverServices(
                AGENTIC_SERVICE_TYPE,
                NsdManager.PROTOCOL_DNS_SD,
                listener,
            )
        } catch (e: Exception) {
            // SecurityException on devices that gate NSD behind the
            // nearby-Wi-Fi permission, IllegalArgumentException if a
            // previous session is somehow still registered, etc.
            // Discovery is a convenience: report and let manual
            // entry carry on.
            synchronized(lock) {
                if (gen == generation) {
                    active = false
                    currentListener = null
                    publish(
                        searching = false,
                        error = "Discovery could not start: ${e.message ?: e.javaClass.simpleName}. " +
                            "Enter the address manually.",
                    )
                }
            }
            releaseMulticastLock(gen)
            return
        }
        // stop() raced with registration: it already called
        // stopServiceDiscovery (possibly before the platform had
        // registered this listener), so stop again now that
        // registration has definitely happened.
        val stillCurrent = synchronized(lock) { isCurrent(gen) }
        if (!stillCurrent) {
            runCatching { manager.stopServiceDiscovery(listener) }
            releaseMulticastLock(gen)
        }
    }

    fun stop() {
        val callbacks: List<Any>
        val listener: NsdManager.DiscoveryListener?
        val stoppedGeneration: Int
        synchronized(lock) {
            // Invalidate every outstanding callback from the
            // session being stopped, whatever state it was in.
            stoppedGeneration = generation
            generation++
            active = false
            resolveQueue.clear()
            // resolving stays as-is: see its declaration.
            serversByKey.clear()
            callbacks = infoCallbacks.values.toList()
            infoCallbacks.clear()
            listener = currentListener
            currentListener = null
            publish(searching = false, error = null)
        }
        callbacks.forEach { unregisterInfoCallback(it) }
        if (listener != null) {
            runCatching { nsdManager?.stopServiceDiscovery(listener) }
        }
        // Only the stopped session's lock: a session started after
        // this stop must keep its own.
        releaseMulticastLock(stoppedGeneration)
    }

    private fun isAgenticService(info: NsdServiceInfo): Boolean {
        // Devices variously report "_agentic._tcp", "_agentic._tcp."
        // or "_agentic._tcp.local.".
        val type = info.serviceType?.trimEnd('.')
            ?.removeSuffix(".local")?.trimEnd('.')
        return type.equals(AGENTIC_SERVICE_TYPE, ignoreCase = true) &&
            !info.serviceName.isNullOrBlank()
    }

    private fun resolve(info: NsdServiceInfo, gen: Int) {
        if (Build.VERSION.SDK_INT >= 34) {
            resolveWithCallback(info, gen)
        } else {
            synchronized(lock) {
                if (!isCurrent(gen)) return
                if (resolveQueue.none { it.serviceName == info.serviceName }) {
                    resolveQueue.addLast(info)
                }
            }
            resolveNext()
        }
    }

    @RequiresApi(34)
    private fun resolveWithCallback(info: NsdServiceInfo, gen: Int) {
        val name = info.serviceName ?: return
        val callback = object : NsdManager.ServiceInfoCallback {
            override fun onServiceInfoCallbackRegistrationFailed(errorCode: Int) {
                synchronized(lock) {
                    // Only remove our own registration, never a
                    // newer session's callback for the same name.
                    if (infoCallbacks[name] === this) {
                        infoCallbacks.remove(name)
                    }
                    if (isCurrent(gen)) {
                        publishResolveError(name, "error $errorCode")
                    }
                }
            }

            override fun onServiceUpdated(serviceInfo: NsdServiceInfo) =
                upsert(serviceInfo, gen)

            override fun onServiceLost() {
                synchronized(lock) {
                    if (!isCurrent(gen)) return
                    serversByKey.values.removeAll { it.name == name }
                    publish()
                }
            }

            override fun onServiceInfoCallbackUnregistered() = Unit
        }
        synchronized(lock) {
            if (!isCurrent(gen) || infoCallbacks.containsKey(name)) return
            infoCallbacks[name] = callback
        }
        try {
            nsdManager?.registerServiceInfoCallback(info, appContext.mainExecutor, callback)
        } catch (e: Exception) {
            synchronized(lock) {
                if (infoCallbacks[name] === callback) {
                    infoCallbacks.remove(name)
                }
                if (isCurrent(gen)) {
                    publishResolveError(
                        name, e.message ?: e.javaClass.simpleName,
                    )
                }
            }
            return
        }
        // stop() raced with registration and unregistered a
        // callback the platform had not registered yet; now that
        // registration has happened, unregister for real if this
        // session is no longer current.
        val stillRegistered = synchronized(lock) {
            isCurrent(gen) && infoCallbacks[name] === callback
        }
        if (!stillRegistered) {
            synchronized(lock) {
                if (infoCallbacks[name] === callback) {
                    infoCallbacks.remove(name)
                }
            }
            unregisterInfoCallback(callback)
        }
    }

    @Suppress("DEPRECATION") // resolveService is the pre-API-34 path
    private fun resolveNext() {
        while (true) {
            val next: NsdServiceInfo
            val gen: Int
            synchronized(lock) {
                if (resolving || !active) return
                next = resolveQueue.removeFirstOrNull() ?: return
                resolving = true
                gen = generation
            }
            val name = next.serviceName.orEmpty()
            val listener = object : NsdManager.ResolveListener {
                override fun onResolveFailed(
                    serviceInfo: NsdServiceInfo,
                    errorCode: Int,
                ) {
                    synchronized(lock) {
                        resolving = false
                        if (isCurrent(gen)) {
                            publishResolveError(name, "error $errorCode")
                        }
                    }
                    resolveNext()
                }

                override fun onServiceResolved(serviceInfo: NsdServiceInfo) {
                    upsert(serviceInfo, gen)
                    synchronized(lock) { resolving = false }
                    resolveNext()
                }
            }
            try {
                nsdManager?.resolveService(next, listener)
                return
            } catch (e: Exception) {
                synchronized(lock) {
                    resolving = false
                    if (isCurrent(gen)) {
                        publishResolveError(
                            name, e.message ?: e.javaClass.simpleName,
                        )
                    }
                }
                // Loop for the next queued service instead of
                // recursing once per synchronous failure.
            }
        }
    }

    private fun upsert(info: NsdServiceInfo, gen: Int) {
        val name = info.serviceName?.takeIf { it.isNotBlank() } ?: return
        val host = hostAddressOf(info)
        if (host == null || info.port !in 1..65535) {
            synchronized(lock) {
                if (isCurrent(gen)) {
                    publishResolveError(name, "no usable address")
                }
            }
            return
        }
        // TXT data is attacker-controlled on a shared network; cap
        // what reaches the UI.
        val version = info.attributes["version"]
            ?.toString(Charsets.UTF_8)?.takeIf { it.isNotBlank() }
            ?.take(32)
        val server = DiscoveredServer(name = name, host = host, port = info.port, version = version)
        synchronized(lock) {
            if (!isCurrent(gen)) return
            // Distinct name+host+port entries stay distinct: a
            // second advertiser reusing this name at another
            // address (spoof, or a stale pre-DHCP-change address)
            // must not silently replace the first. The user picks
            // by address, with the UI's verification warning;
            // onServiceLost removes by name when it goes away.
            serversByKey[server.key] = server
            publish(error = null)
        }
    }

    /**
     * Surface a resolve/registration failure instead of silently
     * showing an empty list — but only when nothing has been found
     * yet, so one broken advertiser does not mask working servers.
     * Caller must hold [lock].
     */
    private fun publishResolveError(name: String, detail: String) {
        if (serversByKey.isEmpty()) {
            publish(
                error = "Found \u201C$name\u201D but could not read its address " +
                    "($detail). Enter the address manually.",
            )
        } else {
            publish()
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
    private fun acquireMulticastLock(gen: Int) {
        if (!needsMulticastLock()) return
        val multicast = runCatching {
            val wifi = appContext.getSystemService(Context.WIFI_SERVICE) as? WifiManager
                ?: return
            wifi.createMulticastLock("agentic-server-discovery").apply {
                setReferenceCounted(false)
                acquire()
            }
        }.getOrNull() ?: return
        val keep = synchronized(lock) {
            when {
                // Stopped (or superseded) while acquiring: do not
                // store a held lock nobody will release.
                !isCurrent(gen) -> false
                // A lock is already held (previous session's, not
                // yet released): keep that one, adopt it for this
                // session, and drop the duplicate just acquired.
                multicastLock != null -> {
                    multicastGeneration = gen
                    false
                }
                else -> {
                    multicastLock = multicast
                    multicastGeneration = gen
                    true
                }
            }
        }
        if (!keep) {
            runCatching { if (multicast.isHeld) multicast.release() }
        }
    }

    /** Release the multicast lock only if it belongs to [gen]. */
    private fun releaseMulticastLock(gen: Int) {
        val multicast = synchronized(lock) {
            if (multicastGeneration != gen) {
                null
            } else {
                val current = multicastLock
                multicastLock = null
                multicastGeneration = -1
                current
            }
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

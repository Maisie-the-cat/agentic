package com.agentic.inventory.ui.components

import android.content.pm.PackageManager
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.key
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.core.content.ContextCompat
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.agentic.inventory.data.discovery.DiscoveredServer
import com.agentic.inventory.data.discovery.NEARBY_WIFI_DEVICES_PERMISSION
import com.agentic.inventory.data.discovery.ServerDiscovery
import com.agentic.inventory.data.discovery.needsNearbyWifiPermission
import com.agentic.inventory.ui.theme.Spacing

/**
 * Local-network server discovery (mDNS/DNS-SD via Android NSD),
 * reusable wherever a server address is entered. Found servers are
 * listed by name and address; tapping one asks the user to verify
 * the address, then calls [onSelect] with it to fill the field.
 *
 * mDNS is unauthenticated — anyone on the network can advertise a
 * server under any name — so the section warns about that up front
 * and again in the confirmation, and same-name entries at
 * different addresses are listed distinctly by address. The token
 * must only be entered once the address is verified as the user's
 * own server; discovery alone proves nothing about who answered.
 *
 * Searching starts automatically when no runtime permission is
 * needed (or it is already granted). On Android 13+ the nearby
 * Wi-Fi permission is requested only when the user taps search;
 * denying it leaves manual entry — and a best-effort search —
 * available. Discovery stops when this leaves composition.
 */
@Composable
fun ServerDiscoverySection(
    onSelect: (String) -> Unit,
    modifier: Modifier = Modifier,
) {
    val context = LocalContext.current
    val discovery = remember { ServerDiscovery(context) }
    val state by discovery.state.collectAsStateWithLifecycle()
    var permissionGranted by remember {
        mutableStateOf(
            !needsNearbyWifiPermission() ||
                ContextCompat.checkSelfPermission(
                    context,
                    NEARBY_WIFI_DEVICES_PERMISSION,
                ) == PackageManager.PERMISSION_GRANTED
        )
    }
    var permissionDenied by remember { mutableStateOf(false) }
    var pendingServer by remember { mutableStateOf<DiscoveredServer?>(null) }

    val permissionLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.RequestPermission()
    ) { granted ->
        permissionGranted = granted
        permissionDenied = !granted
        if (granted) discovery.start()
    }

    LaunchedEffect(discovery) {
        if (permissionGranted) discovery.start()
    }
    DisposableEffect(discovery) {
        onDispose { discovery.stop() }
    }

    Column(modifier.fillMaxWidth()) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text(
                "Find your server",
                style = MaterialTheme.typography.titleMedium,
                modifier = Modifier.weight(1f),
            )
            if (state.searching) {
                CircularProgressIndicator(
                    modifier = Modifier.size(18.dp),
                    strokeWidth = 2.dp,
                )
            }
        }
        Spacer(Modifier.height(Spacing.xs))
        Text(
            "Servers running on your home network appear here. " +
                "Tap one to fill in its address — you still need its access token.",
            style = MaterialTheme.typography.bodyMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        Spacer(Modifier.height(Spacing.xs))
        Text(
            "Discovery is not authenticated: anyone on your network " +
                "can advertise a server with any name. Check the " +
                "address really is your server's before entering " +
                "your access token.",
            style = MaterialTheme.typography.bodyMedium,
            color = MaterialTheme.colorScheme.error,
        )

        if (state.stale && state.servers.isNotEmpty()) {
            Spacer(Modifier.height(Spacing.xs))
            Text(
                "Found in an earlier search — these addresses may " +
                    "be out of date. Search again to refresh.",
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }

        state.servers.forEach { server ->
            // Keyed by name+host+port: same-name advertisers at
            // different addresses are distinct entries, shown
            // distinctly so the user can tell them apart.
            key(server.key) {
                Spacer(Modifier.height(Spacing.sm))
                DiscoveredServerCard(server) { pendingServer = server }
            }
        }

        when {
            state.error != null -> {
                Spacer(Modifier.height(Spacing.sm))
                Text(
                    state.error.orEmpty(),
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.error,
                )
                Spacer(Modifier.height(Spacing.sm))
                OutlinedButton(
                    onClick = {
                        if (permissionGranted) {
                            discovery.start()
                        } else {
                            permissionLauncher.launch(NEARBY_WIFI_DEVICES_PERMISSION)
                        }
                    },
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.fillMaxWidth(),
                ) { Text("Search again") }
            }
            !permissionGranted && permissionDenied -> {
                Spacer(Modifier.height(Spacing.sm))
                Text(
                    "Nearby Wi-Fi permission was denied, so discovery may not " +
                        "find anything. You can type the server address above, " +
                        "grant the permission, or try searching anyway — some " +
                        "phones do not need it.",
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Spacer(Modifier.height(Spacing.sm))
                OutlinedButton(
                    onClick = { permissionLauncher.launch(NEARBY_WIFI_DEVICES_PERMISSION) },
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.fillMaxWidth(),
                ) { Text("Grant permission and search") }
                TextButton(
                    onClick = { discovery.start() },
                    modifier = Modifier.fillMaxWidth(),
                ) { Text("Search anyway") }
            }
            !permissionGranted -> {
                Spacer(Modifier.height(Spacing.sm))
                OutlinedButton(
                    onClick = { permissionLauncher.launch(NEARBY_WIFI_DEVICES_PERMISSION) },
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.fillMaxWidth(),
                ) { Text("Find server on my network") }
                Text(
                    "Android asks for nearby Wi-Fi permission to look for " +
                        "servers. It is only used for this search.",
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            !state.searching && permissionGranted -> {
                Spacer(Modifier.height(Spacing.sm))
                OutlinedButton(
                    onClick = { discovery.start() },
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.fillMaxWidth(),
                ) { Text("Search again") }
            }
            state.searching && state.servers.isEmpty() -> {
                Spacer(Modifier.height(Spacing.sm))
                Text(
                    "Searching your local network… Make sure the server is " +
                        "running with LAN access (agentic serve --addr " +
                        "${listOf(0, 0, 0, 0).joinToString(".")}:8471) " +
                        "and this phone is on the same Wi-Fi.",
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
    }

    pendingServer?.let { server ->
        AlertDialog(
            onDismissRequest = { pendingServer = null },
            title = { Text("Use this server address?") },
            text = {
                Text(
                    "\u201C${server.name}\u201D at ${server.address}.\n\n" +
                        "Discovery is not authenticated, so this " +
                        "could be another device on your network " +
                        "using that name. Only continue if this " +
                        "address matches your own server — your " +
                        "access token will be sent to it.",
                )
            },
            confirmButton = {
                TextButton(
                    onClick = {
                        pendingServer = null
                        onSelect(server.address)
                    },
                ) { Text("Use this address") }
            },
            dismissButton = {
                TextButton(onClick = { pendingServer = null }) {
                    Text("Cancel")
                }
            },
        )
    }
}

@Composable
private fun DiscoveredServerCard(server: DiscoveredServer, onClick: () -> Unit) {
    Card(
        onClick = onClick,
        shape = RoundedCornerShape(16.dp),
        colors = CardDefaults.cardColors(
            containerColor = MaterialTheme.colorScheme.surfaceVariant
        ),
        modifier = Modifier
            .fillMaxWidth()
            .semantics(mergeDescendants = true) {
                contentDescription =
                    "Use server ${server.name} at ${server.host} port ${server.port}"
            },
    ) {
        Column(Modifier.padding(horizontal = Spacing.lg, vertical = Spacing.md)) {
            Text(
                server.name,
                style = MaterialTheme.typography.titleMedium,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                buildString {
                    append("${server.host}:${server.port}")
                    server.version?.let { append(" · version $it") }
                },
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

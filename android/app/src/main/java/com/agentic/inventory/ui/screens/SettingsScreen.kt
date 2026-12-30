package com.agentic.inventory.ui.screens

import com.agentic.inventory.ui.icons.AppIcons

import android.content.Context
import android.content.ContextWrapper
import android.content.Intent
import android.provider.Settings as AndroidSettings
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.LocationOn
import androidx.compose.material3.Button
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.IconButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Switch
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.fragment.app.FragmentActivity
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.input.VisualTransformation
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.ui.unit.dp
import androidx.core.content.FileProvider
import com.agentic.inventory.ui.components.SectionTitle
import com.agentic.inventory.ui.theme.Spacing
import com.agentic.inventory.data.api.EXAMPLE_SERVER_IP
import com.agentic.inventory.data.api.normaliseBaseUrl
import com.agentic.inventory.security.AppLockAuth
import com.agentic.inventory.security.AppLockAvailability
import com.agentic.inventory.security.AppLockSession
import com.agentic.inventory.security.AppLockTimeout
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import android.net.Uri
import com.agentic.inventory.data.repository.ImporterSettings
import com.agentic.inventory.viewmodels.SettingsViewModel
import com.agentic.inventory.data.wear.WearSettingsSender
import androidx.compose.runtime.rememberCoroutineScope
import kotlinx.coroutines.launch
import java.io.File

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun SettingsScreen(
    viewModel: SettingsViewModel,
    appLockSession: AppLockSession,
    onManageCategories: () -> Unit,
    onManageLocations: () -> Unit,
    onOpenReports: () -> Unit,
) {
    val settings by viewModel.settings.collectAsStateWithLifecycle()
    val appLock by viewModel.appLockSettings.collectAsStateWithLifecycle()
    val message by viewModel.message.collectAsStateWithLifecycle()
    val busy by viewModel.busy.collectAsStateWithLifecycle()
    val context = LocalContext.current
    androidx.compose.runtime.LaunchedEffect(Unit) { viewModel.clearMessage() }

    // Whether this device can satisfy an app lock right now. Refreshed
    // on resume so returning from Android Settings after enrolling a
    // fingerprint / setting a PIN updates the section immediately.
    var appLockAvailability by remember {
        mutableStateOf(AppLockAuth.availability(context))
    }
    var appLockMessage by remember { mutableStateOf<String?>(null) }
    var appLockBusy by remember { mutableStateOf(false) }
    val lifecycleOwner = LocalLifecycleOwner.current
    DisposableEffect(lifecycleOwner) {
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_RESUME) {
                appLockAvailability = AppLockAuth.availability(context)
            }
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
    }

    fun onAppLockToggle(wantEnabled: Boolean) {
        if (appLockBusy) return
        val availability = AppLockAuth.availability(context)
        appLockAvailability = availability
        if (!wantEnabled && availability != AppLockAvailability.AVAILABLE) {
            // Disabling normally requires a successful prompt (below).
            // The one exception: authentication is *permanently*
            // impossible (enrolment removed / no hardware) and this
            // session was already unlocked by a successful prompt —
            // otherwise a broken sensor would make the lock
            // impossible to turn off from inside, and the next launch
            // would be a clear-data recovery. Temporary
            // unavailability (e.g. lockout after failed attempts) is
            // NOT an exception: that state can be manufactured.
            if (availability != AppLockAvailability.TEMPORARILY_UNAVAILABLE &&
                appLockSession.unlocked.value
            ) {
                appLockMessage =
                    "App lock turned off without a prompt because " +
                        "this device cannot authenticate right now. " +
                        "Set up a screen lock or biometric before " +
                        "turning it on again."
                viewModel.setAppLockEnabled(false)
            } else {
                appLockMessage =
                    availability.explanation() +
                        " App lock stays on until you can confirm " +
                        "it's you."
            }
            return
        }
        // Never enable a lock the device cannot satisfy: that would
        // lock the user out. The section below explains what to set
        // up first.
        if (wantEnabled && availability != AppLockAvailability.AVAILABLE) return
        val activity = context.findFragmentActivity()
        if (activity == null) {
            appLockMessage =
                "Couldn't show the unlock prompt here, so app lock " +
                    "stays ${if (wantEnabled) "off" else "on"}."
            return
        }
        // Both directions require a successful prompt: enabling
        // proves the user can get back in, and disabling proves the
        // person holding the (unlocked) phone is its owner, not
        // someone permanently removing the protection.
        appLockBusy = true
        appLockMessage = null
        val shown = AppLockAuth.authenticate(
            activity = activity,
            title = if (wantEnabled) "Turn on app lock" else "Turn off app lock",
            subtitle = "Confirm it's you to " +
                (if (wantEnabled) "protect the app" else "remove app lock"),
            onSuccess = {
                appLockBusy = false
                // This session is authenticated; enabling must not
                // lock the user out of the screen they are on.
                appLockSession.markUnlocked(android.os.SystemClock.elapsedRealtime())
                viewModel.setAppLockEnabled(wantEnabled)
            },
            onError = { error ->
                appLockBusy = false
                // Enrolment may have changed under the prompt;
                // refresh so the explanation below is current.
                appLockAvailability = AppLockAuth.availability(context)
                appLockMessage = "$error App lock stays " +
                    (if (wantEnabled) "off." else "on.")
            },
        )
        if (!shown) {
            appLockBusy = false
            appLockMessage =
                "Couldn't show the unlock prompt on this device, " +
                    "so app lock stays " +
                    (if (wantEnabled) "off." else "on.")
        }
    }

    fun onAppLockTimeoutChange(timeout: AppLockTimeout) {
        if (appLockBusy || appLock?.timeout == timeout) return
        // Lengthening (or any change to) the re-lock timeout while
        // the lock is on requires the same proof as disabling:
        // otherwise anyone holding the unlocked phone within the
        // window could quietly extend it.
        val activity = context.findFragmentActivity()
        if (activity == null ||
            AppLockAuth.availability(context) != AppLockAvailability.AVAILABLE
        ) {
            appLockMessage =
                "Confirm it's you to change the app-lock timeout."
            return
        }
        appLockBusy = true
        val shown = AppLockAuth.authenticate(
            activity = activity,
            title = "Change app-lock timeout",
            subtitle = "Confirm it's you",
            onSuccess = {
                appLockBusy = false
                // Authenticated session; also restarts the
                // split-screen unfocused clock (see AppLock.kt).
                appLockSession.markUnlocked(
                    android.os.SystemClock.elapsedRealtime()
                )
                viewModel.setAppLockTimeout(timeout)
            },
            onError = { error ->
                appLockBusy = false
                appLockMessage = "$error Timeout unchanged."
            },
        )
        if (!shown) {
            appLockBusy = false
            appLockMessage =
                "Couldn't show the unlock prompt, so the timeout " +
                    "is unchanged."
        }
    }

    var url by rememberSaveable(settings.baseUrl) { mutableStateOf(settings.baseUrl) }
    // Not rememberSaveable: saved instance state hits disk, and the
    // plaintext token must not. (URL is not secret and stays saveable.)
    var token by remember(settings.token) { mutableStateOf(settings.token) }
    var tokenVisible by remember { mutableStateOf(false) }
    val urlValid = url.isBlank() || normaliseBaseUrl(url) != null

    fun shareExport(file: File) {
        val uri = FileProvider.getUriForFile(
            context,
            context.packageName + ".fileprovider",
            file,
        )
        val intent = Intent(Intent.ACTION_SEND).apply {
            type = if (file.extension == "csv") "text/csv" else "application/json"
            putExtra(Intent.EXTRA_STREAM, uri)
            clipData = android.content.ClipData.newUri(
                context.contentResolver, "inventory export", uri,
            )
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        }
        context.startActivity(Intent.createChooser(intent, "Share inventory export"))
    }

    Scaffold(
        topBar = { TopAppBar(title = { Text("Settings") }) },
    ) { padding ->
        Column(
            Modifier
                .fillMaxSize()
                .padding(padding)
                .verticalScroll(rememberScrollState())
                .padding(horizontal = Spacing.lg)
        ) {
            SectionTitle("Server")
            OutlinedTextField(
                value = url,
                onValueChange = { url = it },
                label = { Text("Server IP address") },
                placeholder = { Text(EXAMPLE_SERVER_IP) },
                singleLine = true,
                isError = !urlValid,
                supportingText = if (!urlValid) {
                    { Text("Enter an IP like $EXAMPLE_SERVER_IP (port 8471 assumed), or a full address") }
                } else {
                    null
                },
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri),
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth(),
            )
            Spacer(Modifier.height(Spacing.md))
            OutlinedTextField(
                value = token,
                onValueChange = { token = it },
                label = { Text("Access token") },
                singleLine = true,
                visualTransformation = if (tokenVisible) {
                    VisualTransformation.None
                } else {
                    PasswordVisualTransformation()
                },
                trailingIcon = {
                    IconButton(onClick = { tokenVisible = !tokenVisible }) {
                        Icon(
                            if (tokenVisible) {
                                AppIcons.VisibilityOff
                            } else {
                                AppIcons.Visibility
                            },
                            contentDescription = if (tokenVisible) {
                                "Hide token"
                            } else {
                                "Show token"
                            },
                        )
                    }
                },
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Password),
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth(),
            )
            Spacer(Modifier.height(Spacing.md))
            Row(Modifier.fillMaxWidth()) {
                OutlinedButton(
                    onClick = { viewModel.test(url, token) },
                    enabled = !busy && url.isNotBlank() && urlValid && token.isNotBlank(),
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.weight(1f).height(52.dp),
                ) { Text("Test") }
                Spacer(Modifier.size(Spacing.md))
                Button(
                    onClick = { viewModel.saveAndSync(url, token) },
                    enabled = !busy && url.isNotBlank() && urlValid && token.isNotBlank(),
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.weight(1f).height(52.dp),
                ) { Text("Save & sync") }
            }
            if (message != null) {
                Spacer(Modifier.height(Spacing.md))
                Text(message!!, style = MaterialTheme.typography.bodyLarge)
            }

            SectionTitle("Wear OS watch")
            Text(
                "Send this phone's saved server address and token to " +
                    "the Agentic watch app over the Wearable Data Layer. " +
                    "This only happens when you tap the button — " +
                    "settings are never synced automatically, because " +
                    "the token is included. The watch stores it " +
                    "Keystore-encrypted; you can also type the server " +
                    "and token on the watch itself instead. Save & " +
                    "sync first if you have just changed them.",
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Spacer(Modifier.height(Spacing.md))
            var wearMessage by remember { mutableStateOf<String?>(null) }
            var wearBusy by remember { mutableStateOf(false) }
            val wearScope = rememberCoroutineScope()
            OutlinedButton(
                onClick = {
                    wearBusy = true
                    wearMessage = null
                    wearScope.launch {
                        wearMessage = when (
                            val result = WearSettingsSender.send(context, settings)
                        ) {
                            is WearSettingsSender.Result.Sent ->
                                "Sent to ${result.watchCount} watch" +
                                    if (result.watchCount == 1) "." else "es."
                            is WearSettingsSender.Result.Failed -> result.message
                        }
                        wearBusy = false
                    }
                },
                enabled = !wearBusy && settings.isConfigured,
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth().height(52.dp),
            ) { Text(if (wearBusy) "Sending…" else "Send to watch") }
            if (wearMessage != null) {
                Spacer(Modifier.height(Spacing.md))
                Text(wearMessage!!, style = MaterialTheme.typography.bodyLarge)
            }

            SectionTitle("Appearance")
            RadioOption("Dark (default)", settings.darkTheme == true) {
                viewModel.setDarkTheme(true)
            }
            RadioOption("Light (warm cream)", settings.darkTheme == false) {
                viewModel.setDarkTheme(false)
            }
            RadioOption("Follow system", settings.darkTheme == null) {
                viewModel.setDarkTheme(null)
            }

            SectionTitle("App lock")
            Row(
                Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Column(Modifier.weight(1f)) {
                    Text(
                        "Require unlock to open the app",
                        style = MaterialTheme.typography.bodyLarge,
                    )
                    Text(
                        "Off by default. When on, opening the app — and " +
                            "returning to it after the timeout below — " +
                            "asks for your fingerprint, face, or " +
                            "screen-lock PIN, pattern or password. " +
                            "Screenshots and the recents thumbnail " +
                            "are blocked while it's on, and in " +
                            "split-screen the timeout also applies " +
                            "while this app's pane is unfocused. " +
                            "This locks the app's screens; it doesn't " +
                            "add encryption beyond Android's app " +
                            "storage and the Keystore-encrypted token.",
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                Switch(
                    checked = appLock?.enabled == true,
                    // Null = still loading the persisted choice.
                    enabled = appLock != null && !appLockBusy,
                    onCheckedChange = { onAppLockToggle(it) },
                )
            }
            if (appLockMessage != null) {
                Spacer(Modifier.height(Spacing.md))
                Text(
                    appLockMessage!!,
                    style = MaterialTheme.typography.bodyLarge,
                    color = MaterialTheme.colorScheme.error,
                )
            }
            if (appLock?.enabled == true) {
                Spacer(Modifier.height(Spacing.md))
                Text(
                    "Lock again after leaving the app:",
                    style = MaterialTheme.typography.bodyLarge,
                )
                AppLockTimeout.entries.forEach { timeout ->
                    RadioOption(timeout.label, appLock?.timeout == timeout) {
                        onAppLockTimeoutChange(timeout)
                    }
                }
            }
            if (appLockAvailability != AppLockAvailability.AVAILABLE) {
                Spacer(Modifier.height(Spacing.md))
                Text(
                    appLockAvailability.explanation(),
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Spacer(Modifier.height(Spacing.md))
                OutlinedButton(
                    onClick = {
                        val opened = runCatching {
                            context.startActivity(
                                Intent(AndroidSettings.ACTION_SECURITY_SETTINGS)
                            )
                        }.isSuccess
                        if (!opened) {
                            appLockMessage =
                                "Couldn't open Android Settings on " +
                                    "this device. Open Settings, then " +
                                    "Security, to set up a screen lock."
                        }
                    },
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.fillMaxWidth().height(52.dp),
                ) { Text("Open Android security settings") }
            }

            SectionTitle("Barcode lookup")
            Row(
                Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Column(Modifier.weight(1f)) {
                    Text(
                        "Look up book details by ISBN",
                        style = MaterialTheme.typography.bodyLarge,
                    )
                    Text(
                        "Off by default. When on, scanning a book sends its " +
                            "ISBN (only the ISBN) to Open Library, or Google " +
                            "Books if Open Library has no match, to suggest " +
                            "title/author/cover. Nothing else is sent.",
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                Switch(
                    checked = settings.isbnLookupEnabled,
                    onCheckedChange = { viewModel.setIsbnLookupEnabled(it) },
                )
            }

            SectionTitle("Organise")
            OutlinedButton(
                onClick = onManageCategories,
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth().height(56.dp),
            ) {
                Icon(AppIcons.Category, contentDescription = null)
                Spacer(Modifier.size(Spacing.sm))
                Text("Categories")
            }
            Spacer(Modifier.height(Spacing.md))
            OutlinedButton(
                onClick = onManageLocations,
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth().height(56.dp),
            ) {
                Icon(Icons.Filled.LocationOn, contentDescription = null)
                Spacer(Modifier.size(Spacing.sm))
                Text("Locations")
            }

            SectionTitle("Crash reports")
            Text(
                "Optional, off by default. If the app crashes, a report " +
                    "scrubbed for recognised token/password shapes can " +
                    "be sent to your own server, where you can read or " +
                    "delete it. Scrubbing cannot catch everything, so " +
                    "treat reports as potentially sensitive.",
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Spacer(Modifier.height(Spacing.md))
            OutlinedButton(
                onClick = onOpenReports,
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth().height(56.dp),
            ) {
                Text("Crash reports")
            }

            SectionTitle("Import")
            ImportSection(viewModel, busy)

            SectionTitle("Export")
            Text(
                "Download the whole inventory from the server and share or save it.",
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Spacer(Modifier.height(Spacing.md))
            Row(Modifier.fillMaxWidth()) {
                OutlinedButton(
                    onClick = { viewModel.export("json") { shareExport(it) } },
                    enabled = !busy,
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.weight(1f).height(52.dp),
                ) {
                    Icon(AppIcons.Download, contentDescription = null)
                    Spacer(Modifier.size(Spacing.sm))
                    Text("JSON")
                }
                Spacer(Modifier.size(Spacing.md))
                OutlinedButton(
                    onClick = { viewModel.export("csv") { shareExport(it) } },
                    enabled = !busy,
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.weight(1f).height(52.dp),
                ) {
                    Icon(AppIcons.Download, contentDescription = null)
                    Spacer(Modifier.size(Spacing.sm))
                    Text("CSV")
                }
            }
            Spacer(Modifier.height(Spacing.xxl))
        }
    }
}

/**
 * Library importers. Credentials are entered here, stored
 * Keystore-encrypted on this device, and sent only to their own
 * service — never to the agentic server. Steam sign-in is OpenID
 * in the browser; the app never sees the Steam password.
 */
@Composable
private fun ImportSection(viewModel: SettingsViewModel, busy: Boolean) {
    val saved by viewModel.importerSettings.collectAsStateWithLifecycle()
    val context = LocalContext.current
    // Secrets are not rememberSaveable: saved instance state hits disk.
    var steamKey by remember(saved.steamApiKey) { mutableStateOf(saved.steamApiKey) }
    var steamId by remember(saved.steamId) { mutableStateOf(saved.steamId) }
    var discogsUser by remember(saved.discogsUsername) { mutableStateOf(saved.discogsUsername) }
    var discogsToken by remember(saved.discogsToken) { mutableStateOf(saved.discogsToken) }
    var traktUser by remember(saved.traktUsername) { mutableStateOf(saved.traktUsername) }
    var traktClient by remember(saved.traktClientId) { mutableStateOf(saved.traktClientId) }

    fun current() = ImporterSettings(
        steamApiKey = steamKey, steamId = steamId,
        discogsToken = discogsToken, discogsUsername = discogsUser,
        traktClientId = traktClient, traktUsername = traktUser,
    )

    val csvScope = rememberCoroutineScope()
    fun readCsv(uri: Uri?, goodreads: Boolean) {
        if (uri == null) return
        // Bounded read off the UI thread: the picked file is
        // user/third-party data of arbitrary size, and readBytes()
        // on the main thread both froze the UI and could OOM.
        csvScope.launch {
            val limit =
                com.agentic.inventory.data.importers.ImportParsers.MAX_CSV_CHARS
            val result = runCatching {
                kotlinx.coroutines.withContext(kotlinx.coroutines.Dispatchers.IO) {
                    context.contentResolver.openInputStream(uri)?.use { input ->
                        val out = java.io.ByteArrayOutputStream()
                        val buffer = ByteArray(64 * 1024)
                        var total = 0
                        while (true) {
                            val read = input.read(buffer)
                            if (read < 0) break
                            total += read
                            require(total <= limit) {
                                "That CSV is over the " +
                                    "${limit / (1024 * 1024)} MiB import " +
                                    "limit. Split it and import in parts."
                            }
                            out.write(buffer, 0, read)
                        }
                        out.toString(Charsets.UTF_8.name())
                    }
                }
            }
            result.onSuccess { text ->
                if (text.isNullOrBlank()) {
                    viewModel.reportError("That CSV file was empty.")
                } else {
                    viewModel.importCsv(text, goodreads)
                }
            }.onFailure { t ->
                if (t is kotlinx.coroutines.CancellationException) throw t
                viewModel.reportError(
                    t.message ?: "Couldn't read that CSV file."
                )
            }
        }
    }
    val goodreadsPicker = rememberLauncherForActivityResult(
        ActivityResultContracts.OpenDocument()
    ) { readCsv(it, goodreads = true) }
    val csvPicker = rememberLauncherForActivityResult(
        ActivityResultContracts.OpenDocument()
    ) { readCsv(it, goodreads = false) }

    Text(
        "Import games, books, music and films you already own. " +
            "Re-running an import skips items already present. " +
            "Keys stay encrypted on this device and go only to " +
            "their own service, never to your agentic server.",
        style = MaterialTheme.typography.bodyMedium,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
    )
    Spacer(Modifier.height(Spacing.md))

    Text("Steam games", style = MaterialTheme.typography.titleMedium)
    Text(
        "Sign in on Steam's own page (the app never sees your " +
            "password), then import with your Steam Web API key " +
            "from steamcommunity.com/dev/apikey. Your profile and " +
            "game details must be visible to the API.",
        style = MaterialTheme.typography.bodyMedium,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
    )
    Spacer(Modifier.height(Spacing.sm))
    OutlinedButton(
        onClick = {
            viewModel.beginSteamAuth { url ->
                context.startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(url)))
            }
        },
        enabled = !busy,
        shape = RoundedCornerShape(16.dp),
        modifier = Modifier.fillMaxWidth().height(52.dp),
    ) { Text(if (steamId.isBlank()) "Sign in with Steam" else "Steam connected — sign in again") }
    Spacer(Modifier.height(Spacing.sm))
    ImportField(steamId, { steamId = it }, "SteamID64", secret = false)
    ImportField(steamKey, { steamKey = it }, "Steam Web API key", secret = true)
    Button(
        onClick = { viewModel.importSteam(current()) },
        enabled = !busy,
        shape = RoundedCornerShape(16.dp),
        modifier = Modifier.fillMaxWidth().height(52.dp),
    ) { Text("Import Steam games") }
    Spacer(Modifier.height(Spacing.lg))

    Text("Goodreads books", style = MaterialTheme.typography.titleMedium)
    Text(
        "Goodreads retired its API for new developers, so this " +
            "reads the official export: on goodreads.com, My Books " +
            "→ Import and export → Export Library, then pick the CSV.",
        style = MaterialTheme.typography.bodyMedium,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
    )
    Spacer(Modifier.height(Spacing.sm))
    OutlinedButton(
        onClick = { goodreadsPicker.launch(arrayOf("text/*", "application/octet-stream")) },
        enabled = !busy,
        shape = RoundedCornerShape(16.dp),
        modifier = Modifier.fillMaxWidth().height(52.dp),
    ) { Text("Import Goodreads CSV") }
    Spacer(Modifier.height(Spacing.lg))

    Text("Discogs music", style = MaterialTheme.typography.titleMedium)
    Text(
        "Personal access token from discogs.com/settings/developers.",
        style = MaterialTheme.typography.bodyMedium,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
    )
    Spacer(Modifier.height(Spacing.sm))
    ImportField(discogsUser, { discogsUser = it }, "Discogs username", secret = false)
    ImportField(discogsToken, { discogsToken = it }, "Discogs token", secret = true)
    Button(
        onClick = { viewModel.importDiscogs(current()) },
        enabled = !busy,
        shape = RoundedCornerShape(16.dp),
        modifier = Modifier.fillMaxWidth().height(52.dp),
    ) { Text("Import Discogs collection") }
    Spacer(Modifier.height(Spacing.lg))

    Text("Trakt films & TV", style = MaterialTheme.typography.titleMedium)
    Text(
        "Client ID from a free Trakt API app at " +
            "trakt.tv/oauth/applications. Imports a public " +
            "collection; private collections are not supported.",
        style = MaterialTheme.typography.bodyMedium,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
    )
    Spacer(Modifier.height(Spacing.sm))
    ImportField(traktUser, { traktUser = it }, "Trakt username", secret = false)
    ImportField(traktClient, { traktClient = it }, "Trakt client ID", secret = true)
    Button(
        onClick = { viewModel.importTrakt(current()) },
        enabled = !busy,
        shape = RoundedCornerShape(16.dp),
        modifier = Modifier.fillMaxWidth().height(52.dp),
    ) { Text("Import Trakt collection") }
    Spacer(Modifier.height(Spacing.lg))

    Text("Generic CSV", style = MaterialTheme.typography.titleMedium)
    Text(
        "Any CSV with a title column; creator, category, format, " +
            "platform, notes, rating, isbn, barcode and tags " +
            "columns are recognised when present.",
        style = MaterialTheme.typography.bodyMedium,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
    )
    Spacer(Modifier.height(Spacing.sm))
    OutlinedButton(
        onClick = { csvPicker.launch(arrayOf("text/*", "application/octet-stream")) },
        enabled = !busy,
        shape = RoundedCornerShape(16.dp),
        modifier = Modifier.fillMaxWidth().height(52.dp),
    ) { Text("Import CSV file") }
}

@Composable
private fun ImportField(
    value: String,
    onChange: (String) -> Unit,
    label: String,
    secret: Boolean,
) {
    OutlinedTextField(
        value = value,
        onValueChange = onChange,
        label = { Text(label) },
        singleLine = true,
        visualTransformation = if (secret) {
            PasswordVisualTransformation()
        } else {
            VisualTransformation.None
        },
        keyboardOptions = KeyboardOptions(
            keyboardType = if (secret) KeyboardType.Password else KeyboardType.Text
        ),
        shape = RoundedCornerShape(16.dp),
        modifier = Modifier.fillMaxWidth().padding(bottom = Spacing.sm),
    )
}

/** Unwrap Compose's context to the hosting FragmentActivity, if any. */
private fun Context.findFragmentActivity(): FragmentActivity? {
    var current: Context? = this
    while (current is ContextWrapper) {
        if (current is FragmentActivity) return current
        current = current.baseContext
    }
    return current as? FragmentActivity
}

@Composable
private fun RadioOption(label: String, selected: Boolean, onClick: () -> Unit) {
    Row(
        Modifier
            .fillMaxWidth()
            .selectable(selected = selected, role = Role.RadioButton, onClick = onClick)
            .padding(vertical = Spacing.sm),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        RadioButton(selected = selected, onClick = onClick)
        Text(
            label,
            style = MaterialTheme.typography.bodyLarge,
            modifier = Modifier.padding(start = Spacing.sm),
        )
    }
}

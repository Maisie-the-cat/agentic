// SPDX-License-Identifier: GPL-3.0-only
package com.agentic.inventory

import com.agentic.inventory.ui.icons.AppIcons

import android.app.Application
import android.net.ConnectivityManager
import android.net.Network
import android.net.Uri
import android.os.Bundle
import android.os.SystemClock
import android.view.WindowManager
import androidx.activity.compose.BackHandler
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.fragment.app.FragmentActivity
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Settings
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Icon
import androidx.compose.material3.NavigationBar
import androidx.compose.material3.NavigationBarItem
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.SideEffect
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.lifecycle.viewmodel.compose.viewModel
import androidx.navigation.NavType
import androidx.navigation.compose.NavHost
import androidx.navigation.compose.composable
import androidx.navigation.compose.currentBackStackEntryAsState
import androidx.navigation.compose.rememberNavController
import androidx.navigation.NavGraph.Companion.findStartDestination
import androidx.navigation.navArgument
import androidx.room.Room
import androidx.room.withTransaction
import coil.Coil
import coil.ImageLoader
import com.agentic.inventory.crash.CrashReporter
import com.agentic.inventory.data.api.ApiProvider
import com.agentic.inventory.data.api.SharedHttpClient
import com.agentic.inventory.data.api.boundedResponseInterceptor
import com.agentic.inventory.data.api.guardedNetworkInterceptor
import com.agentic.inventory.data.api.tagOrigin
import com.agentic.inventory.data.api.ServerSettings
import com.agentic.inventory.data.db.InventoryDatabase
import com.agentic.inventory.data.db.MIGRATION_2_3
import com.agentic.inventory.data.repository.InventoryRepository
import com.agentic.inventory.data.repository.SettingsRepository
import com.agentic.inventory.security.AppLockAuth
import com.agentic.inventory.security.AppLockAvailability
import com.agentic.inventory.security.AppLockScreen
import com.agentic.inventory.security.AppLockSession
import com.agentic.inventory.security.AppLockSettings
import com.agentic.inventory.ui.screens.CategoriesScreen
import com.agentic.inventory.ui.screens.ItemDetailScreen
import com.agentic.inventory.ui.screens.ItemEditScreen
import com.agentic.inventory.ui.screens.LibraryScreen
import com.agentic.inventory.ui.screens.LoansScreen
import com.agentic.inventory.ui.screens.LocationsScreen
import com.agentic.inventory.ui.screens.ReportsScreen
import com.agentic.inventory.ui.screens.ScanScreen
import com.agentic.inventory.ui.screens.SettingsScreen
import com.agentic.inventory.ui.screens.SetupScreen
import com.agentic.inventory.ui.screens.StatsScreen
import com.agentic.inventory.ui.screens.ToolsScreen
import com.agentic.inventory.ui.theme.InventoryTheme
import com.agentic.inventory.viewmodels.AppContainer
import com.agentic.inventory.viewmodels.ItemViewModel
import com.agentic.inventory.viewmodels.LibraryViewModel
import com.agentic.inventory.viewmodels.LoansViewModel
import com.agentic.inventory.viewmodels.ManageViewModel
import com.agentic.inventory.viewmodels.ScanViewModel
import com.agentic.inventory.viewmodels.SettingsViewModel
import com.agentic.inventory.viewmodels.StatsViewModel
import com.agentic.inventory.viewmodels.ToolsViewModel
import java.io.File
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

class InventoryApplication : Application() {
    lateinit var container: AppContainer
        private set
    lateinit var apiProvider: ApiProvider
        private set

    override fun onCreate() {
        super.onCreate()
        val settingsRepository = SettingsRepository(this)
        // Crash capture first, so early startup crashes are queued
        // too. Reports are scrubbed and queued locally; they upload
        // only if the user opted in (Settings -> Crash reports).
        val crashReporter = CrashReporter.create(
            this,
            settings = { settingsRepository.current() },
            // Synchronous mirror, readable on the crashing thread:
            // stamps each queued report with its server so it is
            // never uploaded to a different one configured later.
            serverIdentity = { settingsRepository.cachedServerBaseUrl() },
        )
        crashReporter.install()
        apiProvider = ApiProvider { settingsRepository.current() }
        val db = Room.databaseBuilder(this, InventoryDatabase::class.java, "inventory.db")
            // Wishlist (v3) is device-local user data, not cache:
            // migrate it properly. Destructive fallback remains only
            // for unknown future jumps, where the cache tables are
            // server truth anyway.
            .addMigrations(MIGRATION_2_3)
            .fallbackToDestructiveMigration()
            .build()
        val repository = InventoryRepository(
            db.items(), db.categories(), db.locations(), apiProvider,
            cacheIdentity = {
                val current = settingsRepository.current()
                settingsRepository.cacheOwnerFor(current.baseUrl, current.token)
            },
            storedCacheIdentity = { settingsRepository.cacheOwner() },
            storeCacheIdentity = { settingsRepository.setCacheOwner(it) },
            clearExternalCaches = {
                // Cover choices and Coil's memory/disk image caches
                // belong to the previous server's ids/photos.
                settingsRepository.clearCoverPhotos()
                // Plaintext exports of the previous server's
                // inventory must not linger shareable under the
                // new server either.
                withContext(Dispatchers.IO) {
                    File(cacheDir, "exports").listFiles()
                        ?.forEach { it.delete() }
                }
                withContext(Dispatchers.IO) {
                    val loader = Coil.imageLoader(this@InventoryApplication)
                    loader.memoryCache?.clear()
                    loader.diskCache?.clear()
                }
            },
            runInTransaction = { block -> db.withTransaction { block() } },
            wishlistDao = db.wishlist(),
            storedSyncCursor = { owner -> settingsRepository.syncCursor(owner) },
            storeSyncCursor = { owner, cursor ->
                settingsRepository.setSyncCursor(owner, cursor)
            },
        )
        container = AppContainer(
            settingsRepository = settingsRepository,
            repository = repository,
            exportDir = File(cacheDir, "exports"),
            crashReporter = crashReporter,
        )

        // Coil loads photos from GET /api/v1/photos/{id}, which needs the
        // same Bearer token as the API. Host check and token come from
        // one atomic credentials snapshot, so a server change can never
        // pair the new host with the old token (or vice versa). The
        // client shares the app-wide OkHttp pool, and cleartext is
        // restricted to the configured server origin.
        Coil.setImageLoader(
            ImageLoader.Builder(this)
                .okHttpClient {
                    SharedHttpClient.newBuilder()
                        .addInterceptor { chain ->
                            val header = apiProvider.photoAuthHeader(
                                chain.request().url.toString()
                            )
                            // Tag the exact origin (scheme/host/port)
                            // so a redirect to another port/service
                            // on the same host strips the token.
                            val builder = chain.request().newBuilder()
                                .tagOrigin(chain.request().url)
                            if (header != null) {
                                builder.header("Authorization", header)
                            }
                            chain.proceed(builder.build())
                        }
                        .addNetworkInterceptor(
                            guardedNetworkInterceptor {
                                apiProvider.allowedHttpOrigin()
                            }
                        )
                        // Photos are capped at 10 MB by the server;
                        // refuse unbounded image bodies.
                        .addNetworkInterceptor(
                            boundedResponseInterceptor(16L * 1024 * 1024)
                        )
                        .build()
                }
                .build()
        )

        // Offline-banner recovery: when connectivity returns, resync
        // (which clears the offline flag on success) instead of leaving
        // the banner up until the user manually refreshes.
        val appScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        appScope.launch {
            // Sweep stale camera originals / downloaded covers left
            // by process death mid-flow (EXIF/GPS must not
            // accumulate in cache). Age-gated so a pending edit
            // restored after process death keeps its cover.
            runCatching {
                val cutoff = System.currentTimeMillis() - 24 * 60 * 60 * 1000L
                File(cacheDir, "camera").listFiles()
                    ?.filter { it.lastModified() < cutoff }
                    ?.forEach { it.delete() }
                cacheDir.listFiles()
                    ?.filter {
                        it.name.startsWith("isbn-cover-") &&
                            it.lastModified() < cutoff
                    }
                    ?.forEach { it.delete() }
            }
            // Loan reminders: refresh alarms from the cache on every
            // start (they are also rescheduled after reboot and
            // whenever the library changes; see LoanReminders).
            runCatching {
                com.agentic.inventory.reminders.LoanReminders
                    .scheduleFromCache(this@InventoryApplication)
            }
            runCatching {
                if (settingsRepository.current().isConfigured) {
                    // Lambda, not a sampled Boolean: the opt-in is
                    // re-checked before every queued report.
                    crashReporter.uploadQueued {
                        settingsRepository.crashReportingEnabledNow()
                    }
                }
            }
        }
        // Debounced recovery sync: network flapping (Wi-Fi roam,
        // captive portal) must not storm the server; the repository
        // also coalesces concurrent sync() calls into one run.
        var recoveryJob: kotlinx.coroutines.Job? = null
        runCatching {
            val connectivity =
                getSystemService(ConnectivityManager::class.java)
            connectivity?.registerDefaultNetworkCallback(
                object : ConnectivityManager.NetworkCallback() {
                    override fun onAvailable(network: Network) {
                        recoveryJob?.cancel()
                        recoveryJob = appScope.launch {
                            kotlinx.coroutines.delay(2_000)
                            // Not while the app lock is engaged: the
                            // inventory (and its launch sync) runs
                            // when the user unlocks.
                            val locked = settingsRepository
                                .appLockEnabledCached() &&
                                !container.appLockSession.unlocked.value
                            if (!locked &&
                                settingsRepository.current().isConfigured
                            ) {
                                repository.sync()
                            }
                        }
                    }

                    override fun onLost(network: Network) {
                        recoveryJob?.cancel()
                        repository.noteConnectivityLost()
                    }
                }
            )
        }
    }
}

// FragmentActivity (a ComponentActivity subclass) because
// androidx.biometric's BiometricPrompt requires one.
class MainActivity : FragmentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        val app = application as InventoryApplication
        // FLAG_SECURE from the first frame when app lock is on
        // (synchronous mirror), so no recents thumbnail/screenshot
        // can capture even the loading/lock screen before the
        // persisted setting loads; AppLockGate then keeps the flag
        // in step with the setting itself. Inventory is never
        // composed before that setting loads either way.
        if (app.container.settingsRepository.appLockEnabledCached()) {
            window.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
        }
        handleSteamCallback(intent?.data)
        setContent {
            val settings by app.container.settingsRepository.settings
                .collectAsStateWithLifecycle(initialValue = null)
            val appLock by app.container.settingsRepository.appLockSettings
                .collectAsStateWithLifecycle(initialValue = null)
            // Null settings = still loading; dark is the default, so
            // start dark rather than flashing light. Explicit
            // follow-system arrives as darkTheme == null in settings.
            val loaded = settings
            val dark = if (loaded == null) true
                else loaded.darkTheme ?: isSystemInDarkTheme()
            InventoryTheme(darkTheme = dark) {
                val current = settings
                val lockSettings = appLock
                if (current == null || lockSettings == null) {
                    // Wait for the app-lock choice too: composing the
                    // inventory before it loads would flash the
                    // library on a locked start.
                    Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                        CircularProgressIndicator()
                    }
                } else {
                    AppLockGate(app.container, lockSettings, this@MainActivity) { locked ->
                        InventoryApp(app.container, current, locked)
                    }
                }
            }
        }
    }

    /**
     * Split-screen focus tracking for the app lock (see the
     * decision note in AppLock.kt): a visible-but-unfocused pane
     * counts against the lock timeout. Rotation/config-change
     * focus flicker must not start that clock.
     */
    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        if (!hasFocus && isChangingConfigurations) return
        val app = application as InventoryApplication
        app.container.appLockSession.onWindowFocusChanged(
            hasFocus = hasFocus,
            inMultiWindow = isInMultiWindowMode,
            nowElapsedMs = SystemClock.elapsedRealtime(),
        )
    }

    override fun onMultiWindowModeChanged(isInMultiWindowMode: Boolean) {
        super.onMultiWindowModeChanged(isInMultiWindowMode)
        val app = application as InventoryApplication
        app.container.appLockSession.onWindowFocusChanged(
            hasFocus = hasWindowFocus(),
            inMultiWindow = isInMultiWindowMode,
            nowElapsedMs = SystemClock.elapsedRealtime(),
        )
    }

    override fun onNewIntent(intent: android.content.Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        handleSteamCallback(intent.data)
    }

    /**
     * Steam OpenID return (agentic://steam-auth?...). The signed
     * assertion is verified with Steam before anything is stored;
     * only the SteamID64 is kept. A forged deep link fails
     * verification and changes nothing.
     */
    private fun handleSteamCallback(uri: Uri?) {
        if (uri == null || uri.scheme != "agentic" || uri.host != "steam-auth") return
        val params = uri.queryParameterNames.associateWith { name ->
            uri.getQueryParameter(name) ?: ""
        }
        intent?.data = null
        val app = application as InventoryApplication
        CoroutineScope(SupervisorJob() + Dispatchers.IO).launch {
            if (!app.container.settingsRepository.consumeSteamAuthNonce(params["state"])) {
                return@launch
            }
            val steamId = com.agentic.inventory.data.importers.ImporterHttp()
                .verifySteamOpenId(params)
            if (steamId != null) {
                app.container.settingsRepository.saveSteamId(steamId)
            }
        }
    }
}

/**
 * Opt-in app-lock gate around the whole UI (setup included: Settings
 * holds the server token). Locked on cold start when enabled, and
 * re-locked after the chosen timeout in the background. Fail closed:
 * when the device cannot authenticate (no enrolment, temporarily
 * unavailable, the prompt cannot be shown) the lock screen explains
 * and stays locked — temporary unavailability is never a bypass.
 * Recovery is enrolling a screen lock/biometric in Android Settings
 * and unlocking with it, or clearing app data and re-pairing.
 */
@Composable
private fun AppLockGate(
    container: AppContainer,
    lockSettings: AppLockSettings,
    activity: FragmentActivity,
    content: @Composable (locked: Boolean) -> Unit,
) {
    val session = container.appLockSession
    val unlocked by session.unlocked.collectAsStateWithLifecycle()
    val lockError by session.error.collectAsStateWithLifecycle()
    val visibleUnfocusedSince by session
        .visibleUnfocusedSinceElapsedMs.collectAsStateWithLifecycle()
    val locked = lockSettings.enabled && !unlocked

    // Split-screen: lock proactively once the pane has been
    // visible-but-unfocused for the chosen timeout, instead of
    // leaving the inventory readable in the unfocused pane until
    // it is tapped (the ON_STOP background timeout never fires
    // there). Regaining focus clears the clock and cancels this.
    LaunchedEffect(lockSettings, locked, visibleUnfocusedSince) {
        val since = visibleUnfocusedSince ?: return@LaunchedEffect
        if (locked || !lockSettings.enabled) return@LaunchedEffect
        val remainingMs = lockSettings.timeout.seconds * 1_000L -
            (SystemClock.elapsedRealtime() - since)
        if (remainingMs > 0) delay(remainingMs)
        if (session.visibleUnfocusedSinceElapsedMs.value == since &&
            AppLockSession.shouldLockAfterVisibleUnfocused(
                settings = lockSettings,
                unlocked = session.unlocked.value,
                visibleUnfocusedSinceElapsedMs = since,
                nowElapsedMs = SystemClock.elapsedRealtime(),
            )
        ) {
            session.lockNow()
        }
    }

    // Availability is re-checked, not sampled once when the lock
    // engages: enrolment can be removed (or added) while the lock
    // screen is up — the user cancels the prompt, goes to Android
    // Settings, enrols a screen lock and returns, and must then be
    // able to unlock. Rechecked on foreground, on resume, before
    // every prompt and after every prompt error.
    var availability by remember {
        mutableStateOf(
            if (locked) AppLockAuth.availability(activity)
            else AppLockAvailability.AVAILABLE
        )
    }
    var promptFailedToShow by remember { mutableStateOf(false) }

    fun refreshAvailability() {
        if (!locked) return
        availability = AppLockAuth.availability(activity)
        if (availability == AppLockAvailability.AVAILABLE) {
            promptFailedToShow = false
        }
    }

    LaunchedEffect(locked) {
        if (locked) {
            promptFailedToShow = false
            availability = AppLockAuth.availability(activity)
        }
    }

    // Background/foreground timing. Rotation also stops/starts the
    // activity; isChangingConfigurations keeps that from counting as
    // backgrounding (which would re-lock on every rotate with the
    // "Immediately" timeout). The system prompt / device-credential
    // screen stopping the activity is harmless: while locked there
    // is no unlocked session to time out, and enabling the lock only
    // persists after a successful prompt.
    val lifecycleOwner = LocalLifecycleOwner.current
    DisposableEffect(lifecycleOwner, lockSettings, locked) {
        val observer = LifecycleEventObserver { _, event ->
            when (event) {
                Lifecycle.Event.ON_STOP ->
                    if (!activity.isChangingConfigurations) {
                        session.onBackground(SystemClock.elapsedRealtime())
                    }
                Lifecycle.Event.ON_START -> {
                    session.onForeground(
                        lockSettings, SystemClock.elapsedRealtime(),
                    )
                    refreshAvailability()
                }
                Lifecycle.Event.ON_PAUSE ->
                    // Backup for the focus callback: entering
                    // split-screen unfocused pauses this pane on
                    // devices without multi-resume.
                    if (activity.isInMultiWindowMode &&
                        !activity.hasWindowFocus() &&
                        !activity.isChangingConfigurations
                    ) {
                        session.onWindowFocusChanged(
                            hasFocus = false,
                            inMultiWindow = true,
                            nowElapsedMs = SystemClock.elapsedRealtime(),
                        )
                    }
                Lifecycle.Event.ON_RESUME -> {
                    refreshAvailability()
                    if (activity.hasWindowFocus()) {
                        session.onWindowFocusChanged(
                            hasFocus = true,
                            inMultiWindow = activity.isInMultiWindowMode,
                            nowElapsedMs = SystemClock.elapsedRealtime(),
                        )
                    }
                }
                else -> Unit
            }
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
    }

    // While app lock is enabled, keep the window out of screenshots
    // and the recents thumbnail (the thumbnail is captured while
    // unlocked, as the app backgrounds, so flagging only once locked
    // would be too late). Cleared when the setting is turned off.
    SideEffect {
        if (lockSettings.enabled) {
            activity.window.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
        } else {
            activity.window.clearFlags(WindowManager.LayoutParams.FLAG_SECURE)
        }
    }

    fun prompt() {
        if (session.promptInFlight(SystemClock.elapsedRealtime())) return
        // Recheck before prompting: if enrolment was removed since
        // the lock engaged, explain and stay locked instead of
        // showing a prompt that can only fail. No bypass either way.
        val fresh = AppLockAuth.availability(activity)
        availability = fresh
        if (fresh != AppLockAvailability.AVAILABLE) {
            session.setError(fresh.explanation())
            return
        }
        promptFailedToShow = false
        session.setPromptInFlight(true, SystemClock.elapsedRealtime())
        session.setError(null)
        val shown = AppLockAuth.authenticate(
            activity = activity,
            title = "Unlock Agentic Inventory",
            subtitle = "Use your fingerprint, face, or screen lock",
            onSuccess = {
                session.setPromptInFlight(false, SystemClock.elapsedRealtime())
                session.markUnlocked(SystemClock.elapsedRealtime())
            },
            onError = { message ->
                session.setPromptInFlight(false, SystemClock.elapsedRealtime())
                session.setError(message)
                // Enrolment may have been removed under us; the
                // lock screen then explains the recovery path and
                // stays locked.
                refreshAvailability()
            },
        )
        if (!shown) {
            session.setPromptInFlight(false, SystemClock.elapsedRealtime())
            promptFailedToShow = true
        }
    }

    // Prompt once automatically when the lock engages; if the user
    // cancels or it errors, stay locked with an Unlock button rather
    // than re-prompting in a loop. Not while visible-but-unfocused
    // in split-screen: a lock that engaged there must not throw a
    // biometric prompt over the app the user is actually using;
    // tapping this pane regains focus, clears the unfocused clock
    // and re-runs this effect, which then prompts.
    LaunchedEffect(locked, availability, visibleUnfocusedSince) {
        if (locked && availability == AppLockAvailability.AVAILABLE &&
            visibleUnfocusedSince == null
        ) {
            prompt()
        }
    }

    // Back while locked backgrounds the task, like a system lock
    // screen, instead of exiting through the lock.
    BackHandler(enabled = locked) {
        activity.moveTaskToBack(true)
    }

    // The inventory is NOT composed while locked. Keeping it live
    // under an opaque lock screen (the previous design) meant sync,
    // screen LaunchedEffects (loans/stats/reports refresh, ISBN
    // lookup), image loading and data collection all kept running
    // behind the lock, and the library was present in the
    // composition for anything that could reach it. Navigation and
    // half-typed edits survive via rememberSaveable/NavController
    // saved state; transient ViewModel state may reset, which is
    // the right trade for a lock that actually locks.
    Box(Modifier.fillMaxSize()) {
        if (!locked) {
            content(false)
        }
        if (locked) {
            AppLockScreen(
                availability = availability,
                promptFailedToShow = promptFailedToShow,
                error = lockError,
                onUnlockClick = { prompt() },
                // Recovery path when no credential is enrolled:
                // enrol one in Android Settings, return, unlock.
                onOpenSecuritySettingsClick = {
                    runCatching {
                        activity.startActivity(
                            android.content.Intent(
                                android.provider.Settings
                                    .ACTION_SECURITY_SETTINGS
                            )
                        )
                    }
                },
            )
        }
    }
}

private object Routes {
    const val SETUP = "setup"
    const val LIBRARY = "library"
    const val LOANS = "loans"
    const val STATS = "stats"
    const val TOOLS = "tools"
    const val SETTINGS = "settings"
    const val SCAN = "scan"
    const val CATEGORIES = "categories"
    const val LOCATIONS = "locations"
    const val REPORTS = "reports"
    const val ITEM = "item/{id}"
    const val EDIT = "edit/{id}" // id = -1 for new
    const val EDIT_PREFILL = "new-item?barcode={barcode}"
    fun item(id: Long) = "item/$id"
    fun edit(id: Long) = "edit/$id"
    fun editNew(barcode: String? = null) =
        // Encode: scanned QR/Code128 text can contain &, ?, / etc.
        if (barcode == null) "edit/-1" else "new-item?barcode=${Uri.encode(barcode)}"
}

@Composable
private fun InventoryApp(
    container: AppContainer,
    settings: ServerSettings,
    appLockLocked: Boolean,
) {
    val context = androidx.compose.ui.platform.LocalContext.current
    val navController = rememberNavController()
    val backStack by navController.currentBackStackEntryAsState()
    val currentRoute = backStack?.destination?.route

    // Library stays activity-scoped (its filter state should survive
    // tab switches and it carries no transient error message). Every
    // other ViewModel is scoped to its navigation entry below, so a
    // stale error/busy state from one item or screen cannot leak into
    // the next.
    val libraryVm: LibraryViewModel = viewModel(
        factory = container.factory { LibraryViewModel(it.repository) }
    )

    // Sync on launch (and whenever the server config changes). The
    // repository gate serialises this against writes/other syncs, and
    // its cache-scope check clears a previous server's cache first.
    LaunchedEffect(settings.baseUrl, settings.token) {
        if (settings.isConfigured) container.repository.sync()
        // Server identity may have changed: alarms belong to the
        // old library until rescheduled under the new one.
        com.agentic.inventory.reminders.LoanReminders
            .scheduleFromCache(context)
    }

    val startDestination = remember {
        if (settings.isConfigured) Routes.LIBRARY else Routes.SETUP
    }
    val showBottomBar = currentRoute in
        setOf(Routes.LIBRARY, Routes.LOANS, Routes.TOOLS, Routes.STATS, Routes.SETTINGS)
    LaunchedEffect(container) {
        var lastSignature: String? = null
        container.repository.items.collect { items ->
            val signature = items.mapNotNull { item ->
                item.activeLoan?.let { "${it.id}:${it.dueAt}" }
            }.sorted().joinToString(",")
            if (signature != lastSignature) {
                lastSignature = signature
                com.agentic.inventory.reminders.LoanReminders
                    .scheduleFromCache(context)
            }
        }
    }
    val coverPhotos by container.settingsRepository.coverPhotos
        .collectAsStateWithLifecycle(initialValue = emptyMap())
    val coverScope = androidx.compose.runtime.rememberCoroutineScope()

    Scaffold(
        bottomBar = {
            if (showBottomBar) {
                NavigationBar {
                    NavigationBarItem(
                        selected = currentRoute == Routes.LIBRARY,
                        onClick = { navController.navigateTop(Routes.LIBRARY) },
                        icon = {
                            Icon(AppIcons.MenuBook, contentDescription = null)
                        },
                        label = { Text("Library") },
                    )
                    NavigationBarItem(
                        selected = currentRoute == Routes.LOANS,
                        onClick = { navController.navigateTop(Routes.LOANS) },
                        icon = { Icon(AppIcons.Handshake, contentDescription = null) },
                        label = { Text("Loans") },
                    )
                    NavigationBarItem(
                        selected = currentRoute == Routes.TOOLS,
                        onClick = { navController.navigateTop(Routes.TOOLS) },
                        icon = { Icon(AppIcons.MenuBook, contentDescription = null) },
                        label = { Text("Wishlist") },
                    )
                    NavigationBarItem(
                        selected = currentRoute == Routes.STATS,
                        onClick = { navController.navigateTop(Routes.STATS) },
                        icon = { Icon(AppIcons.BarChart, contentDescription = null) },
                        label = { Text("Stats") },
                    )
                    NavigationBarItem(
                        selected = currentRoute == Routes.SETTINGS,
                        onClick = { navController.navigateTop(Routes.SETTINGS) },
                        icon = { Icon(Icons.Filled.Settings, contentDescription = null) },
                        label = { Text("Settings") },
                    )
                }
            }
        },
    ) { padding ->
        NavHost(
            navController = navController,
            startDestination = startDestination,
            modifier = Modifier.padding(padding),
        ) {
            composable(Routes.SETUP) { entry ->
                val settingsVm: SettingsViewModel = viewModel(
                    viewModelStoreOwner = entry,
                    factory = container.factory {
                        SettingsViewModel(it.settingsRepository, it.repository, it.exportDir)
                    },
                )
                SetupScreen(
                    viewModel = settingsVm,
                    initialUrl = settings.baseUrl,
                    initialToken = settings.token,
                    onDone = {
                        navController.navigate(Routes.LIBRARY) {
                            popUpTo(Routes.SETUP) { inclusive = true }
                        }
                    },
                )
            }
            composable(Routes.LIBRARY) {
                LibraryScreen(
                    viewModel = libraryVm,
                    serverBaseUrl = settings.baseUrl,
                    coverPhotos = coverPhotos,
                    onItemClick = { navController.navigate(Routes.item(it)) },
                    onAddClick = { navController.navigate(Routes.editNew()) },
                    onScanClick = { navController.navigate(Routes.SCAN) },
                )
            }
            composable(Routes.LOANS) { entry ->
                val loansVm: LoansViewModel = viewModel(
                    viewModelStoreOwner = entry,
                    factory = container.factory { LoansViewModel(it.repository) },
                )
                LoansScreen(
                    viewModel = loansVm,
                    settingsRepository = container.settingsRepository,
                    onItemClick = { navController.navigate(Routes.item(it)) },
                )
            }
            composable(Routes.TOOLS) { entry ->
                val toolsVm: ToolsViewModel = viewModel(
                    viewModelStoreOwner = entry,
                    factory = container.factory { ToolsViewModel(it.repository) },
                )
                ToolsScreen(
                    viewModel = toolsVm,
                    onItemClick = { navController.navigate(Routes.item(it)) },
                )
            }
            composable(Routes.STATS) { entry ->
                val statsVm: StatsViewModel = viewModel(
                    viewModelStoreOwner = entry,
                    factory = container.factory { StatsViewModel(it.repository) },
                )
                StatsScreen(statsVm)
            }
            composable(Routes.SETTINGS) { entry ->
                val settingsVm: SettingsViewModel = viewModel(
                    viewModelStoreOwner = entry,
                    factory = container.factory {
                        SettingsViewModel(it.settingsRepository, it.repository, it.exportDir)
                    },
                )
                SettingsScreen(
                    viewModel = settingsVm,
                    appLockSession = container.appLockSession,
                    onManageCategories = { navController.navigate(Routes.CATEGORIES) },
                    onManageLocations = { navController.navigate(Routes.LOCATIONS) },
                    onOpenReports = { navController.navigate(Routes.REPORTS) },
                )
            }
            composable(Routes.REPORTS) {
                ReportsScreen(
                    settingsRepository = container.settingsRepository,
                    crashReporter = container.crashReporter,
                    onBack = { navController.popBackStack() },
                )
            }
            composable(Routes.CATEGORIES) { entry ->
                val manageVm: ManageViewModel = viewModel(
                    viewModelStoreOwner = entry,
                    factory = container.factory { ManageViewModel(it.repository) },
                )
                CategoriesScreen(manageVm) { navController.popBackStack() }
            }
            composable(Routes.LOCATIONS) { entry ->
                val manageVm: ManageViewModel = viewModel(
                    viewModelStoreOwner = entry,
                    factory = container.factory { ManageViewModel(it.repository) },
                )
                LocationsScreen(manageVm) { navController.popBackStack() }
            }
            composable(Routes.SCAN) { entry ->
                val scanVm: ScanViewModel = viewModel(
                    viewModelStoreOwner = entry,
                    factory = container.factory { ScanViewModel(it.repository) },
                )
                ScanScreen(
                    // The inventory is not composed while the app
                    // lock is up, so the camera cannot run behind
                    // it; active stays as a belt-and-braces gate.
                    active = !appLockLocked,
                    viewModel = scanVm,
                    onBack = { navController.popBackStack() },
                    onExistingItem = { id ->
                        navController.navigate(Routes.item(id)) {
                            popUpTo(Routes.SCAN) { inclusive = true }
                        }
                    },
                    onNewItemWithCode = { code ->
                        navController.navigate(Routes.editNew(code)) {
                            popUpTo(Routes.SCAN) { inclusive = true }
                        }
                    },
                )
            }
            composable(
                Routes.ITEM,
                arguments = listOf(navArgument("id") { type = NavType.LongType }),
            ) { entry ->
                val id = entry.arguments?.getLong("id") ?: return@composable
                val itemVm: ItemViewModel = viewModel(
                    viewModelStoreOwner = entry,
                    factory = container.factory { ItemViewModel(it.repository) },
                )
                ItemDetailScreen(
                    itemId = id,
                    viewModel = itemVm,
                    serverBaseUrl = settings.baseUrl,
                    coverPhotoId = coverPhotos[id],
                    onSetCover = { photoId ->
                        // Device-local cover preference (server has none).
                        coverScope.launch {
                            container.settingsRepository.setCoverPhoto(id, photoId)
                        }
                    },
                    onBack = { navController.popBackStack() },
                    onEdit = { navController.navigate(Routes.edit(it)) },
                )
            }
            composable(
                Routes.EDIT,
                arguments = listOf(navArgument("id") { type = NavType.LongType }),
            ) { entry ->
                val id = entry.arguments?.getLong("id") ?: -1L
                val itemVm: ItemViewModel = viewModel(
                    viewModelStoreOwner = entry,
                    factory = container.factory { ItemViewModel(it.repository) },
                )
                ItemEditScreen(
                    itemId = id.takeIf { it >= 0 },
                    prefillBarcode = null,
                    viewModel = itemVm,
                    serverBaseUrl = settings.baseUrl,
                    isbnLookupEnabled = settings.isbnLookupEnabled,
                    onBack = { navController.popBackStack() },
                    onSaved = { savedId ->
                        navController.navigate(Routes.item(savedId)) {
                            popUpTo(Routes.LIBRARY) { inclusive = false }
                        }
                    },
                )
            }
            composable(
                Routes.EDIT_PREFILL,
                arguments = listOf(
                    navArgument("barcode") {
                        type = NavType.StringType
                        nullable = true
                        defaultValue = null
                    }
                ),
            ) { entry ->
                val itemVm: ItemViewModel = viewModel(
                    viewModelStoreOwner = entry,
                    factory = container.factory { ItemViewModel(it.repository) },
                )
                ItemEditScreen(
                    itemId = null,
                    prefillBarcode = entry.arguments?.getString("barcode"),
                    viewModel = itemVm,
                    serverBaseUrl = settings.baseUrl,
                    isbnLookupEnabled = settings.isbnLookupEnabled,
                    onBack = { navController.popBackStack() },
                    onSaved = { savedId ->
                        navController.navigate(Routes.item(savedId)) {
                            popUpTo(Routes.LIBRARY) { inclusive = false }
                        }
                    },
                )
            }
        }
    }
}

private fun androidx.navigation.NavController.navigateTop(route: String) {
    navigate(route) {
        popUpTo(graph.findStartDestination().id) { saveState = true }
        launchSingleTop = true
        restoreState = true
    }
}

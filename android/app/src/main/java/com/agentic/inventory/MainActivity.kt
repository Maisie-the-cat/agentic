// SPDX-License-Identifier: GPL-3.0-only
package com.agentic.inventory

import android.app.Application
import android.net.Uri
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.MenuBook
import androidx.compose.material.icons.filled.BarChart
import androidx.compose.material.icons.filled.Handshake
import androidx.compose.material.icons.filled.Settings
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Icon
import androidx.compose.material3.NavigationBar
import androidx.compose.material3.NavigationBarItem
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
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
import coil.Coil
import coil.ImageLoader
import com.agentic.inventory.data.api.ApiProvider
import com.agentic.inventory.data.api.ServerSettings
import com.agentic.inventory.data.db.InventoryDatabase
import com.agentic.inventory.data.repository.InventoryRepository
import com.agentic.inventory.data.repository.SettingsRepository
import com.agentic.inventory.ui.screens.CategoriesScreen
import com.agentic.inventory.ui.screens.ItemDetailScreen
import com.agentic.inventory.ui.screens.ItemEditScreen
import com.agentic.inventory.ui.screens.LibraryScreen
import com.agentic.inventory.ui.screens.LoansScreen
import com.agentic.inventory.ui.screens.LocationsScreen
import com.agentic.inventory.ui.screens.ScanScreen
import com.agentic.inventory.ui.screens.SettingsScreen
import com.agentic.inventory.ui.screens.SetupScreen
import com.agentic.inventory.ui.screens.StatsScreen
import com.agentic.inventory.ui.theme.InventoryTheme
import com.agentic.inventory.viewmodels.AppContainer
import com.agentic.inventory.viewmodels.ItemViewModel
import com.agentic.inventory.viewmodels.LibraryViewModel
import com.agentic.inventory.viewmodels.LoansViewModel
import com.agentic.inventory.viewmodels.ManageViewModel
import com.agentic.inventory.viewmodels.ScanViewModel
import com.agentic.inventory.viewmodels.SettingsViewModel
import com.agentic.inventory.viewmodels.StatsViewModel
import java.io.File
import kotlinx.coroutines.launch
import okhttp3.OkHttpClient

class InventoryApplication : Application() {
    lateinit var container: AppContainer
        private set
    lateinit var apiProvider: ApiProvider
        private set

    override fun onCreate() {
        super.onCreate()
        val settingsRepository = SettingsRepository(this)
        apiProvider = ApiProvider { settingsRepository.current() }
        val db = Room.databaseBuilder(this, InventoryDatabase::class.java, "inventory.db")
            .fallbackToDestructiveMigration()
            .build()
        val repository = InventoryRepository(db.items(), db.categories(), db.locations(), apiProvider)
        container = AppContainer(
            settingsRepository = settingsRepository,
            repository = repository,
            exportDir = File(cacheDir, "exports"),
        )

        // Coil loads photos from GET /api/v1/photos/{id}, which needs the
        // same Bearer token as the API. The interceptor reads the token the
        // ApiProvider last used; it is refreshed on every API call/sync.
        Coil.setImageLoader(
            ImageLoader.Builder(this)
                .okHttpClient {
                    OkHttpClient.Builder()
                        .addInterceptor { chain ->
                            val token = apiProvider.currentToken
                            // Only ever send the token to the configured
                            // server's photo endpoint, nowhere else.
                            val request = if (
                                token.isNotBlank() &&
                                apiProvider.isOwnPhotoUrl(chain.request().url.toString())
                            ) {
                                chain.request().newBuilder()
                                    .header("Authorization", "Bearer $token")
                                    .build()
                            } else {
                                chain.request()
                            }
                            chain.proceed(request)
                        }
                        .build()
                }
                .build()
        )
    }
}

class MainActivity : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        val app = application as InventoryApplication
        setContent {
            val settings by app.container.settingsRepository.settings
                .collectAsStateWithLifecycle(initialValue = null)
            val dark = settings?.darkTheme ?: isSystemInDarkTheme()
            InventoryTheme(darkTheme = dark) {
                val current = settings
                if (current == null) {
                    Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                        CircularProgressIndicator()
                    }
                } else {
                    InventoryApp(app.container, current)
                }
            }
        }
    }
}

private object Routes {
    const val SETUP = "setup"
    const val LIBRARY = "library"
    const val LOANS = "loans"
    const val STATS = "stats"
    const val SETTINGS = "settings"
    const val SCAN = "scan"
    const val CATEGORIES = "categories"
    const val LOCATIONS = "locations"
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
private fun InventoryApp(container: AppContainer, settings: ServerSettings) {
    val navController = rememberNavController()
    val backStack by navController.currentBackStackEntryAsState()
    val currentRoute = backStack?.destination?.route

    val libraryVm: LibraryViewModel = viewModel(
        factory = container.factory { LibraryViewModel(it.repository) }
    )
    val itemVm: ItemViewModel = viewModel(
        factory = container.factory { ItemViewModel(it.repository) }
    )
    val loansVm: LoansViewModel = viewModel(
        factory = container.factory { LoansViewModel(it.repository) }
    )
    val statsVm: StatsViewModel = viewModel(
        factory = container.factory { StatsViewModel(it.repository) }
    )
    val settingsVm: SettingsViewModel = viewModel(
        factory = container.factory {
            SettingsViewModel(it.settingsRepository, it.repository, it.exportDir)
        }
    )
    val manageVm: ManageViewModel = viewModel(
        factory = container.factory { ManageViewModel(it.repository) }
    )
    val scanVm: ScanViewModel = viewModel(
        factory = container.factory { ScanViewModel(it.repository) }
    )

    // Sync on launch (and whenever the server config changes).
    LaunchedEffect(settings.baseUrl, settings.token) {
        if (settings.isConfigured) libraryVm.refresh()
    }

    val startDestination = remember {
        if (settings.isConfigured) Routes.LIBRARY else Routes.SETUP
    }
    val showBottomBar = currentRoute in
        setOf(Routes.LIBRARY, Routes.LOANS, Routes.STATS, Routes.SETTINGS)
    val coverPhotos by container.settingsRepository.coverPhotos
        .collectAsStateWithLifecycle(initialValue = emptyMap())
    val settingsMessage by settingsVm.message.collectAsStateWithLifecycle()
    val settingsBusy by settingsVm.busy.collectAsStateWithLifecycle()

    Scaffold(
        bottomBar = {
            if (showBottomBar) {
                NavigationBar {
                    NavigationBarItem(
                        selected = currentRoute == Routes.LIBRARY,
                        onClick = { navController.navigateTop(Routes.LIBRARY) },
                        icon = {
                            Icon(Icons.AutoMirrored.Filled.MenuBook, contentDescription = null)
                        },
                        label = { Text("Library") },
                    )
                    NavigationBarItem(
                        selected = currentRoute == Routes.LOANS,
                        onClick = { navController.navigateTop(Routes.LOANS) },
                        icon = { Icon(Icons.Filled.Handshake, contentDescription = null) },
                        label = { Text("Loans") },
                    )
                    NavigationBarItem(
                        selected = currentRoute == Routes.STATS,
                        onClick = { navController.navigateTop(Routes.STATS) },
                        icon = { Icon(Icons.Filled.BarChart, contentDescription = null) },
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
            composable(Routes.SETUP) {
                SetupScreen(
                    viewModel = settingsVm,
                    initialUrl = settings.baseUrl,
                    initialToken = settings.token,
                    message = settingsMessage,
                    busy = settingsBusy,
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
            composable(Routes.LOANS) {
                LoansScreen(
                    viewModel = loansVm,
                    onItemClick = { navController.navigate(Routes.item(it)) },
                )
            }
            composable(Routes.STATS) { StatsScreen(statsVm) }
            composable(Routes.SETTINGS) {
                SettingsScreen(
                    viewModel = settingsVm,
                    onManageCategories = { navController.navigate(Routes.CATEGORIES) },
                    onManageLocations = { navController.navigate(Routes.LOCATIONS) },
                )
            }
            composable(Routes.CATEGORIES) {
                CategoriesScreen(manageVm) { navController.popBackStack() }
            }
            composable(Routes.LOCATIONS) {
                LocationsScreen(manageVm) { navController.popBackStack() }
            }
            composable(Routes.SCAN) {
                ScanScreen(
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
                ItemDetailScreen(
                    itemId = id,
                    viewModel = itemVm,
                    serverBaseUrl = settings.baseUrl,
                    coverPhotoId = coverPhotos[id],
                    onSetCover = { photoId ->
                        // Device-local cover preference (server has none).
                        kotlinx.coroutines.CoroutineScope(
                            kotlinx.coroutines.Dispatchers.IO
                        ).launch {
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

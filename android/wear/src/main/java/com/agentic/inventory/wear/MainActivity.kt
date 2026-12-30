package com.agentic.inventory.wear

import android.Manifest
import android.content.pm.PackageManager
import android.os.Build
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.input.VisualTransformation
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.core.content.ContextCompat
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.wear.compose.foundation.lazy.AutoCenteringParams
import androidx.wear.compose.foundation.lazy.ScalingLazyColumn
import androidx.wear.compose.foundation.lazy.items
import androidx.wear.compose.foundation.lazy.rememberScalingLazyListState
import androidx.wear.compose.material.Chip
import androidx.wear.compose.material.ChipDefaults
import androidx.wear.compose.material.CircularProgressIndicator
import androidx.wear.compose.material.Colors
import androidx.wear.compose.material.MaterialTheme
import androidx.wear.compose.material.PositionIndicator
import androidx.wear.compose.material.Scaffold
import androidx.wear.compose.material.Text
import androidx.wear.compose.material.TimeText
import androidx.wear.compose.material.Vignette
import androidx.wear.compose.material.VignettePosition
import com.agentic.inventory.wear.data.ItemDto
import com.agentic.inventory.wear.data.LoanDto
import com.agentic.inventory.wear.data.SnapshotStore
import com.agentic.inventory.wear.data.StatsDto
import com.agentic.inventory.wear.data.WearApi
import com.agentic.inventory.wear.data.WearDataLayer
import com.agentic.inventory.wear.data.WearSettings
import com.agentic.inventory.wear.data.WearSettingsStore
import com.agentic.inventory.wear.data.normaliseWearBaseUrl
import com.agentic.inventory.wear.glance.requestGlanceUpdate
import com.agentic.inventory.wear.work.LoanReminderWorker
import java.time.LocalDate
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.launch

/**
 * Wear OS companion: a read-only glance at the inventory.
 *
 * Home (stats + next loan due), browse/search, item detail, loans
 * with due/overdue labels, stats by category/location, and
 * settings. Configuration is either manual server/token entry on
 * the watch or settings sent from the phone app over the Data
 * Layer (phone Settings -> "Send to watch"); both end up in the
 * same Keystore-encrypted store. Writes (add/edit/lend/return)
 * stay on the phone — a watch is for checking, not cataloguing.
 */

private val Teal = Color(0xFF175E63)
private val Sage = Color(0xFF7FA88F)
private val Cream = Color(0xFFF7F2E9)
private val Amber = Color(0xFFC98F4E)
private val Ink = Color(0xFF10181A)

private sealed interface Screen {
    data object Home : Screen
    data object Browse : Screen
    data object Loans : Screen
    data object Stats : Screen
    data object Settings : Screen
    data class Detail(val item: ItemDto) : Screen
}

class MainActivity : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        LoanReminderWorker.schedule(this)
        setContent { WearApp() }
    }
}

@Composable
private fun WearApp() {
    MaterialTheme(
        colors = Colors(
            primary = Sage,
            primaryVariant = Teal,
            secondary = Amber,
            background = Ink,
            surface = Color(0xFF1D2A2D),
            onPrimary = Ink,
            onSecondary = Ink,
            onBackground = Cream,
            onSurface = Cream,
            onSurfaceVariant = Color(0xFFB9C4BE),
        )
    ) {
        val context = LocalContext.current
        val store = remember { WearSettingsStore(context.applicationContext) }
        val settings by store.settings.collectAsStateWithLifecycle(
            initialValue = WearSettings(),
        )
        var screen by remember { mutableStateOf<Screen>(Screen.Home) }
        var stats by remember { mutableStateOf<StatsDto?>(null) }
        var loans by remember { mutableStateOf<List<LoanDto>>(emptyList()) }
        var items by remember { mutableStateOf<List<ItemDto>>(emptyList()) }
        var itemsTotal by remember { mutableLongStateOf(0L) }
        var loading by remember { mutableStateOf(false) }
        var sessionGeneration by remember { mutableIntStateOf(0) }
        var error by remember { mutableStateOf<String?>(null) }
        var message by remember { mutableStateOf<String?>(null) }
        // Hoisted: ScalingLazyColumn item content is disposed off-screen.
        var searchQuery by remember { mutableStateOf("") }
        val scope = rememberCoroutineScope()
        val today = remember { LocalDate.now() }

        // Loan-reminder notifications need runtime permission on
        // API 33+; ask once when configured, never block on it.
        val notificationLauncher = rememberLauncherForActivityResult(
            ActivityResultContracts.RequestPermission(),
        ) { /* result only affects reminders; tile/in-app still work */ }
        LaunchedEffect(settings.isConfigured) {
            if (settings.isConfigured && Build.VERSION.SDK_INT >= 33 &&
                ContextCompat.checkSelfPermission(
                    context, Manifest.permission.POST_NOTIFICATIONS,
                ) != PackageManager.PERMISSION_GRANTED
            ) {
                notificationLauncher.launch(Manifest.permission.POST_NOTIFICATIONS)
            }
        }

        fun api(): WearApi = WearApi(settings.baseUrl, settings.token)

        fun refreshHome() {
            if (!settings.isConfigured || loading) return
            val generation = sessionGeneration
            val captured = settings
            loading = true
            error = null
            scope.launch {
                try {
                    val (newStats, newLoans) = coroutineScope {
                        val s = async { WearApi(captured.baseUrl, captured.token).stats() }
                        val l = async { WearApi(captured.baseUrl, captured.token).activeLoans() }
                        s.await() to l.await()
                    }
                    if (generation != sessionGeneration) return@launch
                    stats = newStats
                    loans = sortLoansForGlance(newLoans)
                    SnapshotStore.save(
                        context.applicationContext,
                        snapshotFrom(
                            newStats, newLoans, today,
                            System.currentTimeMillis(),
                        ),
                        captured.identityHash(),
                    )
                    requestGlanceUpdate(context.applicationContext)
                } catch (e: Exception) {
                    if (e is kotlinx.coroutines.CancellationException) throw e
                    // A stale session's failure must not overwrite
                    // the new session's state.
                    if (generation == sessionGeneration) {
                        error = e.message ?: "Something went wrong."
                    }
                } finally {
                    if (generation == sessionGeneration) loading = false
                }
            }
        }

        fun search(query: String) {
            if (!settings.isConfigured || loading) return
            val generation = sessionGeneration
            val captured = settings
            loading = true
            error = null
            scope.launch {
                try {
                    val result = WearApi(captured.baseUrl, captured.token).items(query)
                    if (generation != sessionGeneration) return@launch
                    items = result.items
                    itemsTotal = result.total
                } catch (e: Exception) {
                    if (e is kotlinx.coroutines.CancellationException) throw e
                    if (generation == sessionGeneration) {
                        error = e.message ?: "Something went wrong."
                    }
                } finally {
                    if (generation == sessionGeneration) loading = false
                }
            }
        }

        // First load once settings arrive (manual or from phone).
        LaunchedEffect(settings.baseUrl, settings.token) {
            sessionGeneration++
            stats = null; loans = emptyList(); items = emptyList()
            itemsTotal = 0; error = null; loading = false
            if (settings.isConfigured) refreshHome()
        }

        BackHandler(enabled = screen !is Screen.Home) {
            screen = when (val current = screen) {
                is Screen.Detail -> Screen.Browse
                else -> Screen.Home
            }
        }

        val listState = rememberScalingLazyListState()
        Scaffold(
            timeText = { TimeText() },
            vignette = { Vignette(vignettePosition = VignettePosition.TopAndBottom) },
            positionIndicator = { PositionIndicator(scalingLazyListState = listState) },
        ) {
            ScalingLazyColumn(
                state = listState,
                modifier = Modifier.fillMaxSize(),
                contentPadding = PaddingValues(
                    horizontal = 16.dp, vertical = 32.dp,
                ),
                autoCentering = AutoCenteringParams(itemIndex = 0),
            ) {
                when (val current = screen) {
                    Screen.Home -> {
                        item { Title("Agentic") }
                        if (!settings.isConfigured) {
                            item {
                                Body(
                                    "Connect to your server: enter it here, " +
                                        "or tap \"Send to watch\" in the phone " +
                                        "app's Settings."
                                )
                            }
                            item {
                                NavChip("Set up server", null) {
                                    screen = Screen.Settings
                                }
                            }
                            item {
                                NavChip("Get from phone", null) {
                                    scope.launch {
                                        if (!WearDataLayer
                                                .fetchAndApplyFromPhone(context)
                                        ) {
                                            message = "Nothing received yet. " +
                                                "On the phone: Settings -> " +
                                                "Send to watch."
                                        } else {
                                            message = "Settings received from phone."
                                        }
                                    }
                                }
                            }
                        } else {
                            val snapshot = stats?.let {
                                snapshotFrom(it, loans, today, 0)
                            } ?: displaySnapshot(
                                    SnapshotStore.loadFor(
                                        context, settings.identityHash(),
                                    ),
                                    settings.isConfigured,
                                )
                            item {
                                Body(
                                    if (snapshot.awaitingRefresh) {
                                        "Tap Refresh to load loans"
                                    } else {
                                        "${snapshot.totalItems} items · " +
                                            snapshot.complicationShortText()
                                    }
                                )
                            }
                            if (snapshot.nextDueTitle.isNotBlank()) {
                                item {
                                    Body(
                                        "Next due: ${snapshot.nextDueTitle} " +
                                            dueLabel(
                                                LoanDto(
                                                    id = 0, itemId = 0,
                                                    borrower = snapshot.nextDueBorrower,
                                                    dueAt = snapshot.nextDueDate,
                                                    itemTitle = snapshot.nextDueTitle,
                                                ),
                                                today,
                                            ),
                                        secondary = snapshot.overdueCount == 0,
                                    )
                                }
                            }
                            item {
                                NavChip("Browse & search", null) {
                                    screen = Screen.Browse
                                    if (items.isEmpty()) search("")
                                }
                            }
                            item {
                                NavChip(
                                    "Loans",
                                    snapshot.complicationShortText(),
                                ) {
                                    screen = Screen.Loans
                                    refreshHome()
                                }
                            }
                            item {
                                NavChip(
                                    "Stats",
                                    stats?.let {
                                        "${it.totalItems} items · " +
                                            formatMoney(it.totalValueCents)
                                    },
                                ) {
                                    screen = Screen.Stats
                                    refreshHome()
                                }
                            }
                            item {
                                NavChip("Refresh", null) { refreshHome() }
                            }
                            item {
                                NavChip("Settings", settings.baseUrl) {
                                    screen = Screen.Settings
                                }
                            }
                        }
                    }

                    Screen.Browse -> {
                        item { Title("Browse") }
                        item {
                            WearTextField(
                                value = searchQuery,
                                onValueChange = { searchQuery = it },
                                label = "Search title, creator, tag…",
                                onDone = { search(searchQuery) },
                            )
                        }
                        item {
                            Body(
                                if (itemsTotal > items.size) {
                                    "Showing ${items.size} of $itemsTotal"
                                } else {
                                    "${items.size} items"
                                },
                                secondary = true,
                            )
                        }
                        items(items, key = { it.id }) { item ->
                            NavChip(
                                item.title,
                                listOfNotNull(
                                    item.creator?.takeIf { it.isNotBlank() },
                                    item.categoryName.takeIf { it.isNotBlank() },
                                    item.activeLoan?.let { "On loan" },
                                ).joinToString(" · ").ifBlank { null },
                            ) { screen = Screen.Detail(item) }
                        }
                        if (!loading && items.isEmpty() && error == null) {
                            item { Body("Nothing found.", secondary = true) }
                        }
                    }

                    Screen.Loans -> {
                        item { Title("Loans") }
                        if (loans.isEmpty() && !loading) {
                            item { Body("Nothing on loan.", secondary = true) }
                        }
                        items(loans, key = { it.id }) { loan ->
                            val label = dueLabel(loan, today)
                            NavChip(
                                loan.itemTitle.ifBlank { "Item ${loan.itemId}" },
                                listOf(loan.borrower, label)
                                    .filter { it.isNotBlank() }
                                    .joinToString(" · "),
                            ) {
                                scope.launch {
                                    runCatching { api().item(loan.itemId) }
                                        .onSuccess { screen = Screen.Detail(it) }
                                        .onFailure {
                                            error = it.message
                                                ?: "Couldn't load that item."
                                        }
                                }
                            }
                        }
                        item { NavChip("Refresh", null) { refreshHome() } }
                    }

                    Screen.Stats -> {
                        item { Title("Stats") }
                        val currentStats = stats
                        if (currentStats == null) {
                            item {
                                Body(
                                    if (loading) "Loading…" else "No stats yet.",
                                    secondary = true,
                                )
                            }
                        } else {
                            item {
                                Body(
                                    "${currentStats.totalItems} items · " +
                                        formatMoney(currentStats.totalValueCents)
                                )
                            }
                            item {
                                Body(
                                    "${currentStats.activeLoans} on loan",
                                    secondary = true,
                                )
                            }
                            item { SectionLabel("By category") }
                            items(
                                currentStats.byCategory.sortedByDescending { it.count }
                                    .take(8),
                                key = { "cat-${it.id}-${it.name}" },
                            ) { row ->
                                Body("${row.name}: ${row.count}", secondary = true)
                            }
                            item { SectionLabel("By location") }
                            items(
                                currentStats.byLocation.sortedByDescending { it.count }
                                    .take(8),
                                key = { "loc-${it.id}-${it.name}" },
                            ) { row ->
                                Body("${row.name}: ${row.count}", secondary = true)
                            }
                        }
                        item { NavChip("Refresh", null) { refreshHome() } }
                    }

                    Screen.Settings -> {
                        item { Title("Settings") }
                        item {
                            SettingsForm(
                                initial = settings,
                                busy = loading,
                                onSaveAndTest = { server, token ->
                                    loading = true
                                    error = null
                                    message = null
                                    scope.launch {
                                        try {
                                            // Health + an authenticated
                                            // call, so a wrong token
                                            // fails the test (as phone).
                                            val candidate = WearApi(server, token)
                                            candidate.health()
                                            candidate.stats()
                                            store.save(server, token)
                                            // Identity may have changed:
                                            // the tile/complication must
                                            // stop showing the previous
                                            // server at once, not at the
                                            // hourly refresh (the fetch
                                            // below may also fail).
                                            requestGlanceUpdate(
                                                context.applicationContext,
                                            )
                                            LoanReminderWorker.schedule(context)
                                            message = "Connected and saved."
                                            stats = null
                                            screen = Screen.Home
                                        } catch (e: Exception) {
                                            if (e is kotlinx.coroutines.CancellationException) throw e
                                            error = e.message
                                                ?: "Couldn't connect."
                                        } finally {
                                            loading = false
                                        }
                                    }
                                },
                                onGetFromPhone = {
                                    scope.launch {
                                        if (!WearDataLayer
                                                .fetchAndApplyFromPhone(context)
                                        ) {
                                            message = "Nothing received yet. " +
                                                "On the phone: Settings -> " +
                                                "Send to watch."
                                        } else {
                                            message = "Settings received from phone."
                                            stats = null
                                            screen = Screen.Home
                                        }
                                    }
                                },
                                onClear = {
                                    scope.launch {
                                        store.clear()
                                        // As save: drop the previous
                                        // server from tile/complication
                                        // now, not at the hourly refresh.
                                        requestGlanceUpdate(
                                            context.applicationContext,
                                        )
                                        stats = null
                                        loans = emptyList()
                                        items = emptyList()
                                        message = "Server forgotten on this watch."
                                        screen = Screen.Home
                                    }
                                },
                            )
                        }
                    }

                    is Screen.Detail -> {
                        val item = current.item
                        item { Title(item.title) }
                        val rows = listOfNotNull(
                            item.creator?.takeIf { it.isNotBlank() }
                                ?.let { "Creator" to it },
                            item.categoryName.takeIf { it.isNotBlank() }
                                ?.let { "Category" to it },
                            item.locationName.takeIf { it.isNotBlank() }
                                ?.let { "Location" to it },
                            item.format?.takeIf { it.isNotBlank() }
                                ?.let { "Format" to it },
                            item.platform?.takeIf { it.isNotBlank() }
                                ?.let { "Platform" to it },
                            item.condition?.takeIf { it.isNotBlank() }
                                ?.let { "Condition" to it },
                            ratingLabel(item.rating).takeIf { it.isNotBlank() }
                                ?.let { "Rating" to it },
                            item.purchasePriceCents?.let {
                                "Value" to formatMoney(it)
                            },
                            item.barcode?.takeIf { it.isNotBlank() }
                                ?.let { "Barcode" to it },
                            item.isbn?.takeIf { it.isNotBlank() }
                                ?.let { "ISBN" to it },
                            item.tags.takeIf { it.isNotEmpty() }
                                ?.let { "Tags" to it.joinToString(", ") },
                            item.activeLoan?.let { loan ->
                                "On loan" to listOf(
                                    loan.borrower, dueLabel(loan, today),
                                ).filter { it.isNotBlank() }.joinToString(" · ")
                            },
                            item.notes?.takeIf { it.isNotBlank() }
                                ?.let { "Notes" to it },
                        )
                        items(rows, key = { it.first }) { (label, value) ->
                            Body("$label: $value", secondary = true)
                        }
                        item {
                            NavChip("Back to browse", null) {
                                screen = Screen.Browse
                            }
                        }
                    }
                }

                if (loading) {
                    item { CircularProgressIndicator() }
                }
                error?.let { text ->
                    item { Body(text) }
                }
                message?.let { text ->
                    item { Body(text, secondary = true) }
                }
            }
        }
    }
}

@Composable
private fun Title(text: String) {
    Text(
        text = text,
        style = MaterialTheme.typography.title2,
        fontWeight = FontWeight.Bold,
        textAlign = TextAlign.Center,
        maxLines = 3,
        overflow = TextOverflow.Ellipsis,
        modifier = Modifier.fillMaxWidth().padding(bottom = 8.dp),
    )
}

@Composable
private fun SectionLabel(text: String) {
    Text(
        text = text,
        style = MaterialTheme.typography.caption1,
        color = MaterialTheme.colors.primary,
        textAlign = TextAlign.Center,
        modifier = Modifier.fillMaxWidth().padding(top = 10.dp, bottom = 4.dp),
    )
}

@Composable
private fun Body(text: String, secondary: Boolean = false) {
    Text(
        text = text,
        style = MaterialTheme.typography.body2,
        color = if (secondary) {
            MaterialTheme.colors.onSurfaceVariant
        } else {
            MaterialTheme.colors.onBackground
        },
        textAlign = TextAlign.Center,
        modifier = Modifier.fillMaxWidth().padding(vertical = 4.dp),
    )
}

@Composable
private fun NavChip(label: String, secondary: String?, onClick: () -> Unit) {
    Chip(
        onClick = onClick,
        label = {
            Text(label, maxLines = 2, overflow = TextOverflow.Ellipsis)
        },
        secondaryLabel = secondary?.takeIf { it.isNotBlank() }?.let {
            { Text(it, maxLines = 2, overflow = TextOverflow.Ellipsis) }
        },
        colors = ChipDefaults.secondaryChipColors(),
        modifier = Modifier.fillMaxWidth().padding(vertical = 3.dp),
    )
}

/**
 * Minimal text entry for the watch keyboard. Wear Compose Material
 * has no TextField; BasicTextField opens the system (Gboard) wear
 * keyboard on tap, which also offers voice input for search.
 */
@Composable
private fun WearTextField(
    value: String,
    onValueChange: (String) -> Unit,
    label: String,
    password: Boolean = false,
    onDone: () -> Unit = {},
) {
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .padding(vertical = 3.dp)
            .background(
                MaterialTheme.colors.surface,
                RoundedCornerShape(24.dp),
            )
            .padding(horizontal = 16.dp, vertical = 12.dp),
    ) {
        if (value.isEmpty()) {
            Text(
                text = label,
                style = MaterialTheme.typography.body2,
                color = MaterialTheme.colors.onSurfaceVariant,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        BasicTextField(
            value = value,
            onValueChange = onValueChange,
            singleLine = true,
            textStyle = TextStyle(color = Cream, fontSize = 15.sp),
            cursorBrush = SolidColor(Sage),
            visualTransformation = if (password) {
                PasswordVisualTransformation()
            } else {
                VisualTransformation.None
            },
            keyboardOptions = KeyboardOptions(
                keyboardType = if (password) {
                    KeyboardType.Password
                } else {
                    KeyboardType.Text
                },
                imeAction = ImeAction.Done,
            ),
            keyboardActions = KeyboardActions(onDone = { onDone() }),
            modifier = Modifier.fillMaxWidth(),
        )
    }
}

@Composable
private fun SettingsForm(
    initial: WearSettings,
    busy: Boolean,
    onSaveAndTest: (String, String) -> Unit,
    onGetFromPhone: () -> Unit,
    onClear: () -> Unit,
) {
    var server by remember(initial.baseUrl) { mutableStateOf(initial.baseUrl) }
    // Not saveable state: the plaintext token must not hit disk
    // outside the Keystore-encrypted store.
    var token by remember(initial.token) { mutableStateOf(initial.token) }
    val serverValid = server.isBlank() || normaliseWearBaseUrl(server) != null

    Column(modifier = Modifier.fillMaxWidth()) {
        Body(
            "Server address, e.g. " +
                listOf(192, 168, 1, 10).joinToString(".") +
                " or https://… " +
                "(port 8471 assumed for http).",
            secondary = true,
        )
        WearTextField(
            value = server,
            onValueChange = { server = it },
            label = "Server address",
        )
        if (!serverValid) {
            Body("That address doesn't look usable.")
        }
        WearTextField(
            value = token,
            onValueChange = { token = it },
            label = "Access token",
            password = true,
        )
        NavChip("Save & test", null) {
            if (!busy && serverValid &&
                server.isNotBlank() && token.isNotBlank()
            ) {
                onSaveAndTest(server.trim(), token.trim())
            }
        }
        NavChip(
            "Get from phone",
            "Phone: Settings -> Send to watch",
        ) { onGetFromPhone() }
        if (initial.isConfigured) {
            NavChip("Forget server", null) { onClear() }
        }
        Body(
            "The token is stored encrypted with a Keystore key " +
                "on this watch. Over http:// it travels in " +
                "cleartext on your LAN — prefer https:// beyond it.",
            secondary = true,
        )
    }
}

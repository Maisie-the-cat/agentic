package com.agentic.inventory.ui.screens

import com.agentic.inventory.ui.icons.AppIcons

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Refresh
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.Switch
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.pulltorefresh.PullToRefreshBox
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.LocalContext
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import android.Manifest
import android.os.Build
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import com.agentic.inventory.ui.components.EmptyState
import com.agentic.inventory.ui.theme.Spacing
import com.agentic.inventory.util.Format
import com.agentic.inventory.viewmodels.LoansViewModel
import kotlinx.coroutines.launch

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun LoansScreen(
    viewModel: LoansViewModel,
    settingsRepository: com.agentic.inventory.data.repository.SettingsRepository,
    onItemClick: (Long) -> Unit,
) {
    val context = LocalContext.current
    val remindersEnabled by settingsRepository.loanRemindersEnabled
        .collectAsStateWithLifecycle(initialValue = false)
    val scope = androidx.compose.runtime.rememberCoroutineScope()
    var permissionDenied by remember { mutableStateOf(false) }
    val permissionLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.RequestPermission()
    ) { granted ->
        permissionDenied = !granted
        scope.launch {
            settingsRepository.setLoanRemindersEnabled(granted)
        }
    }
    val loans by viewModel.loans.collectAsStateWithLifecycle()
    val items by viewModel.items.collectAsStateWithLifecycle()
    val loading by viewModel.loading.collectAsStateWithLifecycle()
    val error by viewModel.error.collectAsStateWithLifecycle()
    val returning by viewModel.returning.collectAsStateWithLifecycle()
    val loaded by viewModel.loaded.collectAsStateWithLifecycle()
    val titles = remember(items) { items.associate { it.id to it.title } }

    LaunchedEffect(Unit) { viewModel.refresh() }
    // Keep reminder alarms in step with the loaded loans.
    LaunchedEffect(loans, remindersEnabled, loaded) {
        // Never schedule from the initial empty list: schedule()
        // cancels alarms for loans not in the list, so opening this
        // screen before the load finished cancelled every reminder.
        if (remindersEnabled && loaded) {
            com.agentic.inventory.reminders.LoanReminders
                .schedule(
                    context, loans,
                    viewModel.currentIdentity(),
                )
        }
    }

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text("Loans") },
                actions = {
                    IconButton(onClick = { viewModel.refresh() }) {
                        Icon(Icons.Filled.Refresh, contentDescription = "Refresh loans")
                    }
                },
            )
        },
    ) { padding ->
        PullToRefreshBox(
            isRefreshing = loading,
            onRefresh = { viewModel.refresh() },
            modifier = Modifier.fillMaxSize().padding(padding),
        ) {
            Column(Modifier.fillMaxSize()) {
                Row(
                    Modifier.fillMaxWidth()
                        .padding(horizontal = Spacing.lg, vertical = Spacing.sm),
                    verticalAlignment = androidx.compose.ui.Alignment.CenterVertically,
                ) {
                    Column(Modifier.weight(1f)) {
                        Text(
                            "Due-date reminders",
                            style = MaterialTheme.typography.bodyLarge,
                        )
                        Text(
                            if (permissionDenied) {
                                "Notification permission denied — due " +
                                    "dates still show here."
                            } else {
                                "Notify 3 days before and on the due date."
                            },
                            style = MaterialTheme.typography.bodyMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                    Switch(
                        checked = remindersEnabled,
                        onCheckedChange = { enabled ->
                            if (enabled && Build.VERSION.SDK_INT >= 33 &&
                                !com.agentic.inventory.reminders
                                    .LoanReminders.hasPermission(context)
                            ) {
                                permissionLauncher.launch(
                                    Manifest.permission.POST_NOTIFICATIONS
                                )
                            } else {
                                permissionDenied = false
                                scope.launch {
                                    settingsRepository
                                        .setLoanRemindersEnabled(enabled)
                                }
                                if (!enabled) {
                                    // Every persisted alarm, not
                                    // just the loans currently
                                    // loaded on this screen.
                                    com.agentic.inventory.reminders
                                        .LoanReminders.cancelAll(context)
                                }
                            }
                        },
                    )
                }
                val needing = remember(loans) {
                    com.agentic.inventory.util.LoanDue.needingReminder(loans)
                }
                if (needing.isNotEmpty()) {
                    Text(
                        "${needing.size} loan(s) overdue or due soon: " +
                            needing.joinToString(", ") { loan ->
                                (loan.itemTitle.ifBlank { "Item" }) +
                                    " (" +
                                    com.agentic.inventory.util.LoanDue
                                        .describe(loan) + ")"
                            },
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.error,
                        modifier = Modifier.padding(
                            horizontal = Spacing.lg, vertical = Spacing.sm,
                        ),
                    )
                }
                if (error != null) {
                    Text(
                        "Couldn't load loans: ${error!!}",
                        color = MaterialTheme.colorScheme.error,
                        modifier = Modifier.padding(horizontal = Spacing.lg, vertical = Spacing.sm),
                    )
                }
                if (loans.isEmpty() && !loading) {
                    EmptyState(
                        title = if (error != null) {
                            "Loans unavailable"
                        } else {
                            "Nothing on loan"
                        },
                        body = if (error != null) {
                            "The loan list couldn't be loaded, so this may " +
                                "not be empty. Pull to refresh to try again."
                        } else {
                            "When you lend a book, DVD or game, it will show " +
                                "up here until it comes back."
                        },
                        modifier = Modifier.padding(top = Spacing.xxl),
                    )
                } else {
                    LazyColumn(
                        contentPadding = PaddingValues(Spacing.lg),
                        verticalArrangement = Arrangement.spacedBy(Spacing.md),
                        modifier = Modifier.fillMaxSize(),
                    ) {
                        items(loans, key = { it.id }) { loan ->
                            Card(
                                onClick = { onItemClick(loan.itemId) },
                                shape = RoundedCornerShape(20.dp),
                                colors = CardDefaults.cardColors(
                                    containerColor = MaterialTheme.colorScheme.surface
                                ),
                                elevation = CardDefaults.cardElevation(defaultElevation = 2.dp),
                                modifier = Modifier.fillMaxWidth(),
                            ) {
                                Column(Modifier.padding(Spacing.lg)) {
                                    Text(
                                        loan.itemTitle.ifBlank {
                                                titles[loan.itemId] ?: "Item #${loan.itemId}"
                                            },
                                        style = MaterialTheme.typography.titleMedium,
                                    )
                                    Spacer(Modifier.height(Spacing.xs))
                                    Text(
                                        "With ${loan.borrower}",
                                        style = MaterialTheme.typography.bodyLarge,
                                    )
                                    val overdue = loan.dueAt?.let { due ->
                                        runCatching {
                                            java.time.LocalDate.parse(due.take(10))
                                                .isBefore(java.time.LocalDate.now())
                                        }.getOrDefault(false)
                                    } ?: false
                                    val dates = listOfNotNull(
                                        Format.date(loan.loanedAt)?.let { "Since $it" },
                                        Format.date(loan.dueAt)?.let {
                                            com.agentic.inventory.util.LoanDue
                                                .describe(loan) + " ($it)"
                                        },
                                    ).joinToString(" · ")
                                    if (dates.isNotEmpty()) {
                                        Text(
                                            dates,
                                            style = MaterialTheme.typography.bodyMedium,
                                            color = if (overdue) {
                                                MaterialTheme.colorScheme.error
                                            } else {
                                                MaterialTheme.colorScheme.onSurfaceVariant
                                            },
                                        )
                                    }
                                    loan.notes?.takeIf { it.isNotBlank() }?.let {
                                        Spacer(Modifier.height(Spacing.xs))
                                        Text(it, style = MaterialTheme.typography.bodyMedium)
                                    }
                                    Spacer(Modifier.height(Spacing.md))
                                    Button(
                                        onClick = { viewModel.returnLoan(loan) },
                                        enabled = loan.id !in returning,
                                        shape = RoundedCornerShape(16.dp),
                                        modifier = Modifier.fillMaxWidth().height(52.dp),
                                    ) {
                                        Icon(AppIcons.KeyboardReturn, contentDescription = null)
                                        Spacer(Modifier.size(Spacing.sm))
                                        Text(if (loan.id in returning) "Returning…" else "Mark returned")
                                    }
                                }
                            }
                        }
                    }
                }
                if (loading && loans.isEmpty()) {
                    Row(
                        Modifier.fillMaxWidth().padding(Spacing.xl),
                        horizontalArrangement = Arrangement.Center,
                    ) { CircularProgressIndicator() }
                }
            }
        }
    }
}

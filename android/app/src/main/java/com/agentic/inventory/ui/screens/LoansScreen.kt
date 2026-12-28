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
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.pulltorefresh.PullToRefreshBox
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import com.agentic.inventory.ui.components.EmptyState
import com.agentic.inventory.ui.theme.Spacing
import com.agentic.inventory.util.Format
import com.agentic.inventory.viewmodels.LoansViewModel

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun LoansScreen(
    viewModel: LoansViewModel,
    onItemClick: (Long) -> Unit,
) {
    val loans by viewModel.loans.collectAsStateWithLifecycle()
    val items by viewModel.items.collectAsStateWithLifecycle()
    val loading by viewModel.loading.collectAsStateWithLifecycle()
    val error by viewModel.error.collectAsStateWithLifecycle()
    val returning by viewModel.returning.collectAsStateWithLifecycle()
    val titles = remember(items) { items.associate { it.id to it.title } }

    LaunchedEffect(Unit) { viewModel.refresh() }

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
                                            if (overdue) "Overdue — due $it" else "Due $it"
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

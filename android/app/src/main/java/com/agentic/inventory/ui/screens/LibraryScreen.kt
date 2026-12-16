package com.agentic.inventory.ui.screens

import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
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
import androidx.compose.foundation.lazy.grid.GridCells
import androidx.compose.foundation.lazy.grid.LazyVerticalGrid
import androidx.compose.foundation.lazy.grid.items
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ViewList
import androidx.compose.material.icons.filled.Add
import androidx.compose.material.icons.filled.GridView
import androidx.compose.material.icons.filled.QrCodeScanner
import androidx.compose.material.icons.filled.Refresh
import androidx.compose.material.icons.filled.Search
import androidx.compose.material.icons.automirrored.filled.Sort
import androidx.compose.material.icons.filled.Check
import androidx.compose.material.icons.filled.Close
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.FloatingActionButton
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.pulltorefresh.PullToRefreshBox
import androidx.compose.runtime.Composable
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import com.agentic.inventory.data.api.photoUrl
import com.agentic.inventory.ui.components.EmptyState
import com.agentic.inventory.ui.components.ItemGridCard
import com.agentic.inventory.ui.components.ItemListCard
import com.agentic.inventory.ui.components.OfflineBanner
import com.agentic.inventory.ui.theme.Spacing
import com.agentic.inventory.util.Format
import com.agentic.inventory.viewmodels.LibraryViewModel
import com.agentic.inventory.viewmodels.SortOrder

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun LibraryScreen(
    viewModel: LibraryViewModel,
    serverBaseUrl: String,
    coverPhotos: Map<Long, Long> = emptyMap(),
    onItemClick: (Long) -> Unit,
    onAddClick: () -> Unit,
    onScanClick: () -> Unit,
) {
    val items by viewModel.visibleItems.collectAsStateWithLifecycle()
    val categories by viewModel.categories.collectAsStateWithLifecycle()
    val filter by viewModel.filter.collectAsStateWithLifecycle()
    val offline by viewModel.offline.collectAsStateWithLifecycle()
    val refreshing by viewModel.refreshing.collectAsStateWithLifecycle()
    val total by viewModel.totalCount.collectAsStateWithLifecycle()
    var sortMenuOpen by remember { mutableStateOf(false) }

    val categoryColors = remember(categories) { categories.associate { it.id to it.color } }

    Scaffold(
        floatingActionButton = {
            Column(horizontalAlignment = Alignment.End) {
                FloatingActionButton(
                    onClick = onScanClick,
                    containerColor = MaterialTheme.colorScheme.secondaryContainer,
                    contentColor = MaterialTheme.colorScheme.onSecondaryContainer,
                ) {
                    Icon(Icons.Filled.QrCodeScanner, contentDescription = "Scan a barcode")
                }
                Spacer(Modifier.height(Spacing.md))
                FloatingActionButton(onClick = onAddClick) {
                    Icon(Icons.Filled.Add, contentDescription = "Add an item")
                }
            }
        },
    ) { padding ->
        PullToRefreshBox(
            isRefreshing = refreshing,
            onRefresh = { viewModel.refresh() },
            modifier = Modifier
                .fillMaxSize()
                .padding(padding),
        ) {
            Column(Modifier.fillMaxSize()) {
                Column(Modifier.padding(horizontal = Spacing.lg)) {
                    Spacer(Modifier.height(Spacing.lg))
                    Text("Library", style = MaterialTheme.typography.headlineMedium)
                    Text(
                        Format.count(total.toLong(), "item") +
                            if (filter.query.isNotBlank() || filter.categoryId != null) {
                                " · ${items.size} shown"
                            } else "",
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    Spacer(Modifier.height(Spacing.md))
                    if (offline) {
                        OfflineBanner()
                        Spacer(Modifier.height(Spacing.md))
                    }
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        OutlinedTextField(
                            value = filter.query,
                            onValueChange = { viewModel.setQuery(it) },
                            placeholder = { Text("Search title, creator, tag, barcode…") },
                            leadingIcon = { Icon(Icons.Filled.Search, contentDescription = null) },
                            trailingIcon = if (filter.query.isNotEmpty()) {
                                {
                                    IconButton(onClick = { viewModel.setQuery("") }) {
                                        Icon(
                                            Icons.Filled.Close,
                                            contentDescription = "Clear search",
                                        )
                                    }
                                }
                            } else {
                                null
                            },
                            singleLine = true,
                            shape = RoundedCornerShape(20.dp),
                            modifier = Modifier.weight(1f),
                        )
                        Box {
                            IconButton(onClick = { sortMenuOpen = true }) {
                                Icon(Icons.AutoMirrored.Filled.Sort, contentDescription = "Sort items")
                            }
                            DropdownMenu(
                                expanded = sortMenuOpen,
                                onDismissRequest = { sortMenuOpen = false },
                            ) {
                                SortOrder.entries.forEach { order ->
                                    DropdownMenuItem(
                                        text = { Text(order.label) },
                                        leadingIcon = if (order == filter.sort) {
                                            {
                                                Icon(
                                                    Icons.Filled.Check,
                                                    contentDescription = "Current sort",
                                                )
                                            }
                                        } else {
                                            null
                                        },
                                        onClick = {
                                            viewModel.setSort(order)
                                            sortMenuOpen = false
                                        },
                                    )
                                }
                            }
                        }
                        IconButton(onClick = { viewModel.toggleGrid() }) {
                            Icon(
                                if (filter.grid) Icons.AutoMirrored.Filled.ViewList
                                else Icons.Filled.GridView,
                                contentDescription = if (filter.grid) "Show as list" else "Show as grid",
                            )
                        }
                        IconButton(onClick = { viewModel.refresh() }) {
                            Icon(Icons.Filled.Refresh, contentDescription = "Sync now")
                        }
                    }
                    Spacer(Modifier.height(Spacing.sm))
                    Row(
                        Modifier
                            .fillMaxWidth()
                            .horizontalScroll(rememberScrollState()),
                        horizontalArrangement = Arrangement.spacedBy(Spacing.sm),
                    ) {
                        FilterChip(
                            selected = filter.categoryId == null,
                            onClick = { viewModel.setCategory(null) },
                            label = { Text("All") },
                        )
                        categories.forEach { category ->
                            FilterChip(
                                selected = filter.categoryId == category.id,
                                onClick = {
                                    viewModel.setCategory(
                                        if (filter.categoryId == category.id) null else category.id
                                    )
                                },
                                label = { Text(category.name) },
                            )
                        }
                        FilterChip(
                            selected = filter.loanedOnly,
                            onClick = { viewModel.setLoanedOnly(!filter.loanedOnly) },
                            label = { Text("On loan") },
                        )
                    }
                    Spacer(Modifier.height(Spacing.sm))
                }

                if (items.isEmpty()) {
                    EmptyState(
                        title = if (total == 0) "Your shelves are empty" else "Nothing matches",
                        body = if (total == 0) {
                            "Tap + to add your first book, DVD or game, or scan its barcode."
                        } else {
                            "Try a different search or clear the category filter."
                        },
                        modifier = Modifier.padding(top = Spacing.xxl),
                    )
                } else if (filter.grid) {
                    LazyVerticalGrid(
                        columns = GridCells.Adaptive(minSize = 156.dp),
                        contentPadding = PaddingValues(
                            start = Spacing.lg, end = Spacing.lg,
                            top = Spacing.lg, bottom = 160.dp,
                        ),
                        horizontalArrangement = Arrangement.spacedBy(Spacing.md),
                        verticalArrangement = Arrangement.spacedBy(Spacing.md),
                        modifier = Modifier.fillMaxSize(),
                    ) {
                        items(items, key = { it.id }) { item ->
                            ItemGridCard(
                                item = item,
                                photoUrl = (coverPhotos[item.id]
                                    ?.takeIf { it in item.photoIds }
                                    ?: item.photoIds.firstOrNull())
                                    ?.let { photoUrl(serverBaseUrl, it) },
                                categoryColorHex = categoryColors[item.categoryId],
                                onClick = { onItemClick(item.id) },
                            )
                        }
                    }
                } else {
                    LazyColumn(
                        contentPadding = PaddingValues(
                            start = Spacing.lg, end = Spacing.lg,
                            top = Spacing.lg, bottom = 160.dp,
                        ),
                        verticalArrangement = Arrangement.spacedBy(Spacing.md),
                        modifier = Modifier.fillMaxSize(),
                    ) {
                        items(items, key = { it.id }) { item ->
                            ItemListCard(
                                item = item,
                                photoUrl = (coverPhotos[item.id]
                                    ?.takeIf { it in item.photoIds }
                                    ?: item.photoIds.firstOrNull())
                                    ?.let { photoUrl(serverBaseUrl, it) },
                                categoryColorHex = categoryColors[item.categoryId],
                                onClick = { onItemClick(item.id) },
                            )
                        }
                    }
                }
            }
        }
    }
}

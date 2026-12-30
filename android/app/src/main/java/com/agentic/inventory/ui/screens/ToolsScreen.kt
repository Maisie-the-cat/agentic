// SPDX-License-Identifier: GPL-3.0-only
package com.agentic.inventory.ui.screens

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
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Add
import androidx.compose.material.icons.filled.Close
import androidx.compose.material.icons.filled.Refresh
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SegmentedButton
import androidx.compose.material3.SegmentedButtonDefaults
import androidx.compose.material3.SingleChoiceSegmentedButtonRow
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.agentic.inventory.data.db.WishlistEntity
import com.agentic.inventory.data.dto.ItemDto
import com.agentic.inventory.ui.components.EmptyState
import com.agentic.inventory.ui.theme.Spacing
import com.agentic.inventory.util.DuplicateGroup
import com.agentic.inventory.util.Duplicates
import com.agentic.inventory.util.Format
import com.agentic.inventory.viewmodels.ToolsViewModel

/**
 * Wishlist (device-local, manual price watch) and duplicate finder
 * with merge. Merging is refused when it would destroy photos or
 * an active loan; see Duplicates.mergeBlocker.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun ToolsScreen(
    viewModel: ToolsViewModel,
    onItemClick: (Long) -> Unit,
) {
    val items by viewModel.items.collectAsStateWithLifecycle()
    val wishlist by viewModel.wishlist.collectAsStateWithLifecycle()
    val message by viewModel.message.collectAsStateWithLifecycle()
    val busy by viewModel.busy.collectAsStateWithLifecycle()
    var tab by rememberSaveable { mutableStateOf(0) } // 0 wishlist, 1 duplicates
    var editing by remember { mutableStateOf<WishlistEntity?>(null) }
    var adding by rememberSaveable { mutableStateOf(false) }

    LaunchedEffect(Unit) { viewModel.refresh() }
    val groups = remember(items) { Duplicates.find(items) }

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text(if (tab == 0) "Wishlist" else "Duplicates") },
                actions = {
                    IconButton(onClick = { viewModel.refresh() }) {
                        Icon(Icons.Filled.Refresh, contentDescription = "Refresh")
                    }
                    if (tab == 0) {
                        IconButton(onClick = { adding = true }) {
                            Icon(Icons.Filled.Add, contentDescription = "Add to wishlist")
                        }
                    }
                },
            )
        },
    ) { padding ->
        Column(
            Modifier.fillMaxSize().padding(padding)
                .padding(horizontal = Spacing.lg)
        ) {
            SingleChoiceSegmentedButtonRow(Modifier.fillMaxWidth()) {
                SegmentedButton(
                    selected = tab == 0,
                    onClick = { tab = 0 },
                    shape = SegmentedButtonDefaults.itemShape(0, 2),
                ) { Text("Wishlist") }
                SegmentedButton(
                    selected = tab == 1,
                    onClick = { tab = 1 },
                    shape = SegmentedButtonDefaults.itemShape(1, 2),
                ) {
                    Text(
                        if (groups.isEmpty()) "Duplicates"
                        else "Duplicates (${groups.size})"
                    )
                }
            }
            if (message != null) {
                Spacer(Modifier.height(Spacing.md))
                Row(Modifier.fillMaxWidth()) {
                    Text(
                        message!!,
                        style = MaterialTheme.typography.bodyMedium,
                        modifier = Modifier.weight(1f),
                    )
                    IconButton(onClick = { viewModel.clearMessage() }) {
                        Icon(Icons.Filled.Close, contentDescription = "Dismiss")
                    }
                }
            }
            Spacer(Modifier.height(Spacing.md))
            if (tab == 0) {
                WishlistList(
                    wishlist = wishlist,
                    onEdit = { editing = it },
                    onDelete = { viewModel.deleteWishlist(it.id) },
                    onAdd = { adding = true },
                )
            } else {
                DuplicateList(
                    groups = groups,
                    busy = busy,
                    onItemClick = onItemClick,
                    onMerge = { keeper, dupes ->
                        viewModel.merge(keeper.id, dupes.map { it.id })
                    },
                )
            }
        }
    }

    if (adding || editing != null) {
        WishlistEditDialog(
            initial = editing,
            onDismiss = { adding = false; editing = null },
            onSave = { item ->
                viewModel.saveWishlist(item) {
                    adding = false; editing = null
                }
            },
        )
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun WishlistList(
    wishlist: List<WishlistEntity>,
    onEdit: (WishlistEntity) -> Unit,
    onDelete: (WishlistEntity) -> Unit,
    onAdd: () -> Unit,
) {
    Column {
        Text(
            "Stored on this phone only — the server has no wishlist, " +
                "so it does not sync. Prices are entered by hand; " +
                "nothing is scraped from shops.",
            style = MaterialTheme.typography.bodyMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        Spacer(Modifier.height(Spacing.md))
        if (wishlist.isEmpty()) {
            EmptyState(
                title = "Nothing wished for yet",
                body = "Add a book, game or film you want, with a " +
                    "target price, and update the current price when " +
                    "you see it. At or below target is flagged.",
            )
            Button(
                onClick = onAdd,
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth().height(52.dp),
            ) { Text("Add to wishlist") }
        } else {
            LazyColumn(
                contentPadding = PaddingValues(vertical = Spacing.sm),
                verticalArrangement = Arrangement.spacedBy(Spacing.md),
                modifier = Modifier.fillMaxSize(),
            ) {
                items(wishlist, key = { it.id }) { wish ->
                    Card(
                        onClick = { onEdit(wish) },
                        shape = RoundedCornerShape(20.dp),
                        colors = CardDefaults.cardColors(
                            containerColor = MaterialTheme.colorScheme.surface
                        ),
                        elevation = CardDefaults.cardElevation(defaultElevation = 2.dp),
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        Column(Modifier.padding(Spacing.lg)) {
                            Text(wish.title, style = MaterialTheme.typography.titleMedium)
                            wish.creator?.takeIf { it.isNotBlank() }?.let {
                                Text(it, style = MaterialTheme.typography.bodyMedium)
                            }
                            val prices = listOfNotNull(
                                wish.currentPriceCents?.let {
                                    "Now ${Format.price(it)}"
                                },
                                wish.targetPriceCents?.let {
                                    "Target ${Format.price(it)}"
                                },
                                wish.shop?.takeIf { it.isNotBlank() },
                            ).joinToString(" · ")
                            if (prices.isNotEmpty()) {
                                Spacer(Modifier.height(Spacing.xs))
                                Text(
                                    prices,
                                    style = MaterialTheme.typography.bodyMedium,
                                    color = if (wish.atTarget) {
                                        MaterialTheme.colorScheme.primary
                                    } else {
                                        MaterialTheme.colorScheme.onSurfaceVariant
                                    },
                                )
                            }
                            if (wish.atTarget) {
                                Text(
                                    "At or below your target price",
                                    style = MaterialTheme.typography.bodyMedium,
                                    color = MaterialTheme.colorScheme.primary,
                                )
                            }
                            wish.notes?.takeIf { it.isNotBlank() }?.let {
                                Spacer(Modifier.height(Spacing.xs))
                                Text(it, style = MaterialTheme.typography.bodyMedium)
                            }
                            Spacer(Modifier.height(Spacing.sm))
                            OutlinedButton(
                                onClick = { onDelete(wish) },
                                shape = RoundedCornerShape(16.dp),
                            ) { Text("Remove") }
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun WishlistEditDialog(
    initial: WishlistEntity?,
    onDismiss: () -> Unit,
    onSave: (WishlistEntity) -> Unit,
) {
    var title by rememberSaveable(initial?.id) {
        mutableStateOf(initial?.title ?: "")
    }
    var creator by rememberSaveable(initial?.id) {
        mutableStateOf(initial?.creator ?: "")
    }
    var target by rememberSaveable(initial?.id) {
        mutableStateOf(Format.centsToEditable(initial?.targetPriceCents))
    }
    var current by rememberSaveable(initial?.id) {
        mutableStateOf(Format.centsToEditable(initial?.currentPriceCents))
    }
    var shop by rememberSaveable(initial?.id) {
        mutableStateOf(initial?.shop ?: "")
    }
    var notes by rememberSaveable(initial?.id) {
        mutableStateOf(initial?.notes ?: "")
    }
    val targetCents = if (target.isBlank()) null else Format.parsePriceToCents(target)
    val currentCents = if (current.isBlank()) null else Format.parsePriceToCents(current)
    val pricesValid = (target.isBlank() || targetCents != null) &&
        (current.isBlank() || currentCents != null)

    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(if (initial == null) "Add to wishlist" else "Edit wishlist item") },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(Spacing.sm)) {
                OutlinedTextField(
                    value = title, onValueChange = { title = it },
                    label = { Text("Title") }, singleLine = true,
                    modifier = Modifier.fillMaxWidth(),
                )
                OutlinedTextField(
                    value = creator, onValueChange = { creator = it },
                    label = { Text("Creator (optional)") }, singleLine = true,
                    modifier = Modifier.fillMaxWidth(),
                )
                Row(horizontalArrangement = Arrangement.spacedBy(Spacing.sm)) {
                    OutlinedTextField(
                        value = target, onValueChange = { target = it },
                        label = { Text("Target price") }, singleLine = true,
                        keyboardOptions = KeyboardOptions(
                            keyboardType = KeyboardType.Decimal
                        ),
                        modifier = Modifier.weight(1f),
                    )
                    OutlinedTextField(
                        value = current, onValueChange = { current = it },
                        label = { Text("Current price") }, singleLine = true,
                        keyboardOptions = KeyboardOptions(
                            keyboardType = KeyboardType.Decimal
                        ),
                        modifier = Modifier.weight(1f),
                    )
                }
                if (!pricesValid) {
                    Text(
                        "That price doesn't parse — use e.g. 12.99.",
                        color = MaterialTheme.colorScheme.error,
                        style = MaterialTheme.typography.bodySmall,
                    )
                }
                OutlinedTextField(
                    value = shop, onValueChange = { shop = it },
                    label = { Text("Shop / where seen (optional)") },
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth(),
                )
                OutlinedTextField(
                    value = notes, onValueChange = { notes = it },
                    label = { Text("Notes (optional)") },
                    modifier = Modifier.fillMaxWidth(),
                )
            }
        },
        confirmButton = {
            TextButton(
                enabled = title.isNotBlank() && pricesValid,
                onClick = {
                    onSave(
                        (initial ?: WishlistEntity(title = title)).copy(
                            title = title.trim(),
                            creator = creator.trim().ifBlank { null },
                            targetPriceCents = targetCents,
                            currentPriceCents = currentCents,
                            shop = shop.trim().ifBlank { null },
                            notes = notes.trim().ifBlank { null },
                        )
                    )
                },
            ) { Text("Save") }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) { Text("Cancel") }
        },
    )
}

@Composable
private fun DuplicateList(
    groups: List<DuplicateGroup>,
    busy: Boolean,
    onItemClick: (Long) -> Unit,
    onMerge: (ItemDto, List<ItemDto>) -> Unit,
) {
    if (groups.isEmpty()) {
        EmptyState(
            title = "No duplicates found",
            body = "Nothing shares a barcode/ISBN, or the same title " +
                "and creator. Two copies you deliberately own will " +
                "still show here — merging is always your choice.",
        )
        return
    }
    LazyColumn(
        contentPadding = PaddingValues(vertical = Spacing.sm),
        verticalArrangement = Arrangement.spacedBy(Spacing.md),
        modifier = Modifier.fillMaxSize(),
    ) {
        items(groups, key = { g -> g.items.joinToString(",") { it.id.toString() } }) { group ->
            DuplicateGroupCard(group, busy, onItemClick, onMerge)
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun DuplicateGroupCard(
    group: DuplicateGroup,
    busy: Boolean,
    onItemClick: (Long) -> Unit,
    onMerge: (ItemDto, List<ItemDto>) -> Unit,
) {
    var keeperId by remember(group.items.map { it.id }) {
        mutableStateOf(group.suggestedKeeper.id)
    }
    var confirming by rememberSaveable(group.items.map { it.id }) {
        mutableStateOf(false)
    }
    val keeper = group.items.firstOrNull { it.id == keeperId }
        ?: group.suggestedKeeper
    val dupes = group.items.filter { it.id != keeper.id }
    val blocker = Duplicates.mergeBlocker(keeper, dupes)

    Card(
        shape = RoundedCornerShape(20.dp),
        colors = CardDefaults.cardColors(
            containerColor = MaterialTheme.colorScheme.surface
        ),
        elevation = CardDefaults.cardElevation(defaultElevation = 2.dp),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(Modifier.padding(Spacing.lg)) {
            Text(
                group.reason.label,
                style = MaterialTheme.typography.titleMedium,
            )
            Spacer(Modifier.height(Spacing.sm))
            group.items.forEach { item ->
                Row(Modifier.fillMaxWidth()) {
                    Column(Modifier.weight(1f)) {
                        Text(
                            item.title +
                                if (item.id == keeper.id) "  (keep)" else "",
                            style = MaterialTheme.typography.bodyLarge,
                        )
                        val detail = listOfNotNull(
                            item.creator?.takeIf { it.isNotBlank() },
                            item.barcode?.takeIf { it.isNotBlank() }
                                ?.let { "Barcode $it" },
                            item.isbn?.takeIf { it.isNotBlank() }
                                ?.let { "ISBN $it" },
                            item.locationName.takeIf { it.isNotBlank() },
                            item.photoIds.takeIf { it.isNotEmpty() }
                                ?.let { "${it.size} photo(s)" },
                            item.activeLoan?.let { "On loan to ${it.borrower}" },
                        ).joinToString(" · ")
                        if (detail.isNotEmpty()) {
                            Text(
                                detail,
                                style = MaterialTheme.typography.bodyMedium,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                    }
                    Column {
                        TextButton(onClick = { onItemClick(item.id) }) {
                            Text("Open")
                        }
                        if (item.id != keeper.id) {
                            TextButton(onClick = { keeperId = item.id }) {
                                Text("Keep this")
                            }
                        }
                    }
                }
                Spacer(Modifier.height(Spacing.xs))
            }
            if (blocker != null) {
                Text(
                    blocker,
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.error,
                )
                Spacer(Modifier.height(Spacing.sm))
            }
            Button(
                onClick = { confirming = true },
                enabled = !busy && blocker == null,
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth().height(52.dp),
            ) {
                Text(
                    "Merge ${dupes.size} duplicate(s) into “${keeper.title}”"
                )
            }
        }
    }

    if (confirming) {
        AlertDialog(
            onDismissRequest = { confirming = false },
            title = { Text("Merge duplicates?") },
            text = {
                Text(
                    "“${keeper.title}” keeps its values; blank fields " +
                        "are filled from the duplicates, tags are " +
                        "combined and notes are kept. The other " +
                        "${dupes.size} record(s) are then deleted " +
                        "from the server. This cannot be undone."
                )
            },
            confirmButton = {
                TextButton(onClick = {
                    confirming = false
                    onMerge(keeper, dupes)
                }) { Text("Merge") }
            },
            dismissButton = {
                TextButton(onClick = { confirming = false }) {
                    Text("Cancel")
                }
            },
        )
    }
}

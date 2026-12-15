package com.agentic.inventory.ui.screens

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.filled.Delete
import androidx.compose.material.icons.filled.Edit
import androidx.compose.material.icons.filled.Handshake
import androidx.compose.material.icons.filled.KeyboardReturn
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
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import com.agentic.inventory.data.api.photoUrl
import com.agentic.inventory.ui.components.CategoryChip
import com.agentic.inventory.ui.components.EmptyState
import com.agentic.inventory.ui.components.ItemPhoto
import com.agentic.inventory.ui.components.MetaRow
import com.agentic.inventory.ui.components.RatingStars
import com.agentic.inventory.ui.components.SectionTitle
import com.agentic.inventory.ui.theme.Spacing
import com.agentic.inventory.util.Format
import com.agentic.inventory.viewmodels.ItemViewModel

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun ItemDetailScreen(
    itemId: Long,
    viewModel: ItemViewModel,
    serverBaseUrl: String,
    onBack: () -> Unit,
    onEdit: (Long) -> Unit,
) {
    val item by viewModel.item(itemId).collectAsState()
    val categories by viewModel.categories.collectAsState()
    val message by viewModel.message.collectAsState()
    var showDelete by remember { mutableStateOf(false) }
    var showLend by remember { mutableStateOf(false) }

    LaunchedEffect(itemId) { viewModel.refreshItem(itemId) }

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text(item?.title ?: "Item", maxLines = 1) },
                navigationIcon = {
                    IconButton(onClick = onBack) {
                        Icon(Icons.AutoMirrored.Filled.ArrowBack, contentDescription = "Back")
                    }
                },
                actions = {
                    IconButton(onClick = { onEdit(itemId) }) {
                        Icon(Icons.Filled.Edit, contentDescription = "Edit item")
                    }
                    IconButton(onClick = { showDelete = true }) {
                        Icon(Icons.Filled.Delete, contentDescription = "Delete item")
                    }
                },
            )
        },
    ) { padding ->
        val current = item
        if (current == null) {
            EmptyState(
                title = "Not in the local library",
                body = "This item isn't in the synced cache. Pull to refresh on the " +
                    "Library tab, or check the server connection.",
                modifier = Modifier.padding(padding),
            )
            return@Scaffold
        }

        Column(
            Modifier
                .fillMaxSize()
                .padding(padding)
                .verticalScroll(rememberScrollState())
                .padding(horizontal = Spacing.lg)
        ) {
            ItemPhoto(
                photoUrl = current.photoIds.firstOrNull()?.let { photoUrl(serverBaseUrl, it) },
                item = current,
                modifier = Modifier
                    .fillMaxWidth()
                    .aspectRatio(1.4f),
            )
            Spacer(Modifier.height(Spacing.lg))
            Text(current.title, style = MaterialTheme.typography.headlineSmall)
            current.creator?.takeIf { it.isNotBlank() }?.let {
                Text(
                    it,
                    style = MaterialTheme.typography.titleMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            Spacer(Modifier.height(Spacing.sm))
            Row(horizontalArrangement = Arrangement.spacedBy(Spacing.sm)) {
                CategoryChip(
                    current.categoryName,
                    categories.firstOrNull { it.id == current.categoryId }?.color,
                )
                RatingStars(current.rating, Modifier.padding(top = 10.dp))
            }

            if (message != null) {
                Spacer(Modifier.height(Spacing.md))
                Text(message!!, color = MaterialTheme.colorScheme.error)
            }

            // Loan status / actions
            SectionTitle("Loan")
            val loan = current.activeLoan
            if (loan != null) {
                Card(
                    shape = RoundedCornerShape(20.dp),
                    colors = CardDefaults.cardColors(
                        containerColor = MaterialTheme.colorScheme.tertiaryContainer
                    ),
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    Column(Modifier.padding(Spacing.lg)) {
                        Text(
                            "On loan to ${loan.borrower}",
                            style = MaterialTheme.typography.titleMedium,
                            color = MaterialTheme.colorScheme.onTertiaryContainer,
                        )
                        Format.date(loan.loanedAt)?.let {
                            Text("Since $it", color = MaterialTheme.colorScheme.onTertiaryContainer)
                        }
                        Format.date(loan.dueAt)?.let {
                            Text("Due back $it", color = MaterialTheme.colorScheme.onTertiaryContainer)
                        }
                        Spacer(Modifier.height(Spacing.md))
                        Button(
                            onClick = { viewModel.returnLoan(loan.id, current.id) },
                            shape = RoundedCornerShape(16.dp),
                            modifier = Modifier.fillMaxWidth().height(52.dp),
                        ) {
                            Icon(Icons.Filled.KeyboardReturn, contentDescription = null)
                            Spacer(Modifier.size(Spacing.sm))
                            Text("Mark returned")
                        }
                    }
                }
            } else {
                OutlinedButton(
                    onClick = { showLend = true },
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.fillMaxWidth().height(52.dp),
                ) {
                    Icon(Icons.Filled.Handshake, contentDescription = null)
                    Spacer(Modifier.size(Spacing.sm))
                    Text("Lend this out")
                }
            }

            SectionTitle("Details")
            MetaRow("Format", current.format)
            MetaRow("Platform", current.platform)
            MetaRow("Condition", current.condition)
            MetaRow("Location", current.locationName)
            MetaRow("Barcode", current.barcode)
            MetaRow("ISBN", current.isbn)
            MetaRow("Paid", Format.price(current.purchasePriceCents))
            MetaRow("Bought", Format.date(current.purchaseDate))
            MetaRow("Bought from", current.purchaseSource)
            MetaRow("Added", Format.date(current.createdAt))
            if (current.tags.isNotEmpty()) {
                MetaRow("Tags", current.tags.joinToString(", "))
            }

            current.notes?.takeIf { it.isNotBlank() }?.let { notes ->
                SectionTitle("Notes")
                Text(notes, style = MaterialTheme.typography.bodyLarge)
            }
            Spacer(Modifier.height(Spacing.xxl))
        }
    }

    if (showDelete) {
        AlertDialog(
            onDismissRequest = { showDelete = false },
            title = { Text("Delete this item?") },
            text = {
                Text(
                    "\"${item?.title}\" will be removed from the server. " +
                        "This can't be undone from the app."
                )
            },
            confirmButton = {
                TextButton(onClick = {
                    showDelete = false
                    viewModel.delete(itemId) { onBack() }
                }) { Text("Delete", color = MaterialTheme.colorScheme.error) }
            },
            dismissButton = {
                TextButton(onClick = { showDelete = false }) { Text("Keep it") }
            },
        )
    }

    if (showLend) {
        var borrower by remember { mutableStateOf("") }
        var dueDate by remember { mutableStateOf("") }
        var notes by remember { mutableStateOf("") }
        AlertDialog(
            onDismissRequest = { showLend = false },
            title = { Text("Lend \"${item?.title}\"") },
            text = {
                Column {
                    OutlinedTextField(
                        value = borrower,
                        onValueChange = { borrower = it },
                        label = { Text("Who's borrowing it?") },
                        singleLine = true,
                        modifier = Modifier.fillMaxWidth(),
                    )
                    Spacer(Modifier.height(Spacing.md))
                    OutlinedTextField(
                        value = dueDate,
                        onValueChange = { dueDate = it },
                        label = { Text("Due back (YYYY-MM-DD, optional)") },
                        singleLine = true,
                        modifier = Modifier.fillMaxWidth(),
                    )
                    Spacer(Modifier.height(Spacing.md))
                    OutlinedTextField(
                        value = notes,
                        onValueChange = { notes = it },
                        label = { Text("Notes (optional)") },
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
            },
            confirmButton = {
                TextButton(
                    enabled = borrower.isNotBlank(),
                    onClick = {
                        showLend = false
                        viewModel.lend(
                            itemId,
                            borrower.trim(),
                            dueDate.trim().ifBlank { null },
                            notes.trim().ifBlank { null },
                        )
                    },
                ) { Text("Lend") }
            },
            dismissButton = {
                TextButton(onClick = { showLend = false }) { Text("Cancel") }
            },
        )
    }
}

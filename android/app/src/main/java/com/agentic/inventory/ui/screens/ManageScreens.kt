package com.agentic.inventory.ui.screens

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.filled.Add
import androidx.compose.material.icons.filled.Delete
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import com.agentic.inventory.ui.components.CategoryColorChoices
import com.agentic.inventory.ui.components.EmptyState
import com.agentic.inventory.ui.components.colorToHex
import com.agentic.inventory.ui.theme.Spacing
import com.agentic.inventory.ui.theme.parseCategoryColor
import com.agentic.inventory.viewmodels.ManageViewModel

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun CategoriesScreen(viewModel: ManageViewModel, onBack: () -> Unit) {
    val categories by viewModel.categories.collectAsState()
    val message by viewModel.message.collectAsState()
    var newName by remember { mutableStateOf("") }
    var selectedColor by remember { mutableStateOf(CategoryColorChoices[0].second) }
    var pendingDelete by remember { mutableStateOf<Pair<Long, String>?>(null) }

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text("Categories") },
                navigationIcon = {
                    IconButton(onClick = onBack) {
                        Icon(Icons.AutoMirrored.Filled.ArrowBack, contentDescription = "Back")
                    }
                },
            )
        },
    ) { padding ->
        Column(
            Modifier
                .fillMaxSize()
                .padding(padding)
                .padding(horizontal = Spacing.lg)
        ) {
            if (message != null) {
                Text(message!!, color = MaterialTheme.colorScheme.error)
                Spacer(Modifier.height(Spacing.md))
            }
            if (categories.isEmpty()) {
                EmptyState(
                    title = "No categories yet",
                    body = "Add ones like Books, DVDs and Games below. Their colour " +
                        "shows as an accent on each item card.",
                )
            } else {
                LazyColumn(
                    verticalArrangement = Arrangement.spacedBy(Spacing.sm),
                    modifier = Modifier.weight(1f, fill = false),
                ) {
                    items(categories, key = { it.id }) { category ->
                        Card(
                            shape = RoundedCornerShape(16.dp),
                            colors = CardDefaults.cardColors(
                                containerColor = MaterialTheme.colorScheme.surface
                            ),
                            modifier = Modifier.fillMaxWidth(),
                        ) {
                            Row(
                                Modifier.padding(Spacing.lg),
                                verticalAlignment = Alignment.CenterVertically,
                            ) {
                                Box(
                                    Modifier
                                        .size(18.dp)
                                        .clip(CircleShape)
                                        .background(
                                            parseCategoryColor(category.color)
                                                ?: MaterialTheme.colorScheme.secondary
                                        )
                                )
                                Text(
                                    category.name,
                                    style = MaterialTheme.typography.titleMedium,
                                    modifier = Modifier
                                        .weight(1f)
                                        .padding(start = Spacing.md),
                                )
                                IconButton(
                                    onClick = { pendingDelete = category.id to category.name }
                                ) {
                                    Icon(
                                        Icons.Filled.Delete,
                                        contentDescription = "Delete category ${category.name}",
                                    )
                                }
                            }
                        }
                    }
                }
            }

            Spacer(Modifier.height(Spacing.lg))
            Text("Add a category", style = MaterialTheme.typography.titleMedium)
            Spacer(Modifier.height(Spacing.sm))
            OutlinedTextField(
                value = newName,
                onValueChange = { newName = it },
                label = { Text("Name") },
                singleLine = true,
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth(),
            )
            Spacer(Modifier.height(Spacing.md))
            Row(horizontalArrangement = Arrangement.spacedBy(Spacing.sm)) {
                CategoryColorChoices.forEach { (name, color) ->
                    Box(
                        Modifier
                            .size(44.dp)
                            .clip(CircleShape)
                            .background(color)
                            .then(
                                if (color == selectedColor) {
                                    Modifier.border(
                                        3.dp,
                                        MaterialTheme.colorScheme.onBackground,
                                        CircleShape,
                                    )
                                } else Modifier
                            )
                            .clickable { selectedColor = color }
                            .semantics { contentDescription = "Colour $name" }
                    )
                }
            }
            Spacer(Modifier.height(Spacing.md))
            Button(
                onClick = {
                    viewModel.addCategory(newName, colorToHex(selectedColor))
                    newName = ""
                },
                enabled = newName.isNotBlank(),
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth().height(56.dp),
            ) {
                Icon(Icons.Filled.Add, contentDescription = null)
                Spacer(Modifier.size(Spacing.sm))
                Text("Add category")
            }
            Spacer(Modifier.height(Spacing.xl))
        }
    }

    pendingDelete?.let { (id, name) ->
        ConfirmDeleteDialog(
            title = "Delete category \"$name\"?",
            body = "Items in it stay in your library; they just lose this category " +
                "(the server decides the exact behaviour).",
            onConfirm = { viewModel.deleteCategory(id); pendingDelete = null },
            onDismiss = { pendingDelete = null },
        )
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun LocationsScreen(viewModel: ManageViewModel, onBack: () -> Unit) {
    val locations by viewModel.locations.collectAsState()
    val message by viewModel.message.collectAsState()
    var newName by remember { mutableStateOf("") }
    var newNotes by remember { mutableStateOf("") }
    var pendingDelete by remember { mutableStateOf<Pair<Long, String>?>(null) }
    val names = remember(locations) { locations.associate { it.id to it.name } }

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text("Locations") },
                navigationIcon = {
                    IconButton(onClick = onBack) {
                        Icon(Icons.AutoMirrored.Filled.ArrowBack, contentDescription = "Back")
                    }
                },
            )
        },
    ) { padding ->
        Column(
            Modifier
                .fillMaxSize()
                .padding(padding)
                .padding(horizontal = Spacing.lg)
        ) {
            if (message != null) {
                Text(message!!, color = MaterialTheme.colorScheme.error)
                Spacer(Modifier.height(Spacing.md))
            }
            if (locations.isEmpty()) {
                EmptyState(
                    title = "No locations yet",
                    body = "Add places like \"Living room shelf\" or \"Attic box 3\" so " +
                        "you can find things again.",
                )
            } else {
                LazyColumn(
                    verticalArrangement = Arrangement.spacedBy(Spacing.sm),
                    modifier = Modifier.weight(1f, fill = false),
                ) {
                    items(locations, key = { it.id }) { location ->
                        Card(
                            shape = RoundedCornerShape(16.dp),
                            colors = CardDefaults.cardColors(
                                containerColor = MaterialTheme.colorScheme.surface
                            ),
                            modifier = Modifier.fillMaxWidth(),
                        ) {
                            Row(
                                Modifier.padding(Spacing.lg),
                                verticalAlignment = Alignment.CenterVertically,
                            ) {
                                Column(Modifier.weight(1f)) {
                                    Text(
                                        location.name,
                                        style = MaterialTheme.typography.titleMedium,
                                    )
                                    val sub = listOfNotNull(
                                        location.parentId?.let { names[it] }
                                            ?.let { "Inside $it" },
                                        location.notes?.takeIf { it.isNotBlank() },
                                    ).joinToString(" · ")
                                    if (sub.isNotEmpty()) {
                                        Text(
                                            sub,
                                            style = MaterialTheme.typography.bodyMedium,
                                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                                        )
                                    }
                                }
                                IconButton(
                                    onClick = { pendingDelete = location.id to location.name }
                                ) {
                                    Icon(
                                        Icons.Filled.Delete,
                                        contentDescription = "Delete location ${location.name}",
                                    )
                                }
                            }
                        }
                    }
                }
            }

            Spacer(Modifier.height(Spacing.lg))
            Text("Add a location", style = MaterialTheme.typography.titleMedium)
            Spacer(Modifier.height(Spacing.sm))
            OutlinedTextField(
                value = newName,
                onValueChange = { newName = it },
                label = { Text("Name") },
                singleLine = true,
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth(),
            )
            Spacer(Modifier.height(Spacing.md))
            OutlinedTextField(
                value = newNotes,
                onValueChange = { newNotes = it },
                label = { Text("Notes (optional)") },
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth(),
            )
            Spacer(Modifier.height(Spacing.md))
            Button(
                onClick = {
                    viewModel.addLocation(newName, null, newNotes)
                    newName = ""
                    newNotes = ""
                },
                enabled = newName.isNotBlank(),
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth().height(56.dp),
            ) {
                Icon(Icons.Filled.Add, contentDescription = null)
                Spacer(Modifier.size(Spacing.sm))
                Text("Add location")
            }
            Spacer(Modifier.height(Spacing.xl))
        }
    }

    pendingDelete?.let { (id, name) ->
        ConfirmDeleteDialog(
            title = "Delete location \"$name\"?",
            body = "Items stored there stay in your library; they just lose this " +
                "location (the server decides the exact behaviour).",
            onConfirm = { viewModel.deleteLocation(id); pendingDelete = null },
            onDismiss = { pendingDelete = null },
        )
    }
}

@Composable
private fun ConfirmDeleteDialog(
    title: String,
    body: String,
    onConfirm: () -> Unit,
    onDismiss: () -> Unit,
) {
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(title) },
        text = { Text(body) },
        confirmButton = {
            TextButton(onClick = onConfirm) {
                Text("Delete", color = MaterialTheme.colorScheme.error)
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) { Text("Keep it") }
        },
    )
}

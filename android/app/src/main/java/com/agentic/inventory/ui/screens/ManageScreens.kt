package com.agentic.inventory.ui.screens

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.selection.selectable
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
import androidx.compose.material.icons.filled.Edit
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.FilterChip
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
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.Role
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
    val categories by viewModel.categories.collectAsStateWithLifecycle()
    val message by viewModel.message.collectAsStateWithLifecycle()
    var newName by rememberSaveable { mutableStateOf("") }
    var selectedColorName by rememberSaveable { mutableStateOf(CategoryColorChoices[0].first) }
    val selectedColor = CategoryColorChoices
        .firstOrNull { it.first == selectedColorName }?.second
        ?: CategoryColorChoices[0].second
    var pendingDelete by remember { mutableStateOf<Pair<Long, String>?>(null) }
    var renaming by remember { mutableStateOf<Pair<Long, String>?>(null) }
    val busy by viewModel.busy.collectAsStateWithLifecycle()
    androidx.compose.runtime.LaunchedEffect(Unit) { viewModel.clearMessage() }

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
                                    onClick = { renaming = category.id to category.name }
                                ) {
                                    Icon(
                                        Icons.Filled.Edit,
                                        contentDescription = "Rename category ${category.name}",
                                    )
                                }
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
            Row(
                horizontalArrangement = Arrangement.spacedBy(Spacing.sm),
                modifier = Modifier.horizontalScroll(rememberScrollState()),
            ) {
                CategoryColorChoices.forEach { (name, color) ->
                    Box(
                        Modifier
                            .size(48.dp)
                            .clip(CircleShape)
                            .background(color)
                            .then(
                                if (name == selectedColorName) {
                                    Modifier.border(
                                        3.dp,
                                        MaterialTheme.colorScheme.onBackground,
                                        CircleShape,
                                    )
                                } else Modifier
                            )
                            .selectable(
                                selected = name == selectedColorName,
                                role = Role.RadioButton,
                            ) { selectedColorName = name }
                            .semantics { contentDescription = "Colour $name" }
                    )
                }
            }
            Spacer(Modifier.height(Spacing.md))
            Button(
                onClick = {
                    viewModel.addCategory(newName, colorToHex(selectedColor)) {
                        newName = ""
                    }
                },
                enabled = newName.isNotBlank() && !busy,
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
            body = "If items use this category, the server will refuse unless " +
                "you choose \"Delete and uncategorise\", which clears the " +
                "category on those items. The items themselves stay.",
            confirmLabel = "Delete",
            forceLabel = "Delete and uncategorise items",
            onConfirm = { viewModel.deleteCategory(id); pendingDelete = null },
            onForce = {
                viewModel.deleteCategory(id, force = true); pendingDelete = null
            },
            onDismiss = { pendingDelete = null },
        )
    }

    renaming?.let { (id, currentName) ->
        var name by rememberSaveable(id) { mutableStateOf(currentName) }
        AlertDialog(
            onDismissRequest = { renaming = null },
            title = { Text("Rename category") },
            text = {
                OutlinedTextField(
                    value = name,
                    onValueChange = { name = it },
                    label = { Text("Name") },
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth(),
                )
            },
            confirmButton = {
                TextButton(
                    enabled = name.isNotBlank() && !busy,
                    onClick = {
                        val existing = categories.firstOrNull { it.id == id }
                        // Preserve icon + colour: rename replaces the row.
                        viewModel.renameCategory(
                            id, name, existing?.color, existing?.icon,
                        )
                        renaming = null
                    },
                ) { Text("Save") }
            },
            dismissButton = {
                TextButton(onClick = { renaming = null }) { Text("Cancel") }
            },
        )
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun LocationsScreen(viewModel: ManageViewModel, onBack: () -> Unit) {
    val locations by viewModel.locations.collectAsStateWithLifecycle()
    // All paths in one memoised pass, not rebuilt per row.
    val locationPaths = androidx.compose.runtime.remember(locations) {
        com.agentic.inventory.viewmodels.ManageViewModel
            .locationPaths(locations)
    }
    val message by viewModel.message.collectAsStateWithLifecycle()
    var newName by rememberSaveable { mutableStateOf("") }
    var newNotes by rememberSaveable { mutableStateOf("") }
    var newParentId by rememberSaveable { mutableStateOf<Long?>(null) }
    var pendingDelete by remember { mutableStateOf<Pair<Long, String>?>(null) }
    var editing by remember { mutableStateOf<Long?>(null) }
    val busy by viewModel.busy.collectAsStateWithLifecycle()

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
                                    val path = locationPaths[location.id]
                                        ?: location.name
                                    val sub = listOfNotNull(
                                        path.takeIf { it != location.name },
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
                                IconButton(onClick = { editing = location.id }) {
                                    Icon(
                                        Icons.Filled.Edit,
                                        contentDescription = "Edit location ${location.name}",
                                    )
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
            if (locations.isNotEmpty()) {
                Spacer(Modifier.height(Spacing.md))
                Text("Inside (optional)", style = MaterialTheme.typography.labelLarge)
                Spacer(Modifier.height(Spacing.sm))
                Row(
                    horizontalArrangement = Arrangement.spacedBy(Spacing.sm),
                    modifier = Modifier.horizontalScroll(rememberScrollState()),
                ) {
                    FilterChip(
                        selected = newParentId == null,
                        onClick = { newParentId = null },
                        label = { Text("Top level") },
                    )
                    locations.forEach { location ->
                        FilterChip(
                            selected = newParentId == location.id,
                            onClick = { newParentId = location.id },
                            label = { Text(location.name) },
                        )
                    }
                }
            }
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
                    viewModel.addLocation(newName, newParentId, newNotes) {
                        newName = ""
                        newNotes = ""
                        newParentId = null
                    }
                },
                enabled = newName.isNotBlank() && !busy,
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
            body = "If items or sub-locations use it, the server will refuse " +
                "unless you choose \"Delete and clear references\", which " +
                "clears the location on those items and makes sub-locations " +
                "top-level. Nothing else is deleted.",
            confirmLabel = "Delete",
            forceLabel = "Delete and clear references",
            onConfirm = { viewModel.deleteLocation(id); pendingDelete = null },
            onForce = {
                viewModel.deleteLocation(id, force = true); pendingDelete = null
            },
            onDismiss = { pendingDelete = null },
        )
    }

    editing?.let { editId ->
        val location = locations.firstOrNull { it.id == editId }
        if (location != null) {
            var name by rememberSaveable(editId) { mutableStateOf(location.name) }
            var notes by rememberSaveable(editId) {
                mutableStateOf(location.notes ?: "")
            }
            var parentId by rememberSaveable(editId) {
                mutableStateOf(location.parentId)
            }
            AlertDialog(
                onDismissRequest = { editing = null },
                title = { Text("Edit location") },
                text = {
                    Column {
                        OutlinedTextField(
                            value = name,
                            onValueChange = { name = it },
                            label = { Text("Name") },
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
                        Spacer(Modifier.height(Spacing.md))
                        Text("Inside", style = MaterialTheme.typography.labelLarge)
                        Row(
                            horizontalArrangement = Arrangement.spacedBy(Spacing.sm),
                            modifier = Modifier.horizontalScroll(rememberScrollState()),
                        ) {
                            FilterChip(
                                selected = parentId == null,
                                onClick = { parentId = null },
                                label = { Text("Top level") },
                            )
                            com.agentic.inventory.viewmodels.ManageViewModel
                                .allowedParents(editId, locations)
                                .forEach { candidate ->
                                FilterChip(
                                    selected = parentId == candidate.id,
                                    onClick = { parentId = candidate.id },
                                    label = { Text(candidate.name) },
                                )
                            }
                        }
                    }
                },
                confirmButton = {
                    TextButton(
                        enabled = name.isNotBlank() && !busy,
                        onClick = {
                            viewModel.updateLocation(editId, name, parentId, notes)
                            editing = null
                        },
                    ) { Text("Save") }
                },
                dismissButton = {
                    TextButton(onClick = { editing = null }) { Text("Cancel") }
                },
            )
        }
    }
}

@Composable
private fun ConfirmDeleteDialog(
    title: String,
    body: String,
    confirmLabel: String,
    forceLabel: String,
    onConfirm: () -> Unit,
    onForce: () -> Unit,
    onDismiss: () -> Unit,
) {
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(title) },
        text = {
            Column {
                Text(body)
                Spacer(Modifier.height(Spacing.md))
                TextButton(onClick = onForce) {
                    Text(forceLabel, color = MaterialTheme.colorScheme.error)
                }
            }
        },
        confirmButton = {
            TextButton(onClick = onConfirm) {
                Text(confirmLabel, color = MaterialTheme.colorScheme.error)
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) { Text("Keep it") }
        },
    )
}

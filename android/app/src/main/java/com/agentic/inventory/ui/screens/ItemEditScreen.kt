package com.agentic.inventory.ui.screens

import android.net.Uri
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.PickVisualMediaRequest
import androidx.activity.result.contract.ActivityResultContracts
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
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.filled.AddAPhoto
import androidx.compose.material.icons.filled.ArrowDropDown
import androidx.compose.material.icons.filled.Close
import androidx.compose.material.icons.filled.Star
import androidx.compose.material.icons.outlined.StarBorder
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.InputChip
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.unit.dp
import com.agentic.inventory.data.dto.ItemUpsertDto
import com.agentic.inventory.ui.components.ItemPhoto
import com.agentic.inventory.ui.theme.Spacing
import com.agentic.inventory.data.api.photoUrl
import com.agentic.inventory.util.Barcode
import com.agentic.inventory.util.Format
import com.agentic.inventory.viewmodels.ItemViewModel

/**
 * Create/edit form covering every item field. A photo picked before the item
 * exists is held and uploaded right after creation; for an existing item it
 * uploads immediately.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun ItemEditScreen(
    itemId: Long?, // null = new item
    prefillBarcode: String?,
    viewModel: ItemViewModel,
    serverBaseUrl: String,
    onBack: () -> Unit,
    onSaved: (Long) -> Unit,
) {
    // -1 never matches a real item, so this is null for a new item.
    val existing by viewModel.item(itemId ?: -1L).collectAsState()
    val categories by viewModel.categories.collectAsState()
    val locations by viewModel.locations.collectAsState()
    val busy by viewModel.busy.collectAsState()
    val message by viewModel.message.collectAsState()
    val context = LocalContext.current

    var initialised by remember { mutableStateOf(itemId == null) }
    var title by remember { mutableStateOf("") }
    var creator by remember { mutableStateOf("") }
    var categoryId by remember { mutableStateOf<Long?>(null) }
    var locationId by remember { mutableStateOf<Long?>(null) }
    var format by remember { mutableStateOf("") }
    var platform by remember { mutableStateOf("") }
    var condition by remember { mutableStateOf("") }
    var barcode by remember { mutableStateOf(prefillBarcode ?: "") }
    var isbn by remember {
        mutableStateOf(prefillBarcode?.let { Barcode.isbnFromBarcode(it) } ?: "")
    }
    var price by remember { mutableStateOf("") }
    var purchaseDate by remember { mutableStateOf("") }
    var purchaseSource by remember { mutableStateOf("") }
    var notes by remember { mutableStateOf("") }
    var rating by remember { mutableIntStateOf(0) }
    val tags = remember { mutableStateListOf<String>() }
    var tagInput by remember { mutableStateOf("") }
    var pendingPhoto by remember { mutableStateOf<Uri?>(null) }

    LaunchedEffect(existing) {
        val e = existing
        if (e != null && !initialised) {
            title = e.title
            creator = e.creator ?: ""
            categoryId = e.categoryId
            locationId = e.locationId
            format = e.format ?: ""
            platform = e.platform ?: ""
            condition = e.condition ?: ""
            barcode = e.barcode ?: ""
            isbn = e.isbn ?: ""
            price = Format.centsToEditable(e.purchasePriceCents)
            purchaseDate = e.purchaseDate ?: ""
            purchaseSource = e.purchaseSource ?: ""
            notes = e.notes ?: ""
            rating = e.rating ?: 0
            tags.clear(); tags.addAll(e.tags)
            initialised = true
        }
    }

    val photoPicker = rememberLauncherForActivityResult(
        ActivityResultContracts.PickVisualMedia()
    ) { uri ->
        if (uri != null) {
            if (itemId != null) {
                readAndUpload(context, uri) { bytes, name, mime ->
                    viewModel.uploadPhoto(itemId, bytes, name, mime)
                }
            } else {
                pendingPhoto = uri
            }
        }
    }

    fun save() {
        val body = ItemUpsertDto(
            title = title.trim(),
            creator = creator.trim().ifBlank { null },
            categoryId = categoryId,
            format = format.trim().ifBlank { null },
            platform = platform.trim().ifBlank { null },
            condition = condition.trim().ifBlank { null },
            locationId = locationId,
            barcode = barcode.trim().ifBlank { null },
            isbn = isbn.trim().ifBlank { null },
            purchasePriceCents = Format.parsePriceToCents(price),
            purchaseDate = purchaseDate.trim().ifBlank { null },
            purchaseSource = purchaseSource.trim().ifBlank { null },
            notes = notes.trim().ifBlank { null },
            rating = rating.takeIf { it > 0 },
            tags = tags.toList(),
        )
        viewModel.save(itemId, body) { saved ->
            val uri = pendingPhoto
            if (uri != null) {
                readAndUpload(context, uri) { bytes, name, mime ->
                    viewModel.uploadPhoto(saved.id, bytes, name, mime)
                }
            }
            onSaved(saved.id)
        }
    }

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text(if (itemId == null) "Add item" else "Edit item") },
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
                .verticalScroll(rememberScrollState())
                .padding(horizontal = Spacing.lg)
        ) {
            if (message != null) {
                Text(message!!, color = MaterialTheme.colorScheme.error)
                Spacer(Modifier.height(Spacing.md))
            }

            // Photo
            val current = existing
            if (current != null) {
                ItemPhoto(
                    photoUrl = current.photoIds.firstOrNull()
                        ?.let { photoUrl(serverBaseUrl, it) },
                    item = current,
                    modifier = Modifier.fillMaxWidth().height(200.dp),
                )
                Spacer(Modifier.height(Spacing.md))
            }
            OutlinedButton(
                onClick = {
                    photoPicker.launch(
                        PickVisualMediaRequest(ActivityResultContracts.PickVisualMedia.ImageOnly)
                    )
                },
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth().height(52.dp),
            ) {
                Icon(Icons.Filled.AddAPhoto, contentDescription = null)
                Spacer(Modifier.size(Spacing.sm))
                Text(
                    when {
                        pendingPhoto != null -> "Photo chosen — uploads on save"
                        itemId == null -> "Add a cover photo"
                        else -> "Add / replace cover photo"
                    }
                )
            }
            Spacer(Modifier.height(Spacing.lg))

            Field(title, { title = it }, "Title *")
            Field(creator, { creator = it }, "Creator (author / director / studio)")

            PickerField(
                label = "Category",
                value = categories.firstOrNull { it.id == categoryId }?.name ?: "None",
                options = listOf<Pair<Long?, String>>(null to "None") +
                    categories.map { it.id to it.name },
                onPick = { categoryId = it },
            )
            PickerField(
                label = "Location",
                value = locations.firstOrNull { it.id == locationId }?.name ?: "None",
                options = listOf<Pair<Long?, String>>(null to "None") +
                    locations.map { it.id to it.name },
                onPick = { locationId = it },
            )

            Field(format, { format = it }, "Format (Paperback, Blu-ray, Cartridge…)")
            Field(platform, { platform = it }, "Platform (PS5, Switch, PC…)")
            PickerField(
                label = "Condition",
                value = condition.ifBlank { "Not set" },
                options = listOf("", "Mint", "Very good", "Good", "Fair", "Poor")
                    .map { it to it.ifBlank { "Not set" } },
                onPick = { condition = it },
            )

            Field(barcode, { barcode = it }, "Barcode", KeyboardType.Number)
            if (barcode.isNotBlank() && !Barcode.isPlausible(barcode)) {
                Text(
                    "That barcode's checksum doesn't look right — double-check it.",
                    color = MaterialTheme.colorScheme.error,
                    style = MaterialTheme.typography.bodySmall,
                )
                Spacer(Modifier.height(Spacing.sm))
            }
            Field(isbn, { isbn = it }, "ISBN")
            if (isbn.isNotBlank() && !Barcode.isValidIsbn(isbn)) {
                Text(
                    "That ISBN's checksum doesn't look right — double-check it.",
                    color = MaterialTheme.colorScheme.error,
                    style = MaterialTheme.typography.bodySmall,
                )
                Spacer(Modifier.height(Spacing.sm))
            }

            Field(
                price, { price = it },
                "Purchase price (${Format.currencySymbol()})",
                KeyboardType.Decimal,
            )
            Field(purchaseDate, { purchaseDate = it }, "Purchase date (YYYY-MM-DD)")
            Field(purchaseSource, { purchaseSource = it }, "Bought from")

            // Rating
            Text("Your rating", style = MaterialTheme.typography.labelLarge)
            Row {
                for (star in 1..5) {
                    IconButton(onClick = { rating = if (rating == star) 0 else star }) {
                        Icon(
                            if (star <= rating) Icons.Filled.Star
                            else Icons.Outlined.StarBorder,
                            contentDescription = "Rate $star of 5",
                            tint = MaterialTheme.colorScheme.tertiary,
                            modifier = Modifier.size(32.dp),
                        )
                    }
                }
            }
            Spacer(Modifier.height(Spacing.md))

            // Tags
            Text("Tags", style = MaterialTheme.typography.labelLarge)
            if (tags.isNotEmpty()) {
                Row(
                    horizontalArrangement = Arrangement.spacedBy(Spacing.sm),
                    modifier = Modifier.padding(vertical = Spacing.sm),
                ) {
                    tags.forEach { tag ->
                        InputChip(
                            selected = false,
                            onClick = { tags.remove(tag) },
                            label = { Text(tag) },
                            trailingIcon = {
                                Icon(
                                    Icons.Filled.Close,
                                    contentDescription = "Remove tag $tag",
                                    modifier = Modifier.size(16.dp),
                                )
                            },
                        )
                    }
                }
            }
            Row(verticalAlignment = Alignment.CenterVertically) {
                OutlinedTextField(
                    value = tagInput,
                    onValueChange = { tagInput = it },
                    label = { Text("Add a tag") },
                    singleLine = true,
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.weight(1f),
                )
                Spacer(Modifier.size(Spacing.sm))
                OutlinedButton(
                    onClick = {
                        val t = tagInput.trim().lowercase()
                        if (t.isNotEmpty() && t !in tags) tags.add(t)
                        tagInput = ""
                    },
                    shape = RoundedCornerShape(16.dp),
                ) { Text("Add") }
            }
            Spacer(Modifier.height(Spacing.lg))

            OutlinedTextField(
                value = notes,
                onValueChange = { notes = it },
                label = { Text("Notes") },
                minLines = 3,
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth(),
            )
            Spacer(Modifier.height(Spacing.xl))

            Button(
                onClick = { save() },
                enabled = !busy && title.isNotBlank(),
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth().height(56.dp),
            ) {
                if (busy) {
                    CircularProgressIndicator(
                        modifier = Modifier.size(22.dp),
                        color = MaterialTheme.colorScheme.onPrimary,
                    )
                    Spacer(Modifier.size(Spacing.md))
                }
                Text(if (itemId == null) "Add to library" else "Save changes")
            }
            Spacer(Modifier.height(Spacing.xxl))
        }
    }
}

@Composable
private fun Field(
    value: String,
    onChange: (String) -> Unit,
    label: String,
    keyboardType: KeyboardType = KeyboardType.Text,
) {
    OutlinedTextField(
        value = value,
        onValueChange = onChange,
        label = { Text(label) },
        singleLine = true,
        keyboardOptions = KeyboardOptions(keyboardType = keyboardType),
        shape = RoundedCornerShape(16.dp),
        modifier = Modifier.fillMaxWidth().padding(bottom = Spacing.md),
    )
}

@Composable
private fun <T> PickerField(
    label: String,
    value: String,
    options: List<Pair<T, String>>,
    onPick: (T) -> Unit,
) {
    var open by remember { mutableStateOf(false) }
    Box(Modifier.fillMaxWidth().padding(bottom = Spacing.md)) {
        OutlinedTextField(
            value = value,
            onValueChange = {},
            readOnly = true,
            label = { Text(label) },
            trailingIcon = { Icon(Icons.Filled.ArrowDropDown, contentDescription = null) },
            shape = RoundedCornerShape(16.dp),
            modifier = Modifier.fillMaxWidth(),
        )
        // Transparent overlay: a read-only text field swallows clicks, so
        // the tap target sits on top of it.
        Box(
            Modifier
                .matchParentSize()
                .clickable { open = true }
        )
        DropdownMenu(expanded = open, onDismissRequest = { open = false }) {
            options.forEach { (id, name) ->
                DropdownMenuItem(
                    text = { Text(name) },
                    onClick = { onPick(id); open = false },
                )
            }
        }
    }
}

private fun readAndUpload(
    context: android.content.Context,
    uri: Uri,
    upload: (ByteArray, String, String) -> Unit,
) {
    // Reading a picked image is quick; do it off the composition thread via
    // the resolver on a background thread to avoid jank on large photos.
    Thread {
        runCatching {
            val mime = context.contentResolver.getType(uri) ?: "image/jpeg"
            val bytes = context.contentResolver.openInputStream(uri)?.use { it.readBytes() }
                ?: return@runCatching
            val ext = when (mime) {
                "image/png" -> "png"
                "image/webp" -> "webp"
                else -> "jpg"
            }
            upload(bytes, "cover.$ext", mime)
        }
    }.start()
}

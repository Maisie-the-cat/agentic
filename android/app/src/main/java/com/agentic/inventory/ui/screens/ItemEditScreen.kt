package com.agentic.inventory.ui.screens

import com.agentic.inventory.ui.icons.AppIcons

import android.net.Uri
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.PickVisualMediaRequest
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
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
import androidx.compose.material.icons.filled.ArrowDropDown
import androidx.compose.material.icons.filled.Close
import androidx.compose.material.icons.filled.Star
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
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.unit.dp
import com.agentic.inventory.data.dto.ItemUpsertDto
import com.agentic.inventory.data.metadata.BookMetadata
import com.agentic.inventory.data.metadata.IsbnLookup
import com.agentic.inventory.ui.components.ItemPhoto
import com.agentic.inventory.ui.theme.Spacing
import com.agentic.inventory.data.api.photoUrl
import com.agentic.inventory.util.Barcode
import com.agentic.inventory.data.repository.Outcome
import com.agentic.inventory.util.Format
import com.agentic.inventory.util.PhotoProcessing
import com.agentic.inventory.viewmodels.ItemViewModel
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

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
    isbnLookupEnabled: Boolean = false,
    onBack: () -> Unit,
    onSaved: (Long) -> Unit,
) {
    // -1 never matches a real item, so this is null for a new item.
    val existing by viewModel.item(itemId ?: -1L).collectAsStateWithLifecycle()
    val categories by viewModel.categories.collectAsStateWithLifecycle()
    val locations by viewModel.locations.collectAsStateWithLifecycle()
    val busy by viewModel.busy.collectAsStateWithLifecycle()
    val message by viewModel.message.collectAsStateWithLifecycle()
    val context = LocalContext.current
    val scope = rememberCoroutineScope()

    var initialised by rememberSaveable(itemId) { mutableStateOf(itemId == null) }
    var title by rememberSaveable { mutableStateOf("") }
    var creator by rememberSaveable { mutableStateOf("") }
    var categoryId by rememberSaveable { mutableStateOf<Long?>(null) }
    var locationId by rememberSaveable { mutableStateOf<Long?>(null) }
    var format by rememberSaveable { mutableStateOf("") }
    var platform by rememberSaveable { mutableStateOf("") }
    var condition by rememberSaveable { mutableStateOf("") }
    var barcode by rememberSaveable { mutableStateOf(prefillBarcode ?: "") }
    var isbn by rememberSaveable {
        mutableStateOf(prefillBarcode?.let { Barcode.isbnFromBarcode(it) } ?: "")
    }
    var price by rememberSaveable { mutableStateOf("") }
    var purchaseDate by rememberSaveable { mutableStateOf("") }
    var purchaseSource by rememberSaveable { mutableStateOf("") }
    var notes by rememberSaveable { mutableStateOf("") }
    var rating by rememberSaveable { mutableIntStateOf(0) }
    // Tags survive rotation/process death: packed into saveable state
    // (a SnapshotStateList is not saveable). U+0001 cannot be typed in
    // the tag field in practice and is stripped on add.
    var tagsPacked by rememberSaveable { mutableStateOf("") }
    val tags: List<String> =
        if (tagsPacked.isEmpty()) emptyList() else tagsPacked.split("\u0001")
    fun setTags(newTags: List<String>) {
        tagsPacked = newTags.joinToString("\u0001")
    }
    var tagInput by rememberSaveable { mutableStateOf("") }
    var pendingPhoto by rememberSaveable { mutableStateOf<String?>(null) }

    var loadError by rememberSaveable(itemId) { mutableStateOf<String?>(null) }
    var loadRetry by rememberSaveable(itemId) { mutableIntStateOf(0) }
    // The updated_at this form was initialised from, sent back as
    // expected_updated_at so the server 409s instead of letting a
    // stale form overwrite a newer edit.
    var baseUpdatedAt by rememberSaveable(itemId) { mutableStateOf<String?>(null) }
    var refreshDone by rememberSaveable(itemId) { mutableStateOf(itemId == null) }
    var conflict by rememberSaveable(itemId) { mutableStateOf(false) }
    // Deleted while editing (or cache cleared by a server change):
    // the form must not save over a gone item.
    val deletedWhileEditing = initialised && itemId != null && existing == null

    LaunchedEffect(itemId, loadRetry) {
        viewModel.clearMessage()
        if (itemId != null && !initialised) {
            loadError = null
            refreshDone = false
            viewModel.refreshItem(itemId) { result ->
                if (result is Outcome.Err) loadError = result.message
                refreshDone = true
            }
            // Never spin forever: if the item still has not loaded
            // after 15s, say so and offer a retry.
            kotlinx.coroutines.delay(15_000)
            if (!initialised && loadError == null) {
                loadError = "Loading this item timed out. " +
                    "Check the server connection and try again."
                refreshDone = true
            }
        }
    }

    // Initialise only once the refresh has settled (or failed, in
    // which case the cached copy is used and expected_updated_at
    // still protects the save): initialising from cache while a
    // refresh is in flight would bake in stale values that the
    // refresh then cannot update without clobbering typing.
    LaunchedEffect(existing, refreshDone) {
        val e = existing
        if (e != null && !initialised && refreshDone) {
            baseUpdatedAt = e.updatedAt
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
            setTags(e.tags)
            initialised = true
        }
    }

    // Opt-in ISBN metadata suggestion (Open Library / Google Books).
    // Only for a new item with a scanned ISBN, only if the user enabled
    // it in Settings, and only applied on explicit confirmation to
    // fields that are still blank.
    var suggestion by remember { mutableStateOf<BookMetadata?>(null) }
    var suggestionDismissed by rememberSaveable { mutableStateOf(false) }
    LaunchedEffect(prefillBarcode, isbnLookupEnabled) {
        val code = prefillBarcode ?: return@LaunchedEffect
        if (itemId != null || !isbnLookupEnabled) return@LaunchedEffect
        if (!Barcode.isValidIsbn(code)) return@LaunchedEffect
        // lookup() returns null on failure and rethrows cancellation.
        suggestion = IsbnLookup().lookup(code)
    }

    fun applySuggestion(meta: BookMetadata) {
        if (title.isBlank()) meta.title?.let { title = it }
        if (creator.isBlank()) meta.author?.let { creator = it }
        if (purchaseSource.isBlank()) meta.publisher?.let { purchaseSource = it }
        if (notes.isBlank()) meta.year?.let { notes = "Published $it" }
        val cover = meta.coverUrl
        if (cover != null && pendingPhoto == null) {
            scope.launch {
                // The cover URL is third-party data: downloadCover
                // enforces https + host allowlist, redirect checks,
                // timeouts, size cap and image-type sniffing.
                val downloaded = IsbnLookup().downloadCover(cover)
                if (downloaded == null) {
                    viewModel.reportError(
                        "The suggested cover image couldn't be fetched " +
                            "safely, so it was skipped. The other details " +
                            "were still filled in."
                    )
                } else {
                    val (bytes, mime) = downloaded
                    val ext = when (mime) {
                        "image/png" -> "png"
                        "image/webp" -> "webp"
                        "image/gif" -> "gif"
                        else -> "jpg"
                    }
                    val file = withContext(Dispatchers.IO) {
                        // Sweep covers from abandoned earlier edits.
                        context.cacheDir.listFiles()
                            ?.filter { it.name.startsWith("isbn-cover-") }
                            ?.forEach { runCatching { it.delete() } }
                        java.io.File(
                            context.cacheDir,
                            "isbn-cover-${System.currentTimeMillis()}.$ext",
                        ).apply { writeBytes(bytes) }
                    }
                    pendingPhoto = Uri.fromFile(file).toString()
                }
            }
        }
        suggestionDismissed = true
    }

    val photoPicker = rememberLauncherForActivityResult(
        ActivityResultContracts.PickVisualMedia()
    ) { uri ->
        if (uri != null) {
            if (itemId != null) {
                scope.launch {
                    readPhoto(context, uri)
                        .onSuccess { (bytes, name, mime) ->
                            viewModel.uploadPhoto(itemId, bytes, name, mime)
                        }
                        .onFailure { viewModel.reportError(it.message ?: "Couldn't read that photo.") }
                }
            } else {
                pendingPhoto = uri.toString()
            }
        }
    }

    // Client-side validation mirroring the server's limits, so a typo is
    // caught here instead of silently clearing a field or bouncing off 400.
    val priceValid = price.isBlank() || Format.parsePriceToCents(price) != null
    val dateValid = purchaseDate.isBlank() || runCatching {
        java.time.LocalDate.parse(purchaseDate.trim())
    }.isSuccess
    val formValid = title.isNotBlank() && title.trim().length <= 500 &&
        priceValid && dateValid && initialised && !deletedWhileEditing

    fun save() {
        if (!formValid) return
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
        viewModel.save(
            itemId, body,
            expectedUpdatedAt = if (itemId == null) null else baseUpdatedAt,
            onConflict = {
                // Server copy changed under this form: offer reload
                // instead of silently overwriting or dead-ending.
                conflict = true
                viewModel.refreshItem(itemId!!) { }
            },
        ) { saved ->
            val uriString = pendingPhoto
            if (uriString == null) {
                onSaved(saved.id)
            } else {
                // Upload first, then navigate: navigating immediately used
                // to race the upload and hide its failure.
                scope.launch {
                    readPhoto(context, Uri.parse(uriString))
                        .onSuccess { (bytes, name, mime) ->
                            viewModel.uploadPhoto(
                                saved.id, bytes, name, mime,
                                onDone = { onSaved(saved.id) },
                                // Item is saved; staying on the create
                                // form invites a duplicate on re-save.
                                onFailed = { onSaved(saved.id) },
                            )
                        }
                        .onFailure {
                            viewModel.reportError(
                                it.message ?: "Item saved, but the photo couldn't be read."
                            )
                            onSaved(saved.id)
                        }
                }
            }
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
            if (initialised && loadError != null && itemId != null) {
                Text(
                    "Couldn't refresh this item from the server " +
                        "($loadError), so the form shows the cached " +
                        "copy. Saving is still protected: if the " +
                        "server copy has changed, the save will be " +
                        "refused rather than overwriting it.",
                    color = MaterialTheme.colorScheme.error,
                    style = MaterialTheme.typography.bodyLarge,
                )
                Spacer(Modifier.height(Spacing.md))
            }
            if (conflict) {
                Text(
                    "This item was changed on the server since you " +
                        "opened it, so your edit was not saved over " +
                        "the newer version. Reload to see the current " +
                        "values (your typed changes here will be lost), " +
                        "then re-apply them if still needed.",
                    color = MaterialTheme.colorScheme.error,
                    style = MaterialTheme.typography.bodyLarge,
                )
                Spacer(Modifier.height(Spacing.sm))
                OutlinedButton(onClick = {
                    conflict = false
                    initialised = false
                    loadRetry++
                }) { Text("Reload current version") }
                Spacer(Modifier.height(Spacing.md))
            }
            if (deletedWhileEditing) {
                Text(
                    "This item no longer exists on the server (it may " +
                        "have been deleted on another device), so it " +
                        "can't be edited or saved.",
                    color = MaterialTheme.colorScheme.error,
                    style = MaterialTheme.typography.bodyLarge,
                )
                Spacer(Modifier.height(Spacing.md))
            } else if (!initialised) {
                val error = loadError
                if (error != null) {
                    Text(
                        "Couldn't load this item: $error",
                        color = MaterialTheme.colorScheme.error,
                        style = MaterialTheme.typography.bodyLarge,
                    )
                    Spacer(Modifier.height(Spacing.sm))
                    OutlinedButton(onClick = { loadRetry++ }) {
                        Text("Try again")
                    }
                } else {
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        CircularProgressIndicator(modifier = Modifier.size(20.dp))
                        Spacer(Modifier.size(Spacing.sm))
                        Text("Loading item…")
                    }
                }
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
                Icon(AppIcons.AddAPhoto, contentDescription = null)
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

            val meta = suggestion
            if (meta != null && !suggestionDismissed) {
                androidx.compose.material3.Card(
                    shape = RoundedCornerShape(16.dp),
                    colors = androidx.compose.material3.CardDefaults.cardColors(
                        containerColor = MaterialTheme.colorScheme.secondaryContainer
                    ),
                    modifier = Modifier.fillMaxWidth().padding(bottom = Spacing.md),
                ) {
                    Column(Modifier.padding(Spacing.lg)) {
                        Text(
                            "Found on ${meta.source}",
                            style = MaterialTheme.typography.labelLarge,
                        )
                        meta.title?.let {
                            Text(it, style = MaterialTheme.typography.titleMedium)
                        }
                        listOfNotNull(meta.author, meta.publisher, meta.year)
                            .takeIf { it.isNotEmpty() }
                            ?.let {
                                Text(
                                    it.joinToString(" · "),
                                    style = MaterialTheme.typography.bodyMedium,
                                )
                            }
                        Text(
                            "Applying fills only fields you haven't typed in.",
                            style = MaterialTheme.typography.bodySmall,
                        )
                        Row {
                            Button(onClick = { applySuggestion(meta) }) {
                                Text("Use these details")
                            }
                            Spacer(Modifier.size(Spacing.sm))
                            OutlinedButton(
                                onClick = { suggestionDismissed = true }
                            ) { Text("No thanks") }
                        }
                    }
                }
            }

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
                isError = !priceValid,
                supportingText = if (!priceValid) {
                    "Enter an amount like 12.99"
                } else {
                    null
                },
            )
            Field(
                purchaseDate, { purchaseDate = it }, "Purchase date (YYYY-MM-DD)",
                isError = !dateValid,
                supportingText = if (!dateValid) "Use YYYY-MM-DD" else null,
            )
            Field(purchaseSource, { purchaseSource = it }, "Bought from")

            // Rating
            Text("Your rating", style = MaterialTheme.typography.labelLarge)
            Row {
                for (star in 1..5) {
                    IconButton(onClick = { rating = if (rating == star) 0 else star }) {
                        Icon(
                            if (star <= rating) Icons.Filled.Star
                            else AppIcons.StarBorder,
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
                @OptIn(ExperimentalLayoutApi::class)
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(Spacing.sm),
                    verticalArrangement = Arrangement.spacedBy(Spacing.sm),
                    modifier = Modifier.padding(vertical = Spacing.sm),
                ) {
                    tags.forEach { tag ->
                        InputChip(
                            selected = false,
                            onClick = { setTags(tags - tag) },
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
                        when {
                            t.isEmpty() -> Unit
                            t.length > 100 ->
                                viewModel.reportError("Tags can be at most 100 characters.")
                            tags.size >= 50 ->
                                viewModel.reportError("An item can have at most 50 tags.")
                            tags.none { it.equals(t, ignoreCase = true) } ->
                                setTags(tags + t.replace("\u0001", ""))
                        }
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
                enabled = !busy && formValid,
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
    isError: Boolean = false,
    supportingText: String? = null,
) {
    OutlinedTextField(
        value = value,
        onValueChange = onChange,
        label = { Text(label) },
        singleLine = true,
        isError = isError,
        supportingText = supportingText?.let { { Text(it) } },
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
                .semantics { contentDescription = "$label: $value. Tap to change." }
                .clickable(role = Role.Button) { open = true }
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

internal data class PhotoData(val bytes: ByteArray, val name: String, val mime: String)

/**
 * Read a picked photo off the main thread and prepare it for upload:
 * EXIF/GPS stripped (orientation applied), HEIC transcoded to JPEG
 * where the device can decode it, and anything over the server's
 * 10 MB limit downscaled to fit. Failures are reported to the user
 * instead of being swallowed.
 */
internal suspend fun readPhoto(
    context: android.content.Context,
    uri: Uri,
): Result<PhotoData> = withContext(Dispatchers.IO) {
    try {
        val bytes = context.contentResolver.openInputStream(uri)?.use { input ->
            // Read with a cap so a huge file can't OOM the app; the cap
            // is above the upload limit because oversize photos are
            // downscaled rather than refused.
            val buffer = ByteArray(64 * 1024)
            val out = java.io.ByteArrayOutputStream()
            var total = 0
            while (true) {
                val read = input.read(buffer)
                if (read < 0) break
                total += read
                require(total <= PhotoProcessing.MAX_READ_BYTES) {
                    "That photo is too large to process on this phone."
                }
                out.write(buffer, 0, read)
            }
            out.toByteArray()
        } ?: error("Couldn't open that photo.")
        val processed = PhotoProcessing.process(bytes).getOrThrow()
        Result.success(PhotoData(processed.bytes, processed.name, processed.mime))
    } catch (t: kotlinx.coroutines.CancellationException) {
        throw t // never swallow cancellation as a photo error
    } catch (t: Throwable) {
        Result.failure(t)
    } finally {
        // Our own cache files (downloaded ISBN covers) are deleted
        // once read; user-picked content:// photos never are.
        if (uri.scheme == "file") {
            val path = uri.path
            if (path != null &&
                path.startsWith(context.cacheDir.absolutePath)
            ) {
                runCatching { java.io.File(path).delete() }
            }
        }
    }
}

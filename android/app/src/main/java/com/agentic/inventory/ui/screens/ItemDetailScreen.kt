package com.agentic.inventory.ui.screens

import com.agentic.inventory.ui.icons.AppIcons

import android.net.Uri
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.PickVisualMediaRequest
import androidx.activity.result.contract.ActivityResultContracts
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
import androidx.compose.material.icons.filled.Star
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.pager.HorizontalPager
import androidx.compose.foundation.pager.rememberPagerState
import androidx.compose.ui.draw.clip
import androidx.compose.foundation.layout.width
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
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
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
import java.io.File
import kotlinx.coroutines.launch

@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
fun ItemDetailScreen(
    itemId: Long,
    viewModel: ItemViewModel,
    serverBaseUrl: String,
    coverPhotoId: Long? = null,
    onSetCover: (Long) -> Unit = {},
    onBack: () -> Unit,
    onEdit: (Long) -> Unit,
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()

    fun uploadFrom(uri: Uri, deleteOriginalAfter: Boolean = false) {
        scope.launch {
            try {
                readPhoto(context, uri)
                    .onSuccess { (bytes, name, mime) ->
                        viewModel.uploadPhoto(itemId, bytes, name, mime)
                    }
                    .onFailure {
                        viewModel.reportError(
                            it.message ?: "Couldn't read that photo."
                        )
                    }
            } finally {
                // Camera originals carry EXIF/GPS and live in our
                // cache: delete once read (the upload is the
                // stripped copy). Picked photos are the user's and
                // are never deleted.
                if (deleteOriginalAfter) {
                    runCatching { context.contentResolver.delete(uri, null, null) }
                }
            }
        }
    }

    val photoPicker = rememberLauncherForActivityResult(
        ActivityResultContracts.PickVisualMedia()
    ) { uri -> if (uri != null) uploadFrom(uri) }

    // Saveable: rotating (or the system reclaiming the activity) while
    // the camera app is in front must not lose where the photo went.
    var cameraUriString by rememberSaveable { mutableStateOf<String?>(null) }
    val cameraLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.TakePicture()
    ) { success ->
        val uri = cameraUriString?.let { Uri.parse(it) }
        if (success && uri != null) {
            uploadFrom(uri, deleteOriginalAfter = true)
        } else if (uri != null) {
            // Cancelled capture: don't leave the (possibly partial,
            // EXIF-bearing) original in cache.
            runCatching { context.contentResolver.delete(uri, null, null) }
        }
        cameraUriString = null
    }

    fun launchCamera() {
        val dir = File(context.cacheDir, "camera").apply { mkdirs() }
        // Sweep any originals left by earlier captures that were
        // never read (process death mid-flow): EXIF/GPS must not
        // accumulate in cache.
        dir.listFiles()?.forEach { runCatching { it.delete() } }
        val file = File(dir, "photo-${System.currentTimeMillis()}.jpg")
        val uri = androidx.core.content.FileProvider.getUriForFile(
            context, context.packageName + ".fileprovider", file,
        )
        cameraUriString = uri.toString()
        cameraLauncher.launch(uri)
    }
    val item by viewModel.item(itemId).collectAsStateWithLifecycle()
    val categories by viewModel.categories.collectAsStateWithLifecycle()
    val message by viewModel.message.collectAsStateWithLifecycle()
    val busy by viewModel.busy.collectAsStateWithLifecycle()
    var showDelete by rememberSaveable { mutableStateOf(false) }
    var showLend by rememberSaveable { mutableStateOf(false) }

    LaunchedEffect(itemId) {
        viewModel.clearMessage()
        viewModel.refreshItem(itemId)
    }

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
                    // No edit/delete for an item that is gone (deleted
                    // on the server / another device).
                    if (item != null) {
                    IconButton(onClick = { onEdit(itemId) }) {
                        Icon(Icons.Filled.Edit, contentDescription = "Edit item")
                    }
                    IconButton(onClick = { showDelete = true }) {
                        Icon(Icons.Filled.Delete, contentDescription = "Delete item")
                    }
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
            // Photo gallery: swipeable pager (cover first) plus a
            // thumbnail grid. Cover choice is device-local (the server
            // has no cover concept).
            val orderedPhotoIds = remember(current.photoIds, coverPhotoId) {
                val cover = coverPhotoId?.takeIf { it in current.photoIds }
                    ?: current.photoIds.firstOrNull()
                listOfNotNull(cover) + current.photoIds.filter { it != cover }
            }
            if (orderedPhotoIds.isEmpty()) {
                ItemPhoto(
                    photoUrl = null,
                    item = current,
                    modifier = Modifier.fillMaxWidth().aspectRatio(1.4f),
                )
            } else {
                val pagerState = rememberPagerState(
                    pageCount = { orderedPhotoIds.size },
                )
                val page = pagerState.currentPage
                    .coerceIn(0, orderedPhotoIds.lastIndex)
                val currentPhotoId = orderedPhotoIds[page]
                HorizontalPager(
                    state = pagerState,
                    modifier = Modifier.fillMaxWidth(),
                    pageSpacing = Spacing.md,
                ) { index ->
                    ItemPhoto(
                        photoUrl = photoUrl(serverBaseUrl, orderedPhotoIds[index]),
                        item = current,
                        modifier = Modifier
                            .fillMaxWidth()
                            .aspectRatio(1.15f),
                    )
                }
                Row(
                    Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.SpaceBetween,
                ) {
                    Text(
                        "Photo ${page + 1} of ${orderedPhotoIds.size}",
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.padding(top = 14.dp),
                    )
                    Row {
                        if (page == 0) {
                            TextButton(onClick = {}, enabled = false) {
                                Icon(
                                    Icons.Filled.Star,
                                    contentDescription = null,
                                    modifier = Modifier.size(18.dp),
                                )
                                Spacer(Modifier.size(Spacing.xs))
                                Text("Cover")
                            }
                        } else {
                            TextButton(
                                onClick = { onSetCover(currentPhotoId) },
                                enabled = !busy,
                            ) { Text("Set as cover") }
                        }
                        TextButton(
                            onClick = {
                                viewModel.deletePhoto(currentPhotoId, current.id)
                            },
                            enabled = !busy,
                        ) {
                            Icon(
                                Icons.Filled.Delete,
                                contentDescription = null,
                                modifier = Modifier.size(18.dp),
                            )
                            Spacer(Modifier.size(Spacing.xs))
                            Text("Delete")
                        }
                    }
                }
                if (orderedPhotoIds.size > 1) {
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(Spacing.sm),
                        verticalArrangement = Arrangement.spacedBy(Spacing.sm),
                        modifier = Modifier.padding(bottom = Spacing.md),
                    ) {
                        orderedPhotoIds.forEachIndexed { index, photoId ->
                            ItemPhoto(
                                photoUrl = photoUrl(serverBaseUrl, photoId),
                                item = current,
                                modifier = Modifier
                                    .size(72.dp)
                                    .clip(RoundedCornerShape(12.dp))
                                    .border(
                                        width = if (index == page) 3.dp else 0.dp,
                                        color = MaterialTheme.colorScheme.primary,
                                        shape = RoundedCornerShape(12.dp),
                                    )
                                    .clickable {
                                        scope.launch {
                                            pagerState.animateScrollToPage(index)
                                        }
                                    },
                            )
                        }
                    }
                }
            }
            Row(
                Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(Spacing.md),
            ) {
                OutlinedButton(
                    onClick = {
                        photoPicker.launch(
                            PickVisualMediaRequest(
                                ActivityResultContracts.PickVisualMedia.ImageOnly
                            )
                        )
                    },
                    enabled = !busy,
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.weight(1f).height(52.dp),
                ) {
                    Icon(AppIcons.AddAPhoto, contentDescription = null)
                    Spacer(Modifier.size(Spacing.sm))
                    Text("Add photo")
                }
                OutlinedButton(
                    onClick = { launchCamera() },
                    enabled = !busy,
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.weight(1f).height(52.dp),
                ) {
                    Icon(AppIcons.PhotoCamera, contentDescription = null)
                    Spacer(Modifier.size(Spacing.sm))
                    Text("Take photo")
                }
            }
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
                            enabled = !busy,
                            shape = RoundedCornerShape(16.dp),
                            modifier = Modifier.fillMaxWidth().height(52.dp),
                        ) {
                            Icon(AppIcons.KeyboardReturn, contentDescription = null)
                            Spacer(Modifier.size(Spacing.sm))
                            Text("Mark returned")
                        }
                    }
                }
            } else {
                OutlinedButton(
                    onClick = { showLend = true },
                    enabled = !busy,
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.fillMaxWidth().height(52.dp),
                ) {
                    Icon(AppIcons.Handshake, contentDescription = null)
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
        var borrower by rememberSaveable { mutableStateOf("") }
        var dueDate by rememberSaveable { mutableStateOf("") }
        var notes by rememberSaveable { mutableStateOf("") }
        val dueDateValid = dueDate.isBlank() || runCatching {
            java.time.LocalDate.parse(dueDate.trim())
        }.isSuccess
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
                        isError = !dueDateValid,
                        supportingText = if (!dueDateValid) {
                            { Text("Use YYYY-MM-DD, e.g. 2027-01-31") }
                        } else {
                            null
                        },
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
                    enabled = borrower.isNotBlank() && dueDateValid && !busy,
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

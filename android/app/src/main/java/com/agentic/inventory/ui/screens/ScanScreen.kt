package com.agentic.inventory.ui.screens

import android.Manifest
import android.content.pm.PackageManager
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.camera.core.CameraSelector
import androidx.camera.core.ImageAnalysis
import androidx.camera.core.ImageProxy
import androidx.camera.core.Preview
import androidx.camera.lifecycle.ProcessCameraProvider
import androidx.camera.view.PreviewView
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material3.Button
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.SegmentedButton
import androidx.compose.material3.SegmentedButtonDefaults
import androidx.compose.material3.SingleChoiceSegmentedButtonRow
import androidx.compose.material3.TextButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.unit.dp
import androidx.compose.ui.viewinterop.AndroidView
import androidx.core.content.ContextCompat
import androidx.lifecycle.compose.LocalLifecycleOwner
import com.agentic.inventory.ui.theme.Spacing
import com.agentic.inventory.util.Barcode
import com.agentic.inventory.data.repository.Outcome
import com.agentic.inventory.viewmodels.ScanViewModel
import com.google.mlkit.vision.barcode.BarcodeScanning
import com.google.mlkit.vision.barcode.common.Barcode as MlBarcode
import com.google.mlkit.vision.common.InputImage
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Barcode scanning with CameraX + ML Kit (on-device; needs Google Play
 * services for the bundled model delivery on some devices — see README).
 * Manual entry is always available as a fallback.
 *
 * A scanned code that matches an existing item opens it; otherwise it
 * pre-fills a new item (ISBN filled automatically for book barcodes).
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun ScanScreen(
    // False while the app lock is up over this screen: the camera
    // preview/analyser are not composed at all then, so nothing
    // is captured or looked up behind the lock screen.
    active: Boolean = true,
    viewModel: ScanViewModel,
    onBack: () -> Unit,
    onExistingItem: (Long) -> Unit,
    onNewItemWithCode: (String) -> Unit,
) {
    val context = LocalContext.current
    val busy by viewModel.busy.collectAsStateWithLifecycle()
    var hasCameraPermission by remember {
        mutableStateOf(
            ContextCompat.checkSelfPermission(context, Manifest.permission.CAMERA) ==
                PackageManager.PERMISSION_GRANTED
        )
    }
    var manualCode by rememberSaveable { mutableStateOf("") }
    var status by rememberSaveable { mutableStateOf<String?>(null) }
    var batchMode by rememberSaveable { mutableStateOf(false) }
    val batchEntries by viewModel.batch.entries.collectAsStateWithLifecycle()
    val handled = remember { AtomicBoolean(false) }
    val activeNow by rememberUpdatedState(active)

    val permissionLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.RequestPermission()
    ) { granted -> hasCameraPermission = granted }

    LaunchedEffect(active) {
        if (active && !hasCameraPermission) {
            permissionLauncher.launch(Manifest.permission.CAMERA)
        }
    }

    fun handleCode(raw: String, format: String? = null) {
        if (!activeNow) return
        val code = Barcode.normaliseForFormat(raw, format)
        if (code.isEmpty() || code.length > 100) return
        if (batchMode) {
            // Batch: accumulate and check in the background; the
            // camera stays live for the next item on the shelf.
            viewModel.lookupBatch(code, format)
            status = "Batch: ${batchEntries.size + 1} code(s) — keep scanning."
            return
        }
        if (!handled.compareAndSet(false, true)) return
        status = "Found $code — checking your library…"
        viewModel.lookup(code, format) { result ->
            // Locked while the lookup was in flight: do not
            // navigate underneath the lock screen. The code can
            // be scanned again after unlocking.
            if (!activeNow) {
                handled.set(false)
                status = null
                return@lookup
            }
            when (result) {
                is Outcome.Ok -> {
                    val existing = result.value
                    if (existing != null) {
                        onExistingItem(existing.id)
                    } else {
                        onNewItemWithCode(code)
                    }
                }
                is Outcome.Err -> {
                    // Couldn't check (offline/server): do NOT offer to add
                    // a duplicate. Allow retrying the same code.
                    handled.set(false)
                    status = "Couldn't check that code: ${result.message} " +
                        "Try again when you're back on your network."
                }
            }
        }
    }

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text("Scan barcode") },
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
            SingleChoiceSegmentedButtonRow(Modifier.fillMaxWidth()) {
                SegmentedButton(
                    selected = !batchMode,
                    onClick = { batchMode = false },
                    shape = SegmentedButtonDefaults.itemShape(0, 2),
                ) { Text("Single") }
                SegmentedButton(
                    selected = batchMode,
                    onClick = { batchMode = true },
                    shape = SegmentedButtonDefaults.itemShape(1, 2),
                ) { Text("Batch") }
            }
            Spacer(Modifier.height(Spacing.md))
            if (batchMode) {
                Text(
                    "Scan a shelf in one pass. Each code is checked " +
                        "against your library; nothing is added until " +
                        "you tap a new code.",
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Spacer(Modifier.height(Spacing.md))
            }
            if (!active) {
                Text(
                    "Camera paused while the app is locked.",
                    style = MaterialTheme.typography.bodyLarge,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Spacer(Modifier.height(Spacing.md))
            } else if (hasCameraPermission) {
                Text(
                    "Point the camera at the barcode on the back of the book, case or box.",
                    style = MaterialTheme.typography.bodyLarge,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Spacer(Modifier.height(Spacing.md))
                CameraPreview(
                    onBarcode = { code, format -> handleCode(code, format) },
                    modifier = Modifier
                        .fillMaxWidth()
                        .height(340.dp)
                        .clip(RoundedCornerShape(24.dp)),
                )
            } else {
                Text(
                    "Camera permission is off, so scanning is unavailable. " +
                        "You can type the barcode below instead, or grant permission.",
                    style = MaterialTheme.typography.bodyLarge,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Spacer(Modifier.height(Spacing.md))
                OutlinedButton(
                    onClick = { permissionLauncher.launch(Manifest.permission.CAMERA) },
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.fillMaxWidth().height(52.dp),
                ) { Text("Allow camera") }
            }

            if (status != null) {
                Spacer(Modifier.height(Spacing.md))
                Text(status!!, style = MaterialTheme.typography.bodyLarge)
            }

            if (batchMode && batchEntries.isNotEmpty()) {
                Spacer(Modifier.height(Spacing.lg))
                val found = batchEntries.count { it.existing != null }
                val newCodes = batchEntries.count {
                    it.checked && it.existing == null && it.error == null
                }
                val errors = batchEntries.count { it.error != null }
                Row(Modifier.fillMaxWidth()) {
                    Text(
                        "${batchEntries.size} scanned · $found in library · " +
                            "$newCodes new" +
                            if (errors > 0) " · $errors couldn't be checked" else "",
                        style = MaterialTheme.typography.titleMedium,
                        modifier = Modifier.weight(1f),
                    )
                    TextButton(onClick = { viewModel.batch.clear() }) {
                        Text("Clear")
                    }
                }
                batchEntries.forEach { entry ->
                    Card(
                        onClick = {
                            val existing = entry.existing
                            if (existing != null) {
                                onExistingItem(existing.id)
                            } else if (entry.checked && entry.error == null) {
                                onNewItemWithCode(entry.code)
                            }
                        },
                        shape = RoundedCornerShape(16.dp),
                        colors = CardDefaults.cardColors(
                            containerColor = MaterialTheme.colorScheme.surface
                        ),
                        modifier = Modifier.fillMaxWidth()
                            .padding(vertical = Spacing.xs),
                    ) {
                        Row(
                            Modifier.fillMaxWidth().padding(Spacing.md),
                            horizontalArrangement = Arrangement.SpaceBetween,
                        ) {
                            Column(Modifier.weight(1f)) {
                                Text(
                                    entry.existing?.title ?: entry.code,
                                    style = MaterialTheme.typography.bodyLarge,
                                )
                                Text(
                                    when {
                                        entry.error != null ->
                                            "Couldn't check: ${entry.error}"
                                        !entry.checked -> "Checking…"
                                        entry.existing != null ->
                                            "In library · ${entry.code}"
                                        else -> "New — tap to add · ${entry.code}"
                                    },
                                    style = MaterialTheme.typography.bodyMedium,
                                    color = if (entry.error != null) {
                                        MaterialTheme.colorScheme.error
                                    } else {
                                        MaterialTheme.colorScheme
                                            .onSurfaceVariant
                                    },
                                )
                            }
                            TextButton(
                                onClick = { viewModel.batch.remove(entry.code) }
                            ) { Text("Remove") }
                        }
                    }
                }
            }

            Spacer(Modifier.height(Spacing.xl))
            Text("Or type it in", style = MaterialTheme.typography.titleMedium)
            Spacer(Modifier.height(Spacing.sm))
            OutlinedTextField(
                value = manualCode,
                onValueChange = { manualCode = it },
                label = { Text("Barcode / ISBN") },
                singleLine = true,
                // Text, not Number: ISBN-10 check character can be X.
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Text),
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth(),
            )
            if (manualCode.isNotBlank() && !Barcode.isPlausible(manualCode)) {
                Spacer(Modifier.height(Spacing.sm))
                Text(
                    "That code's checksum doesn't look right — check the digits.",
                    color = MaterialTheme.colorScheme.error,
                    style = MaterialTheme.typography.bodySmall,
                )
            }
            Spacer(Modifier.height(Spacing.md))
            Button(
                onClick = { handled.set(false); handleCode(manualCode) },
                enabled = !busy && manualCode.isNotBlank(),
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth().height(56.dp),
) { Text(if (batchMode) "Add code to batch" else "Look up this code") }
        }
    }
}

@Composable
private fun CameraPreview(
    onBarcode: (String, String?) -> Unit,
    modifier: Modifier = Modifier,
) {
    val context = LocalContext.current
    val lifecycleOwner = LocalLifecycleOwner.current
    val executor = remember { Executors.newSingleThreadExecutor() }
    val scanner = remember {
        BarcodeScanning.getClient(
            com.google.mlkit.vision.barcode.BarcodeScannerOptions.Builder()
                .setBarcodeFormats(
                    MlBarcode.FORMAT_EAN_13,
                    MlBarcode.FORMAT_EAN_8,
                    MlBarcode.FORMAT_UPC_A,
                    MlBarcode.FORMAT_UPC_E,
                    MlBarcode.FORMAT_CODE_128,
                    MlBarcode.FORMAT_QR_CODE,
                )
                .build()
        )
    }

    var cameraError by remember { mutableStateOf<String?>(null) }
    val cameraProviderRef = remember {
        java.util.concurrent.atomic.AtomicReference<ProcessCameraProvider?>(null)
    }
    // In-flight guard + dispose race: ML Kit processing is async, so
    // without this every frame queues a scan, and disposing could
    // close the scanner/executor under a running analysis (or bind
    // the camera after the screen is gone).
    val gate = remember { AnalyserGate() }

    DisposableEffect(Unit) {
        onDispose {
            gate.dispose {
                cameraProviderRef.get()?.unbindAll()
                scanner.close()
                executor.shutdown()
            }
        }
    }

    if (cameraError != null) {
        Text(
            cameraError!!,
            color = MaterialTheme.colorScheme.error,
            style = MaterialTheme.typography.bodyLarge,
        )
        return
    }

    AndroidView(
        modifier = modifier,
        factory = { ctx ->
            val previewView = PreviewView(ctx).apply {
                scaleType = PreviewView.ScaleType.FILL_CENTER
            }
            val cameraProviderFuture = ProcessCameraProvider.getInstance(ctx)
            cameraProviderFuture.addListener({
                val cameraProvider = runCatching { cameraProviderFuture.get() }
                    .getOrElse {
                        cameraError = "The camera couldn't be started. " +
                            "You can type the barcode below instead."
                        return@addListener
                    }
                if (gate.isDisposed) return@addListener
                cameraProviderRef.set(cameraProvider)
                val preview = Preview.Builder().build().also {
                    it.setSurfaceProvider(previewView.surfaceProvider)
                }
                val analysis = ImageAnalysis.Builder()
                    .setBackpressureStrategy(ImageAnalysis.STRATEGY_KEEP_ONLY_LATEST)
                    .build()
                    .also { analysis ->
                        analysis.setAnalyzer(executor) { imageProxy ->
                            analyseFrame(scanner, imageProxy, gate, onBarcode)
                        }
                    }
                runCatching {
                    cameraProvider.bindToLifecycle(
                        lifecycleOwner,
                        CameraSelector.DEFAULT_BACK_CAMERA,
                        preview,
                        analysis,
                    )
                }.onFailure {
                    cameraError = "The camera couldn't be started. " +
                        "You can type the barcode below instead."
                }
            }, ContextCompat.getMainExecutor(ctx))
            previewView
        },
    )
}

/**
 * Coordinates the camera analyser with disposal. One frame in flight
 * at a time; disposal while a frame is processing defers closing the
 * scanner/executor until that frame completes, and suppresses its
 * result.
 */
private class AnalyserGate {
    private val inFlight = AtomicBoolean(false)
    @Volatile private var disposed = false
    @Volatile private var onDisposed: (() -> Unit)? = null

    val isDisposed: Boolean get() = disposed

    /** True if this frame may be analysed (none already in flight). */
    fun tryAcquire(): Boolean = !disposed && inFlight.compareAndSet(false, true)

    fun release() {
        inFlight.set(false)
        if (disposed) onDisposed?.invoke()
    }

    fun dispose(action: () -> Unit) {
        disposed = true
        onDisposed = action
        if (!inFlight.get()) action()
        // else release() runs it when the frame completes.
    }
}

// CameraX marks ImageProxy.image @ExperimentalGetImage; the opt-in is
// declared project-wide in app/lint.xml (Kotlin @OptIn alone does not
// satisfy lint for this Java marker).
@OptIn(androidx.camera.core.ExperimentalGetImage::class)
private fun analyseFrame(
    scanner: com.google.mlkit.vision.barcode.BarcodeScanner,
    imageProxy: ImageProxy,
    gate: AnalyserGate,
    onBarcode: (String, String?) -> Unit,
) {
    if (!gate.tryAcquire()) {
        imageProxy.close()
        return
    }
    val mediaImage = imageProxy.image
    if (mediaImage == null) {
        imageProxy.close()
        gate.release()
        return
    }
    val image = InputImage.fromMediaImage(mediaImage, imageProxy.imageInfo.rotationDegrees)
    runCatching { scanner.process(image) }
        .onFailure {
            imageProxy.close()
            gate.release()
        }
        .onSuccess { task ->
            task.addOnSuccessListener { barcodes ->
                if (!gate.isDisposed) {
                    barcodes.firstOrNull { it.rawValue != null }?.let { barcode ->
                        onBarcode(
                            barcode.rawValue!!,
                            formatName(barcode.format),
                        )
                    }
                }
            }.addOnCompleteListener {
                imageProxy.close()
                gate.release()
            }
        }
}

/** ML Kit format constant -> the name Barcode.normaliseForFormat takes. */
private fun formatName(format: Int): String? = when (format) {
    MlBarcode.FORMAT_EAN_13 -> "EAN_13"
    MlBarcode.FORMAT_EAN_8 -> "EAN_8"
    MlBarcode.FORMAT_UPC_A -> "UPC_A"
    MlBarcode.FORMAT_UPC_E -> "UPC_E"
    MlBarcode.FORMAT_CODE_128 -> "CODE_128"
    MlBarcode.FORMAT_QR_CODE -> "QR_CODE"
    else -> null
}

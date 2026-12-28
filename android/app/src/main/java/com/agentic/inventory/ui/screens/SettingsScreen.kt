package com.agentic.inventory.ui.screens

import com.agentic.inventory.ui.icons.AppIcons

import android.content.Intent
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.LocationOn
import androidx.compose.material3.Button
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.IconButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Switch
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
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
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.input.VisualTransformation
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.ui.unit.dp
import androidx.core.content.FileProvider
import com.agentic.inventory.ui.components.SectionTitle
import com.agentic.inventory.ui.theme.Spacing
import com.agentic.inventory.data.api.normaliseBaseUrl
import com.agentic.inventory.viewmodels.SettingsViewModel
import java.io.File

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun SettingsScreen(
    viewModel: SettingsViewModel,
    onManageCategories: () -> Unit,
    onManageLocations: () -> Unit,
) {
    val settings by viewModel.settings.collectAsStateWithLifecycle()
    val message by viewModel.message.collectAsStateWithLifecycle()
    val busy by viewModel.busy.collectAsStateWithLifecycle()
    val context = LocalContext.current
    androidx.compose.runtime.LaunchedEffect(Unit) { viewModel.clearMessage() }

    var url by rememberSaveable(settings.baseUrl) { mutableStateOf(settings.baseUrl) }
    // Not rememberSaveable: saved instance state hits disk, and the
    // plaintext token must not. (URL is not secret and stays saveable.)
    var token by remember(settings.token) { mutableStateOf(settings.token) }
    var tokenVisible by remember { mutableStateOf(false) }
    val urlValid = url.isBlank() || normaliseBaseUrl(url) != null

    fun shareExport(file: File) {
        val uri = FileProvider.getUriForFile(
            context,
            context.packageName + ".fileprovider",
            file,
        )
        val intent = Intent(Intent.ACTION_SEND).apply {
            type = if (file.extension == "csv") "text/csv" else "application/json"
            putExtra(Intent.EXTRA_STREAM, uri)
            clipData = android.content.ClipData.newUri(
                context.contentResolver, "inventory export", uri,
            )
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        }
        context.startActivity(Intent.createChooser(intent, "Share inventory export"))
    }

    Scaffold(
        topBar = { TopAppBar(title = { Text("Settings") }) },
    ) { padding ->
        Column(
            Modifier
                .fillMaxSize()
                .padding(padding)
                .verticalScroll(rememberScrollState())
                .padding(horizontal = Spacing.lg)
        ) {
            SectionTitle("Server")
            OutlinedTextField(
                value = url,
                onValueChange = { url = it },
                label = { Text("Server IP address") },
                placeholder = { Text("192.168.1.10") },
                singleLine = true,
                isError = !urlValid,
                supportingText = if (!urlValid) {
                    { Text("Enter an IP like 192.168.1.10 (port 8471 assumed), or a full address") }
                } else {
                    null
                },
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri),
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth(),
            )
            Spacer(Modifier.height(Spacing.md))
            OutlinedTextField(
                value = token,
                onValueChange = { token = it },
                label = { Text("Access token") },
                singleLine = true,
                visualTransformation = if (tokenVisible) {
                    VisualTransformation.None
                } else {
                    PasswordVisualTransformation()
                },
                trailingIcon = {
                    IconButton(onClick = { tokenVisible = !tokenVisible }) {
                        Icon(
                            if (tokenVisible) {
                                AppIcons.VisibilityOff
                            } else {
                                AppIcons.Visibility
                            },
                            contentDescription = if (tokenVisible) {
                                "Hide token"
                            } else {
                                "Show token"
                            },
                        )
                    }
                },
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Password),
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth(),
            )
            Spacer(Modifier.height(Spacing.md))
            Row(Modifier.fillMaxWidth()) {
                OutlinedButton(
                    onClick = { viewModel.test(url, token) },
                    enabled = !busy && url.isNotBlank() && urlValid && token.isNotBlank(),
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.weight(1f).height(52.dp),
                ) { Text("Test") }
                Spacer(Modifier.size(Spacing.md))
                Button(
                    onClick = { viewModel.saveAndSync(url, token) },
                    enabled = !busy && url.isNotBlank() && urlValid && token.isNotBlank(),
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.weight(1f).height(52.dp),
                ) { Text("Save & sync") }
            }
            if (message != null) {
                Spacer(Modifier.height(Spacing.md))
                Text(message!!, style = MaterialTheme.typography.bodyLarge)
            }

            SectionTitle("Appearance")
            ThemeOption("Dark (default)", settings.darkTheme == true) {
                viewModel.setDarkTheme(true)
            }
            ThemeOption("Light (warm cream)", settings.darkTheme == false) {
                viewModel.setDarkTheme(false)
            }
            ThemeOption("Follow system", settings.darkTheme == null) {
                viewModel.setDarkTheme(null)
            }

            SectionTitle("Barcode lookup")
            Row(
                Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Column(Modifier.weight(1f)) {
                    Text(
                        "Look up book details by ISBN",
                        style = MaterialTheme.typography.bodyLarge,
                    )
                    Text(
                        "Off by default. When on, scanning a book sends its " +
                            "ISBN (only the ISBN) to Open Library, or Google " +
                            "Books if Open Library has no match, to suggest " +
                            "title/author/cover. Nothing else is sent.",
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                Switch(
                    checked = settings.isbnLookupEnabled,
                    onCheckedChange = { viewModel.setIsbnLookupEnabled(it) },
                )
            }

            SectionTitle("Organise")
            OutlinedButton(
                onClick = onManageCategories,
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth().height(56.dp),
            ) {
                Icon(AppIcons.Category, contentDescription = null)
                Spacer(Modifier.size(Spacing.sm))
                Text("Categories")
            }
            Spacer(Modifier.height(Spacing.md))
            OutlinedButton(
                onClick = onManageLocations,
                shape = RoundedCornerShape(16.dp),
                modifier = Modifier.fillMaxWidth().height(56.dp),
            ) {
                Icon(Icons.Filled.LocationOn, contentDescription = null)
                Spacer(Modifier.size(Spacing.sm))
                Text("Locations")
            }

            SectionTitle("Export")
            Text(
                "Download the whole inventory from the server and share or save it.",
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Spacer(Modifier.height(Spacing.md))
            Row(Modifier.fillMaxWidth()) {
                OutlinedButton(
                    onClick = { viewModel.export("json") { shareExport(it) } },
                    enabled = !busy,
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.weight(1f).height(52.dp),
                ) {
                    Icon(AppIcons.Download, contentDescription = null)
                    Spacer(Modifier.size(Spacing.sm))
                    Text("JSON")
                }
                Spacer(Modifier.size(Spacing.md))
                OutlinedButton(
                    onClick = { viewModel.export("csv") { shareExport(it) } },
                    enabled = !busy,
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.weight(1f).height(52.dp),
                ) {
                    Icon(AppIcons.Download, contentDescription = null)
                    Spacer(Modifier.size(Spacing.sm))
                    Text("CSV")
                }
            }
            Spacer(Modifier.height(Spacing.xxl))
        }
    }
}

@Composable
private fun ThemeOption(label: String, selected: Boolean, onClick: () -> Unit) {
    Row(
        Modifier
            .fillMaxWidth()
            .selectable(selected = selected, role = Role.RadioButton, onClick = onClick)
            .padding(vertical = Spacing.sm),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        RadioButton(selected = selected, onClick = onClick)
        Text(
            label,
            style = MaterialTheme.typography.bodyLarge,
            modifier = Modifier.padding(start = Spacing.sm),
        )
    }
}

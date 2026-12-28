package com.agentic.inventory.ui.screens

import com.agentic.inventory.ui.icons.AppIcons

import androidx.compose.foundation.layout.Column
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
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp
import com.agentic.inventory.ui.theme.Spacing
import com.agentic.inventory.data.api.EXAMPLE_SERVER_ADDRESS
import com.agentic.inventory.data.api.EXAMPLE_SERVER_IP
import com.agentic.inventory.data.api.normaliseBaseUrl
import com.agentic.inventory.ui.components.ServerDiscoverySection
import com.agentic.inventory.viewmodels.SettingsViewModel

/**
 * First-run pairing: server address + Bearer token, with a live test
 * connection (health + an authenticated call) before saving.
 */
@Composable
fun SetupScreen(
    viewModel: SettingsViewModel,
    initialUrl: String,
    initialToken: String,
    onDone: () -> Unit,
) {
    var url by rememberSaveable(initialUrl) { mutableStateOf(initialUrl) }
    // The token is deliberately NOT rememberSaveable: saved instance
    // state is written to disk by the system, and a plaintext token
    // must not land there. Rotation loses a typed-but-unsaved token;
    // that is the right trade.
    var token by remember(initialToken) { mutableStateOf(initialToken) }
    val message by viewModel.message.collectAsStateWithLifecycle()
    val busy by viewModel.busy.collectAsStateWithLifecycle()
    val urlValid = url.isBlank() || normaliseBaseUrl(url) != null

    Column(
        Modifier
            .fillMaxSize()
            .verticalScroll(rememberScrollState())
            .padding(Spacing.xl)
    ) {
        Spacer(Modifier.height(Spacing.xxl))
        Icon(
            AppIcons.MenuBook,
            contentDescription = null,
            tint = MaterialTheme.colorScheme.primary,
            modifier = Modifier.size(56.dp),
        )
        Spacer(Modifier.height(Spacing.lg))
        Text("Your library, on your server", style = MaterialTheme.typography.headlineMedium)
        Spacer(Modifier.height(Spacing.md))
        Text(
            "Agentic Inventory keeps your books, DVDs and games on a server you own. " +
                "Point the app at it — for example $EXAMPLE_SERVER_ADDRESS on your home " +
                "network — and paste the access token from the server.",
            style = MaterialTheme.typography.bodyLarge,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        if (initialUrl.isNotBlank() && initialToken.isBlank()) {
            Spacer(Modifier.height(Spacing.md))
            Text(
                "Your saved token could not be decrypted on this device " +
                    "(its encryption key is gone), so it was cleared. " +
                    "Paste the token again to re-pair.",
                style = MaterialTheme.typography.bodyLarge,
                color = MaterialTheme.colorScheme.error,
            )
        }
        Spacer(Modifier.height(Spacing.xl))

        OutlinedTextField(
            value = url,
            onValueChange = { url = it },
            label = { Text("Server IP address") },
            placeholder = { Text(EXAMPLE_SERVER_IP) },
            singleLine = true,
            isError = !urlValid,
            supportingText = if (!urlValid) {
                { Text("Enter an IP like $EXAMPLE_SERVER_IP (port 8471 assumed), or a full address") }
            } else {
                null
            },
            keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri),
            shape = RoundedCornerShape(16.dp),
            modifier = Modifier.fillMaxWidth(),
        )
        Spacer(Modifier.height(Spacing.lg))
        // Local-network discovery: tapping a found server fills the
        // address field above. Manual entry always works.
        ServerDiscoverySection(onSelect = { url = it })
        Spacer(Modifier.height(Spacing.lg))
        OutlinedTextField(
            value = token,
            onValueChange = { token = it },
            label = { Text("Access token") },
            singleLine = true,
            visualTransformation = PasswordVisualTransformation(),
            keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Password),
            shape = RoundedCornerShape(16.dp),
            modifier = Modifier.fillMaxWidth(),
        )
        Spacer(Modifier.height(Spacing.md))
        Text(
            "Plain http:// is fine on your home network. If the server is reachable " +
                "from the internet, use https:// so the token stays private.",
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )

        message?.let { text ->
            Spacer(Modifier.height(Spacing.lg))
            Text(text, style = MaterialTheme.typography.bodyLarge)
        }

        Spacer(Modifier.height(Spacing.xl))
        OutlinedButton(
            onClick = { viewModel.test(url, token) },
            enabled = !busy && url.isNotBlank() && urlValid && token.isNotBlank(),
            shape = RoundedCornerShape(16.dp),
            modifier = Modifier
                .fillMaxWidth()
                .height(56.dp),
        ) { Text("Test connection") }
        Spacer(Modifier.height(Spacing.md))
        Button(
            onClick = { viewModel.saveAndSync(url, token) { synced -> if (synced) onDone() } },
            enabled = !busy && url.isNotBlank() && urlValid && token.isNotBlank(),
            shape = RoundedCornerShape(16.dp),
            modifier = Modifier
                .fillMaxWidth()
                .height(56.dp),
        ) {
            if (busy) {
                CircularProgressIndicator(
                    modifier = Modifier.size(22.dp),
                    color = MaterialTheme.colorScheme.onPrimary,
                )
                Spacer(Modifier.size(Spacing.md))
            }
            Text("Save and open my library")
        }
    }
}

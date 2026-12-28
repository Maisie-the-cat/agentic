// SPDX-License-Identifier: GPL-3.0-only
package com.agentic.inventory.security

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Lock
import androidx.compose.material3.Button
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import com.agentic.inventory.ui.theme.Spacing

/**
 * Opaque full-screen lock over the inventory while app lock is
 * engaged (the gate blocks touches, focus and screen-reader access
 * to what is underneath, and flags the window secure). Keeping the
 * inventory composed underneath means navigation and half-typed
 * edits survive a timeout lock.
 *
 * When authentication cannot work on this device right now
 * ([availability] is not AVAILABLE, or the prompt could not be
 * shown), this explains why and offers Continue: the user is never
 * locked out of their own inventory by a missing enrolment.
 */
@Composable
fun AppLockScreen(
    availability: AppLockAvailability,
    promptFailedToShow: Boolean,
    error: String?,
    onUnlockClick: () -> Unit,
    onContinueClick: () -> Unit,
) {
    val canAuthenticate =
        availability == AppLockAvailability.AVAILABLE && !promptFailedToShow
    Column(
        Modifier
            .fillMaxSize()
            // Opaque: nothing of the inventory shows through.
            .background(MaterialTheme.colorScheme.background)
            .padding(horizontal = Spacing.xl),
        verticalArrangement = Arrangement.Center,
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        Icon(
            Icons.Filled.Lock,
            contentDescription = null,
            modifier = Modifier.size(56.dp),
            tint = MaterialTheme.colorScheme.primary,
        )
        Spacer(Modifier.height(Spacing.lg))
        Text(
            "Agentic Inventory is locked",
            style = MaterialTheme.typography.headlineSmall,
            textAlign = TextAlign.Center,
        )
        Spacer(Modifier.height(Spacing.md))
        Text(
            when {
                promptFailedToShow ->
                    "The unlock prompt couldn't be shown on this " +
                        "device, so app lock can't check it's you " +
                        "right now. You can continue into the app; " +
                        "consider turning app lock off in Settings " +
                        "until this device can show the prompt."
                canAuthenticate -> availability.explanation()
                else ->
                    availability.explanation() +
                        " App lock can't check it's you right now, " +
                        "so you can continue into the app. Set up a " +
                        "screen lock or biometric, or turn app lock " +
                        "off in Settings."
            },
            style = MaterialTheme.typography.bodyLarge,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            textAlign = TextAlign.Center,
        )
        if (error != null && canAuthenticate) {
            Spacer(Modifier.height(Spacing.md))
            Text(
                error,
                style = MaterialTheme.typography.bodyLarge,
                color = MaterialTheme.colorScheme.error,
                textAlign = TextAlign.Center,
            )
        }
        Spacer(Modifier.height(Spacing.xl))
        Button(
            onClick = if (canAuthenticate) onUnlockClick else onContinueClick,
            shape = RoundedCornerShape(16.dp),
            modifier = Modifier.fillMaxWidth().height(56.dp),
        ) {
            Text(if (canAuthenticate) "Unlock" else "Continue")
        }
    }
}

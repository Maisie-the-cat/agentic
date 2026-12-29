// SPDX-License-Identifier: GPL-3.0-only
package com.agentic.inventory.ui.screens

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.filled.Delete
import androidx.compose.material.icons.filled.Refresh
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontFamily
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.agentic.inventory.crash.CrashReportDto
import com.agentic.inventory.crash.CrashReportHttpException
import com.agentic.inventory.crash.CrashReportSummaryDto
import com.agentic.inventory.crash.CrashReporter
import com.agentic.inventory.crash.QueuedCrashReport
import com.agentic.inventory.data.api.toUserMessage
import com.agentic.inventory.data.repository.SettingsRepository
import com.agentic.inventory.ui.components.MetaRow
import com.agentic.inventory.ui.components.SectionTitle
import com.agentic.inventory.ui.theme.Spacing
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

/**
 * Dedicated crash-reports section: the opt-in toggle, reports
 * queued on this phone, and reports stored on the user's server
 * (list / view / delete). Self-contained — the parent only needs
 * a navigation destination that passes [settingsRepository],
 * [crashReporter] and [onBack]; a Settings row can simply navigate
 * here rather than duplicating the toggle.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun ReportsScreen(
    settingsRepository: SettingsRepository,
    crashReporter: CrashReporter,
    onBack: () -> Unit,
) {
    val enabled by settingsRepository.crashReportingEnabled
        .collectAsStateWithLifecycle(initialValue = null)
    val scope = rememberCoroutineScope()

    var pending by remember { mutableStateOf<List<QueuedCrashReport>>(emptyList()) }
    var serverReports by remember {
        mutableStateOf<List<CrashReportSummaryDto>>(emptyList())
    }
    var serverTotal by remember { mutableStateOf(0L) }
    var selected by remember { mutableStateOf<CrashReportDto?>(null) }
    var loading by remember { mutableStateOf(true) }
    var busy by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf<String?>(null) }
    var message by remember { mutableStateOf<String?>(null) }
    var pendingDeleteId by remember { mutableStateOf<Long?>(null) }

    suspend fun refresh() {
        pending = crashReporter.pending()
        try {
            val list = crashReporter.client.list(limit = 100)
            serverReports = list.crashReports
            serverTotal = list.total
            error = null
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            error = reportsErrorMessage(e)
        }
        loading = false
    }

    LaunchedEffect(Unit) { refresh() }

    fun runAction(action: suspend () -> String?) {
        if (busy) return
        busy = true
        message = null
        scope.launch {
            try {
                message = action()
                refresh()
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = reportsErrorMessage(e)
            } finally {
                busy = false
            }
        }
    }

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text("Crash reports") },
                navigationIcon = {
                    IconButton(onClick = onBack) {
                        Icon(
                            Icons.AutoMirrored.Filled.ArrowBack,
                            contentDescription = "Back",
                        )
                    }
                },
                actions = {
                    IconButton(
                        onClick = { runAction { null } },
                        enabled = !busy,
                    ) {
                        Icon(
                            Icons.Filled.Refresh,
                            contentDescription = "Refresh crash reports",
                        )
                    }
                },
            )
        },
    ) { padding ->
        // LazyColumn: up to 100 server report cards must not all
        // compose at once in a scrolling Column.
        LazyColumn(
            Modifier
                .fillMaxSize()
                .padding(padding)
                .padding(horizontal = Spacing.lg)
        ) {
          item {
            SectionTitle("Send crash reports to your server")
            Row(
                Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    when (enabled) {
                        null -> "Loading…"
                        true -> "On — queued reports upload to your server"
                        false -> "Off — nothing is uploaded"
                    },
                    style = MaterialTheme.typography.bodyLarge,
                    modifier = Modifier.weight(1f),
                )
                Switch(
                    checked = enabled == true,
                    enabled = enabled != null && !busy,
                    onCheckedChange = { turnOn ->
                        runAction {
                            if (turnOn) {
                                settingsRepository
                                    .saveCrashReportingEnabled(true)
                                val result = crashReporter
                                    .uploadQueued {
                                        settingsRepository
                                            .crashReportingEnabledNow()
                                    }
                                result.error ?: if (result.uploaded > 0) {
                                    "Uploaded ${result.uploaded} queued " +
                                        "report(s) to your server."
                                } else {
                                    "Crash reporting is on. Future " +
                                        "crashes will upload on the " +
                                        "next launch."
                                }
                            } else {
                                settingsRepository
                                    .saveCrashReportingEnabled(false)
                                val cleared = crashReporter.clearQueued()
                                if (cleared > 0) {
                                    "Crash reporting is off and " +
                                        "$cleared queued report(s) on " +
                                        "this phone were deleted."
                                } else {
                                    "Crash reporting is off."
                                }
                            }
                        }
                    },
                )
            }
            Spacer(Modifier.height(Spacing.sm))
            Text(
                "Off by default. When on, crash reports queued on " +
                    "this phone are sent only to your own agentic " +
                    "server, on the next launch or when you tap " +
                    "Upload now — never anywhere else. A report " +
                    "contains the stack trace, app and Android " +
                    "version, device model and crash time. Tokens, " +
                    "passwords, credentialed URLs, home paths and " +
                    "email addresses are scrubbed before queueing " +
                    "and again on the server, though no scrubber " +
                    "can catch every shape personal data might " +
                    "take in an error message.",
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Spacer(Modifier.height(Spacing.sm))
            Text(
                "Crashes are queued on this phone even while " +
                    "reporting is off, so you can decide afterwards " +
                    "whether to send one. Queued reports are never " +
                    "uploaded unless you turn this on, expire after " +
                    "${CrashReporter.QUEUE_MAX_AGE_DAYS} days, and " +
                    "can be deleted below without enabling upload. " +
                    "Turning reporting off deletes the queue. " +
                    "Reports already on the server stay there until " +
                    "you delete them; the server also prunes them " +
                    "after 90 days and keeps at most the newest 500.",
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )

            if (message != null) {
                Spacer(Modifier.height(Spacing.md))
                Text(message!!, style = MaterialTheme.typography.bodyLarge)
            }
            if (error != null) {
                Spacer(Modifier.height(Spacing.md))
                Text(
                    error!!,
                    color = MaterialTheme.colorScheme.error,
                    style = MaterialTheme.typography.bodyLarge,
                )
            }
            if (loading) {
                Spacer(Modifier.height(Spacing.lg))
                CircularProgressIndicator()
            }

            SectionTitle("Queued on this phone (${pending.size})")
            if (pending.isEmpty()) {
                Text(
                    "No queued crash reports. Nothing is waiting " +
                        "to be sent.",
                    style = MaterialTheme.typography.bodyLarge,
                )
            } else {
                Text(
                    "These have not been sent anywhere.",
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Spacer(Modifier.height(Spacing.sm))
            }
          }
          items(pending, key = { it.file.name }) { queued ->
                    Card(Modifier.fillMaxWidth()) {
                        Column(Modifier.padding(Spacing.md)) {
                            MetaRow("Crashed", queued.report.occurredAt)
                            MetaRow(
                                "Exception",
                                queued.report.exceptionType
                                    .ifBlank { "unknown" },
                            )
                            MetaRow("App", queued.report.appVersion)
                        }
                    }
                    Spacer(Modifier.height(Spacing.sm))
          }
          item {
            if (pending.isNotEmpty()) {
                Row {
                    if (enabled == true) {
                        Button(
                            onClick = {
                                runAction {
                                    val result = crashReporter
                                        .uploadQueued {
                                            settingsRepository
                                                .crashReportingEnabledNow()
                                        }
                                    result.error
                                        ?: "Uploaded ${result.uploaded} " +
                                        "report(s); ${result.remaining} " +
                                        "still queued."
                                }
                            },
                            enabled = !busy,
                        ) { Text("Upload now") }
                        Spacer(Modifier.padding(horizontal = Spacing.sm))
                    }
                    OutlinedButton(
                        onClick = {
                            runAction {
                                val cleared = crashReporter.clearQueued()
                                "Deleted $cleared queued report(s) " +
                                    "from this phone."
                            }
                        },
                        enabled = !busy,
                    ) { Text("Delete queued") }
                }
            }

            SectionTitle("On your server ($serverTotal)")
            if (serverReports.isEmpty()) {
                Text(
                    if (error != null) {
                        "Couldn't load reports from the server."
                    } else {
                        "No crash reports stored on the server."
                    },
                    style = MaterialTheme.typography.bodyLarge,
                )
            } else {
                if (serverTotal > serverReports.size) {
                    Text(
                        "Showing the newest ${serverReports.size} " +
                            "of $serverTotal.",
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    Spacer(Modifier.height(Spacing.sm))
                }
            }
          }
          items(serverReports, key = { it.id }) { report ->
                    Card(Modifier.fillMaxWidth()) {
                        Column(Modifier.padding(Spacing.md)) {
                            MetaRow("Crashed", report.occurredAt)
                            MetaRow(
                                "Exception",
                                report.exceptionType.ifBlank { "unknown" },
                            )
                            MetaRow("App", report.appVersion)
                            MetaRow("Android", report.androidVersion)
                            MetaRow("Device", report.deviceModel)
                            Row {
                                TextButton(
                                    onClick = {
                                        runAction {
                                            selected = crashReporter.client
                                                .get(report.id)
                                            null
                                        }
                                    },
                                    enabled = !busy,
                                ) { Text("View") }
                                TextButton(
                                    onClick = { pendingDeleteId = report.id },
                                    enabled = !busy,
                                ) {
                                    Icon(
                                        Icons.Filled.Delete,
                                        contentDescription = null,
                                    )
                                    Text(" Delete")
                                }
                            }
                        }
                    }
                    Spacer(Modifier.height(Spacing.sm))
          }
          item {
            selected?.let { report ->
                SectionTitle("Report #${report.id}")
                MetaRow("Crashed", report.occurredAt)
                MetaRow("Received", report.createdAt)
                MetaRow("Exception", report.exceptionType)
                Spacer(Modifier.height(Spacing.sm))
                Card(Modifier.fillMaxWidth()) {
                    SelectionContainer {
                        Text(
                            report.stackTrace,
                            style = MaterialTheme.typography.bodySmall,
                            fontFamily = FontFamily.Monospace,
                            modifier = Modifier.padding(Spacing.md),
                        )
                    }
                }
                Spacer(Modifier.height(Spacing.sm))
                OutlinedButton(onClick = { selected = null }) {
                    Text("Close report")
                }
            }

            Spacer(Modifier.height(Spacing.xxl))
          }
        }
    }

    pendingDeleteId?.let { id ->
        AlertDialog(
            onDismissRequest = { pendingDeleteId = null },
            title = { Text("Delete crash report?") },
            text = {
                Text(
                    "Report #$id will be permanently deleted " +
                        "from your server."
                )
            },
            confirmButton = {
                TextButton(
                    onClick = {
                        pendingDeleteId = null
                        if (selected?.id == id) selected = null
                        runAction {
                            crashReporter.client.delete(id)
                            "Deleted report #$id from the server."
                        }
                    },
                ) { Text("Delete") }
            },
            dismissButton = {
                TextButton(onClick = { pendingDeleteId = null }) {
                    Text("Cancel")
                }
            },
        )
    }
}

private fun reportsErrorMessage(e: Exception): String =
    when (e) {
        is CrashReportHttpException -> when (e.code) {
            401, 403 ->
                "The server rejected the token (HTTP ${e.code}). " +
                    "Check it in Settings."
            404 ->
                "This server does not support crash reports yet " +
                    "(HTTP 404). Update the server."
            else -> e.message ?: "Server error (HTTP ${e.code})."
        }
        else -> e.toUserMessage()
    }

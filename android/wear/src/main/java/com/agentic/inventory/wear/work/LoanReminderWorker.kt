package com.agentic.inventory.wear.work

import android.Manifest
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import androidx.work.BackoffPolicy
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.NetworkType
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import com.agentic.inventory.wear.MainActivity
import com.agentic.inventory.wear.data.SnapshotStore
import com.agentic.inventory.wear.data.WearApi
import com.agentic.inventory.wear.data.WearApiException
import com.agentic.inventory.wear.isRetryableWearError
import com.agentic.inventory.wear.data.WearSettingsStore
import com.agentic.inventory.wear.dueLabel
import com.agentic.inventory.wear.glance.requestGlanceUpdate
import com.agentic.inventory.wear.loansDueSoon
import com.agentic.inventory.wear.reminderSignature
import com.agentic.inventory.wear.snapshotFrom
import java.time.LocalDate
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import java.util.concurrent.TimeUnit

/**
 * Periodic (12-hourly, network-required) loan check: refreshes the
 * glance snapshot/tile/complication and, if anything is overdue or
 * due within 3 days, posts one summary notification — at most once
 * per day per reminder set (signature in SnapshotStore), so the
 * watch does not nag on every run. A transient failure (network,
 * 429, 5xx) retries with WorkManager backoff; a permanent one
 * (auth rejected, redirect, not found, malformed response) does
 * not — it would fail identically until the user changes
 * something, and the periodic schedule re-checks anyway. An
 * unconfigured watch is a quiet success.
 */
class LoanReminderWorker(
    context: Context,
    params: WorkerParameters,
) : CoroutineWorker(context, params) {

    override suspend fun doWork(): Result {
        val settings = WearSettingsStore(applicationContext).current()
        if (!settings.isConfigured) {
            // Settings may have been emptied without a save/clear
            // (corruption, Keystore key loss): ask the tile/
            // complication to re-render identity-gated (set-up)
            // instead of keeping the previous server's rendering
            // until the hourly refresh.
            requestGlanceUpdate(applicationContext)
            return Result.success()
        }

        val api = WearApi(settings.baseUrl, settings.token)
        val today = LocalDate.now()
        return try {
            // In parallel: sequential fetches let one slow endpoint
            // starve the other inside WorkManager's run window.
            val (stats, loans) = coroutineScope {
                val s = async { api.stats() }
                val l = async { api.activeLoans() }
                s.await() to l.await()
            }
            // Settings may have changed mid-fetch: never write one
            // server's numbers under another's identity, and never
            // notify from the old server's loans.
            val current = WearSettingsStore(applicationContext).current()
            if (current.identityHash() != settings.identityHash()) {
                requestGlanceUpdate(applicationContext)
                return Result.success()
            }
            SnapshotStore.save(
                applicationContext,
                snapshotFrom(stats, loans, today, System.currentTimeMillis()),
                settings.identityHash(),
            )
            requestGlanceUpdate(applicationContext)

            val dueSoon = loansDueSoon(loans, today)
            if (dueSoon.isNotEmpty()) {
                val signature = reminderSignature(dueSoon, today)
                // Claim atomically before posting: two overlapping
                // runs (periodic + retry) must not both notify.
                if (SnapshotStore.claimReminderSignature(
                        applicationContext, signature,
                        settings.identityHash(),
                    )
                ) {
                    val posted = notifyDueSoon(
                        dueSoon.size,
                        dueSoon.first().let {
                            val label = dueLabel(it, today)
                            if (label.isBlank()) it.itemTitle
                            else "${it.itemTitle} — $label"
                        },
                    )
                    if (!posted) {
                        // Permission denied etc.: release so a later
                        // run (after permission is granted) can post.
                        SnapshotStore.releaseReminderSignature(
                            applicationContext, signature,
                        )
                    }
                }
            }
            Result.success()
        } catch (e: Exception) {
            if (e is kotlinx.coroutines.CancellationException) throw e
            val apiError = e as? WearApiException
            if (apiError != null && runAttemptCount < MAX_RETRIES &&
                isRetryableWearError(
                    apiError.httpCode, apiError.isNetworkFailure,
                )
            ) {
                // Server unreachable (watch off-LAN etc.) or
                // transient server error: retry with backoff.
                Result.retry()
            } else {
                // Permanent: bad token, redirect, 404, malformed
                // response. Retrying cannot help; the next
                // periodic run (or a settings change) re-checks.
                Result.success()
            }
        }
    }

    /** True if the notification was actually posted. */
    private fun notifyDueSoon(count: Int, firstLine: String): Boolean {
        val context = applicationContext
        if (Build.VERSION.SDK_INT >= 33 &&
            ContextCompat.checkSelfPermission(
                context, Manifest.permission.POST_NOTIFICATIONS,
            ) != PackageManager.PERMISSION_GRANTED
        ) {
            return false
        }
        val manager = context.getSystemService(NotificationManager::class.java)
        manager?.createNotificationChannel(
            NotificationChannel(
                CHANNEL_ID,
                "Loan due reminders",
                NotificationManager.IMPORTANCE_DEFAULT,
            ).apply {
                description = "Loans overdue or due within 3 days"
            }
        )
        val tapIntent = PendingIntent.getActivity(
            context,
            0,
            Intent(context, MainActivity::class.java).apply {
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or
                    Intent.FLAG_ACTIVITY_CLEAR_TOP
            },
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        val title = if (count == 1) {
            "1 loan due soon"
        } else {
            "$count loans due soon"
        }
        val notification = NotificationCompat.Builder(context, CHANNEL_ID)
            .setSmallIcon(android.R.drawable.ic_dialog_info)
            .setContentTitle(title)
            .setContentText(firstLine)
            .setStyle(NotificationCompat.BigTextStyle().bigText(firstLine))
            .setContentIntent(tapIntent)
            .setAutoCancel(true)
            .build()
        return runCatching {
            NotificationManagerCompat.from(context)
                .notify(NOTIFICATION_ID, notification)
            true
        }.getOrDefault(false)
    }

    companion object {
        private const val CHANNEL_ID = "loan_reminders"
        private const val NOTIFICATION_ID = 1001
        private const val UNIQUE_NAME = "agentic_loan_reminders"
        /** Bounded retries; the 12-hourly schedule re-checks anyway. */
        private const val MAX_RETRIES = 5

        /** Idempotent: safe to call on every app start / settings save. */
        fun schedule(context: Context) {
            val request = PeriodicWorkRequestBuilder<LoanReminderWorker>(
                12, TimeUnit.HOURS,
            )
                .setConstraints(
                    Constraints.Builder()
                        .setRequiredNetworkType(NetworkType.CONNECTED)
                        .build()
                )
                .setBackoffCriteria(
                    BackoffPolicy.EXPONENTIAL, 30, TimeUnit.MINUTES,
                )
                .build()
            WorkManager.getInstance(context.applicationContext)
                .enqueueUniquePeriodicWork(
                    UNIQUE_NAME,
                    // KEEP, not UPDATE: schedule() runs on every app
                    // start/settings save, and UPDATE resets the
                    // 12-hour period each time — a watch opened more
                    // often than that would never run the worker
                    // (reminder starvation).
                    ExistingPeriodicWorkPolicy.KEEP,
                    request,
                )
        }
    }
}

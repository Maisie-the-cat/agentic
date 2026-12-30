// SPDX-License-Identifier: GPL-3.0-only
package com.agentic.inventory.reminders

import android.Manifest
import android.app.AlarmManager
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import com.agentic.inventory.InventoryApplication
import com.agentic.inventory.MainActivity
import com.agentic.inventory.R
import com.agentic.inventory.data.dto.LoanDto
import com.agentic.inventory.util.LoanDue
import com.agentic.inventory.util.reminderPlan
import java.time.ZonedDateTime
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch

/**
 * Opt-in loan due-date reminders.
 *
 * Scheduling uses inexact [AlarmManager.setWindow] alarms (no exact-
 * alarm permission, no WorkManager dependency): one alarm per loan
 * at 09:00 local on the day it enters the due-soon window, and
 * again on the due date if still out (see reminderPlan, which also
 * plans a one-off catch-up for a slot already passed instead of
 * dropping it). Notifications need POST_NOTIFICATIONS on Android
 * 13+; without it reminders simply do not post (the Loans screen
 * still shows due state in-app).
 *
 * Completeness rules, because alarms are easy to lose track of:
 * - The set of scheduled loan ids, the server identity they belong
 *   to, and which catch-ups already posted are persisted. Every
 *   [schedule] cancels alarms for loans no longer in the list
 *   (returned/deleted elsewhere), not just the ones it is handed.
 * - Alarms carry the server identity; the receiver refuses to post
 *   for a different server than the one now configured, and
 *   refuses when reminders have been turned off since scheduling
 *   (disabling also cancels everything persisted, via [cancelAll]).
 * - [LoanReminderBootReceiver] reschedules after reboot, app
 *   update and timezone change, when alarms are lost or their
 *   09:00-local meaning shifts.
 * - Scheduling is refreshed from the cache on app start and
 *   whenever the library changes ([scheduleFromCache]), not only
 *   when the Loans screen happens to be opened — lending from the
 *   item screen schedules a reminder too.
 * - The receiver re-checks the cache before posting, so a loan
 *   returned since scheduling does not notify; a cache that cannot
 *   answer (scope mismatch) is not read as "returned".
 */
object LoanReminders {
    private const val CHANNEL_ID = "loan_reminders"
    private const val PREFS = "loan_reminders_state"
    private const val KEY_SCHEDULED_IDS = "scheduled_ids"
    private const val KEY_IDENTITY = "identity"
    private const val KEY_NOTIFIED = "notified"
    private const val KEY_PLANNED = "planned_fire_at"
    private const val EXTRA_LOAN_ID = "loan_id"
    private const val EXTRA_ITEM_ID = "item_id"
    private const val EXTRA_TITLE = "title"
    private const val EXTRA_BORROWER = "borrower"
    private const val EXTRA_DUE = "due"
    private const val EXTRA_SLOT = "slot"
    private const val EXTRA_IDENTITY = "identity"
    private const val EXTRA_KEY = "reminder_key"

    fun hasPermission(context: Context): Boolean =
        Build.VERSION.SDK_INT < 33 ||
            ContextCompat.checkSelfPermission(
                context, Manifest.permission.POST_NOTIFICATIONS,
            ) == PackageManager.PERMISSION_GRANTED

    private fun prefs(context: Context) =
        context.applicationContext
            .getSharedPreferences(PREFS, Context.MODE_PRIVATE)

    private fun scheduledIds(context: Context): Set<Long> =
        prefs(context).getString(KEY_SCHEDULED_IDS, "")
            ?.split(",")?.mapNotNull { it.toLongOrNull() }?.toSet()
            ?: emptySet()

    /** Armed fire times by reminder key ("key\tfireAtMillis" lines). */
    private fun plannedFireAt(context: Context): Map<String, Long> =
        prefs(context).getString(KEY_PLANNED, "")
            ?.lineSequence()
            ?.mapNotNull { line ->
                val sep = line.lastIndexOf('\t')
                if (sep <= 0) null
                else line.substring(0, sep) to
                    (line.substring(sep + 1).toLongOrNull() ?: return@mapNotNull null)
            }?.toMap() ?: emptyMap()

    private fun notifiedKeys(context: Context): MutableSet<String> =
        prefs(context).getStringSet(KEY_NOTIFIED, emptySet())
            ?.toMutableSet() ?: mutableSetOf()

    /**
     * (Re)schedule reminders for [loans] under server [identity];
     * cancel alarms for every previously scheduled loan not in the
     * list, and for everything if the identity changed.
     */
    // All prefs read-modify-writes (schedule/cancel/markNotified)
    // serialise on this object: the receiver marking a catch-up
    // notified while schedule() rewrites the notified set would
    // otherwise lose one update and re-notify (or drop) a loan.
    @Synchronized
    fun schedule(context: Context, loans: List<LoanDto>, identity: String?) {
        val alarm = context.getSystemService(AlarmManager::class.java) ?: return
        ensureChannel(context)
        val prefs = prefs(context)
        val previousIdentity = prefs.getString(KEY_IDENTITY, null)
        val previousIds = scheduledIds(context)
        val active = loans.filter { it.returnedAt == null }
        val activeIds = active.map { it.id }.toSet()

        // Loans gone from the list (returned/deleted) and, on an
        // identity change, every old alarm: cancel both slots.
        val toCancel = if (previousIdentity != identity) {
            previousIds
        } else {
            previousIds - activeIds
        }
        for (id in toCancel) {
            for (slot in 0..1) {
                alarm.cancel(pendingIntent(context, id, slot, previousIdentity))
            }
        }

        val notified = notifiedKeys(context)
        // Fire times already armed, by reminder key. Re-arming a
        // catch-up (fireAt = now+60s) on every schedule() call —
        // app start, every sync — perpetually postpones it if
        // schedule runs more often than the catch-up delay
        // (reminder starvation). Keep the original fire time.
        val planned = plannedFireAt(context).toMutableMap()
        val armedKeys = mutableSetOf<String>()
        val now = ZonedDateTime.now()
        for (loan in active) {
            val plan = reminderPlan(loan, now, notified)
            val plannedSlots = plan.map { it.slot }.toSet()
            for (slot in 0..1) {
                if (slot !in plannedSlots) {
                    alarm.cancel(pendingIntent(context, loan.id, slot, identity))
                }
            }
            for (reminder in plan) {
                armedKeys += reminder.key
                val existingFireAt = planned[reminder.key]
                if (existingFireAt != null &&
                    existingFireAt > System.currentTimeMillis() &&
                    existingFireAt < reminder.fireAtMillis
                ) {
                    // Already armed sooner than this plan would
                    // fire (a catch-up from an earlier schedule):
                    // leave that alarm untouched.
                    continue
                }
                planned[reminder.key] = reminder.fireAtMillis
                // One-hour inexact window: battery-friendly and needs
                // no exact-alarm permission. Catch-ups (fire time a
                // minute out) use a short window so they are prompt.
                val window = if (reminder.fireAtMillis - System.currentTimeMillis() < 10 * 60 * 1000L) {
                    5 * 60 * 1000L
                } else {
                    60 * 60 * 1000L
                }
                alarm.setWindow(
                    AlarmManager.RTC_WAKEUP, reminder.fireAtMillis, window,
                    pendingIntent(context, loan, reminder.slot, identity, reminder.key),
                )
            }
        }
        // Prune notified keys for loans no longer active so the set
        // cannot grow without limit.
        val keptNotified = notified.filter { key ->
            key.substringBefore(':').toLongOrNull() in activeIds
        }.toSet()
        prefs.edit()
            .putString(KEY_SCHEDULED_IDS, activeIds.joinToString(","))
            .putString(KEY_IDENTITY, identity)
            .putStringSet(KEY_NOTIFIED, keptNotified)
            .putString(
                KEY_PLANNED,
                planned.filterKeys { it in armedKeys }
                    .entries.joinToString("\n") { "${it.key}\t${it.value}" },
            )
            .apply()
    }

    /** Cancel every persisted alarm (reminders turned off). */
    @Synchronized
    fun cancelAll(context: Context) {
        val alarm = context.getSystemService(AlarmManager::class.java)
        val identity = prefs(context).getString(KEY_IDENTITY, null)
        if (alarm != null) {
            for (id in scheduledIds(context)) {
                for (slot in 0..1) {
                    alarm.cancel(pendingIntent(context, id, slot, identity))
                }
            }
        }
        prefs(context).edit()
            .remove(KEY_SCHEDULED_IDS)
            .remove(KEY_IDENTITY)
            .remove(KEY_PLANNED)
            .apply()
    }

    @Synchronized
    fun cancel(context: Context, loan: LoanDto) {
        val alarm = context.getSystemService(AlarmManager::class.java) ?: return
        val identity = prefs(context).getString(KEY_IDENTITY, null)
        for (slot in 0..1) alarm.cancel(pendingIntent(context, loan.id, slot, identity))
        val remaining = scheduledIds(context) - loan.id
        prefs(context).edit()
            .putString(KEY_SCHEDULED_IDS, remaining.joinToString(","))
            .apply()
    }

    /**
     * Refresh alarms from the cached library if reminders are on;
     * cancel everything if they are off. Safe to call on app start,
     * after sync, after lending/returning, and from the boot
     * receiver. A cache that cannot answer (scope mismatch) leaves
     * existing alarms alone — the receiver's identity/enabled
     * checks still guard posting.
     */
    suspend fun scheduleFromCache(context: Context) {
        val app = context.applicationContext as? InventoryApplication
            ?: return
        val enabled = runCatching {
            app.container.settingsRepository.loanRemindersEnabled.first()
        }.getOrDefault(false)
        if (!enabled) {
            cancelAll(context)
            return
        }
        val loans = runCatching {
            app.container.repository.cachedActiveLoans()
        }.getOrNull() ?: return
        val identity = runCatching {
            app.container.repository.currentCacheIdentity()
        }.getOrNull()
        schedule(context, loans, identity)
    }

    @Synchronized
    internal fun markNotified(context: Context, key: String?) {
        if (key.isNullOrBlank()) return
        val notified = notifiedKeys(context)
        notified += key
        prefs(context).edit().putStringSet(KEY_NOTIFIED, notified).apply()
    }

    private fun pendingIntent(
        context: Context,
        loanId: Long,
        slot: Int,
        identity: String?,
    ): PendingIntent = pendingIntent(context, loanId, slot, identity, null, null)

    private fun pendingIntent(
        context: Context,
        loan: LoanDto,
        slot: Int,
        identity: String?,
        key: String,
    ): PendingIntent = pendingIntent(context, loan.id, slot, identity, key, loan)

    private fun pendingIntent(
        context: Context,
        loanId: Long,
        slot: Int,
        identity: String?,
        key: String?,
        loan: LoanDto?,
    ): PendingIntent {
        val intent = Intent(context, LoanReminderReceiver::class.java).apply {
            // Distinct data URI per loan+slot+identity: PendingIntent
            // identity ignores extras, and (loanId * 2 + slot) as a
            // request code alone collides for large ids.
            data = Uri.parse(
                "agentic://loan-reminder/${identity ?: "none"}/$loanId/$slot"
            )
            putExtra(EXTRA_LOAN_ID, loanId)
            putExtra(EXTRA_SLOT, slot)
            putExtra(EXTRA_IDENTITY, identity)
            putExtra(EXTRA_KEY, key)
            if (loan != null) {
                putExtra(EXTRA_ITEM_ID, loan.itemId)
                putExtra(EXTRA_TITLE, loan.itemTitle)
                putExtra(EXTRA_BORROWER, loan.borrower)
                putExtra(EXTRA_DUE, loan.dueAt)
            }
        }
        return PendingIntent.getBroadcast(
            context, (loanId * 2 + slot).hashCode(), intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
    }

    private fun ensureChannel(context: Context) {
        if (Build.VERSION.SDK_INT < 26) return
        val manager = context.getSystemService(NotificationManager::class.java)
            ?: return
        if (manager.getNotificationChannel(CHANNEL_ID) == null) {
            manager.createNotificationChannel(
                NotificationChannel(
                    CHANNEL_ID,
                    "Loan reminders",
                    NotificationManager.IMPORTANCE_DEFAULT,
                ).apply {
                    description = "Reminders when a loaned item is due back"
                }
            )
        }
    }

    internal fun post(
        context: Context,
        loanId: Long,
        slot: Int,
        title: String,
        borrower: String,
        dueAt: String?,
    ): Boolean {
        // Explicit check (not just hasPermission) so lint can see
        // the POST_NOTIFICATIONS guard on notify() below.
        if (Build.VERSION.SDK_INT >= 33 &&
            ContextCompat.checkSelfPermission(
                context, Manifest.permission.POST_NOTIFICATIONS,
            ) != PackageManager.PERMISSION_GRANTED
        ) {
            return false
        }
        ensureChannel(context)
        val loan = LoanDto(
            id = loanId, itemId = 0, borrower = borrower, dueAt = dueAt,
        )
        val open = PendingIntent.getActivity(
            context, loanId.hashCode(),
            Intent(context, MainActivity::class.java).apply {
                flags = Intent.FLAG_ACTIVITY_SINGLE_TOP
                data = Uri.parse("agentic://loan/$loanId")
            },
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        val notification = NotificationCompat.Builder(context, CHANNEL_ID)
            .setSmallIcon(R.mipmap.ic_launcher)
            .setContentTitle(
                title.ifBlank { "Loan due" } + " — " + LoanDue.describe(loan)
            )
            .setContentText("On loan to $borrower")
            .setContentIntent(open)
            .setAutoCancel(true)
            .build()
        return runCatching {
            NotificationManagerCompat.from(context)
                .notify("loan:$loanId:$slot".hashCode(), notification)
            true
        }.getOrDefault(false)
    }

    internal object Extras {
        const val LOAN_ID = EXTRA_LOAN_ID
        const val ITEM_ID = EXTRA_ITEM_ID
        const val TITLE = EXTRA_TITLE
        const val BORROWER = EXTRA_BORROWER
        const val DUE = EXTRA_DUE
        const val SLOT = EXTRA_SLOT
        const val IDENTITY = EXTRA_IDENTITY
        const val KEY = EXTRA_KEY
    }
}

class LoanReminderReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val loanId = intent.getLongExtra(LoanReminders.Extras.LOAN_ID, -1L)
        val itemId = intent.getLongExtra(LoanReminders.Extras.ITEM_ID, -1L)
        val title = intent.getStringExtra(LoanReminders.Extras.TITLE) ?: ""
        val borrower = intent.getStringExtra(LoanReminders.Extras.BORROWER) ?: ""
        val due = intent.getStringExtra(LoanReminders.Extras.DUE)
        val slot = intent.getIntExtra(LoanReminders.Extras.SLOT, 0)
        val identity = intent.getStringExtra(LoanReminders.Extras.IDENTITY)
        val key = intent.getStringExtra(LoanReminders.Extras.KEY)
        if (loanId < 0) return
        val pending = goAsync()
        CoroutineScope(Dispatchers.IO).launch {
            try {
                val app = context.applicationContext as? InventoryApplication
                // Turned off since scheduling: never post, and drop
                // the remaining alarms for good measure.
                val enabled = app?.let {
                    runCatching {
                        it.container.settingsRepository
                            .loanRemindersEnabled.first()
                    }.getOrNull()
                }
                if (enabled == false) {
                    LoanReminders.cancelAll(context)
                    return@launch
                }
                // Scheduled under a different server than the one now
                // configured: that library's loans are not this
                // server's to remind about.
                val currentIdentity = app?.let {
                    runCatching {
                        it.container.repository.currentCacheIdentity()
                    }.getOrNull()
                }
                if (identity != null && currentIdentity != null &&
                    identity != currentIdentity
                ) {
                    return@launch
                }
                // Suppress if the cache says this loan is no longer
                // active (returned since scheduling). If the cache
                // cannot answer, still post: a possibly-stale
                // reminder beats a missed one, and the text names
                // the borrower/due date to check.
                val stillOut = app?.let {
                    runCatching {
                        it.container.repository
                            .cachedLoanStillOut(loanId, itemId)
                    }.getOrNull()
                }
                if (stillOut != false) {
                    if (LoanReminders.post(
                            context, loanId, slot, title, borrower, due,
                        )
                    ) {
                        LoanReminders.markNotified(context, key)
                    }
                }
            } finally {
                pending.finish()
            }
        }
    }
}

/**
 * Alarms do not survive reboot or app update, and a timezone change
 * moves what 09:00 local means: reschedule from the cache on each.
 * These are protected system broadcasts (only Android can send
 * them).
 */
class LoanReminderBootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        // Exported only for these protected system broadcasts,
        // which other apps cannot send; ignore anything else.
        if (intent.action !in setOf(
                Intent.ACTION_BOOT_COMPLETED,
                Intent.ACTION_MY_PACKAGE_REPLACED,
                Intent.ACTION_TIMEZONE_CHANGED,
            )
        ) return
        val pending = goAsync()
        CoroutineScope(Dispatchers.IO).launch {
            try {
                // Sync first if configured, so loans lent/returned
                // on another device since the cache was filled are
                // reflected; scheduleFromCache falls back to the
                // cache if the sync cannot run.
                val app = context.applicationContext as? InventoryApplication
                if (app != null) {
                    runCatching {
                        if (app.container.settingsRepository.current()
                                .isConfigured
                        ) {
                            app.container.repository.sync()
                        }
                    }
                }
                LoanReminders.scheduleFromCache(context)
            } finally {
                pending.finish()
            }
        }
    }
}

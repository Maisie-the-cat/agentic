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
import android.os.Build
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import com.agentic.inventory.InventoryApplication
import com.agentic.inventory.MainActivity
import com.agentic.inventory.R
import com.agentic.inventory.data.dto.LoanDto
import com.agentic.inventory.util.LoanDue
import java.time.LocalDate
import java.time.LocalTime
import java.time.ZoneId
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
 * again on the due date if still out. Alarms are (re)scheduled
 * whenever the loan list is loaded or a loan changes, and cancelled
 * for returned loans. The receiver re-checks the cache before
 * posting, so a loan returned since scheduling does not notify.
 * Notifications need POST_NOTIFICATIONS on Android 13+; without it
 * reminders simply do not post (the Loans screen still shows due
 * state in-app).
 */
object LoanReminders {
    private const val CHANNEL_ID = "loan_reminders"
    private const val EXTRA_LOAN_ID = "loan_id"
    private const val EXTRA_ITEM_ID = "item_id"
    private const val EXTRA_TITLE = "title"
    private const val EXTRA_BORROWER = "borrower"
    private const val EXTRA_DUE = "due"

    fun hasPermission(context: Context): Boolean =
        Build.VERSION.SDK_INT < 33 ||
            ContextCompat.checkSelfPermission(
                context, Manifest.permission.POST_NOTIFICATIONS,
            ) == PackageManager.PERMISSION_GRANTED

    /** (Re)schedule reminders for [loans]; cancel for all others known. */
    fun schedule(context: Context, loans: List<LoanDto>) {
        val alarm = context.getSystemService(AlarmManager::class.java) ?: return
        ensureChannel(context)
        val today = LocalDate.now()
        for (loan in loans) {
            // Two slots per loan: due-soon entry and due date.
            for (slot in 0..1) {
                val pending = pendingIntent(context, loan, slot)
                val due = LoanDue.dueDate(loan)
                val fireDate = when {
                    loan.returnedAt != null || due == null -> null
                    slot == 0 -> due.minusDays(LoanDue.DUE_SOON_DAYS)
                    else -> due
                }
                if (fireDate == null || fireDate.isBefore(today)) {
                    alarm.cancel(pending)
                    continue
                }
                val fireAt = fireDate.atTime(LocalTime.of(9, 0))
                    .atZone(ZoneId.systemDefault()).toInstant().toEpochMilli()
                if (fireAt <= System.currentTimeMillis()) {
                    alarm.cancel(pending)
                    continue
                }
                // One-hour inexact window: battery-friendly and needs
                // no exact-alarm permission.
                alarm.setWindow(
                    AlarmManager.RTC_WAKEUP, fireAt, 60 * 60 * 1000L, pending,
                )
            }
        }
    }

    fun cancel(context: Context, loan: LoanDto) {
        val alarm = context.getSystemService(AlarmManager::class.java) ?: return
        for (slot in 0..1) alarm.cancel(pendingIntent(context, loan, slot))
    }

    private fun pendingIntent(
        context: Context,
        loan: LoanDto,
        slot: Int,
    ): PendingIntent {
        val intent = Intent(context, LoanReminderReceiver::class.java).apply {
            putExtra(EXTRA_LOAN_ID, loan.id)
            putExtra(EXTRA_ITEM_ID, loan.itemId)
            putExtra(EXTRA_TITLE, loan.itemTitle)
            putExtra(EXTRA_BORROWER, loan.borrower)
            putExtra(EXTRA_DUE, loan.dueAt)
        }
        // Request code per loan+slot; loan ids are server-unique.
        val requestCode = (loan.id * 2 + slot).toInt()
        return PendingIntent.getBroadcast(
            context, requestCode, intent,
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
        title: String,
        borrower: String,
        dueAt: String?,
    ) {
        // Explicit check (not just hasPermission) so lint can see
        // the POST_NOTIFICATIONS guard on notify() below.
        if (Build.VERSION.SDK_INT >= 33 &&
            ContextCompat.checkSelfPermission(
                context, Manifest.permission.POST_NOTIFICATIONS,
            ) != PackageManager.PERMISSION_GRANTED
        ) {
            return
        }
        ensureChannel(context)
        val loan = LoanDto(
            id = loanId, itemId = 0, borrower = borrower, dueAt = dueAt,
        )
        val open = PendingIntent.getActivity(
            context, loanId.toInt(),
            Intent(context, MainActivity::class.java).apply {
                flags = Intent.FLAG_ACTIVITY_SINGLE_TOP
            },
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        val notification = NotificationCompat.Builder(context, CHANNEL_ID)
            .setSmallIcon(R.drawable.ic_launcher)
            .setContentTitle(
                title.ifBlank { "Loan due" } + " — " + LoanDue.describe(loan)
            )
            .setContentText("On loan to $borrower")
            .setContentIntent(open)
            .setAutoCancel(true)
            .build()
        runCatching {
            NotificationManagerCompat.from(context)
                .notify(loanId.toInt(), notification)
        }
    }
}

class LoanReminderReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val loanId = intent.getLongExtra("loan_id", -1L)
        val itemId = intent.getLongExtra("item_id", -1L)
        val title = intent.getStringExtra("title") ?: ""
        val borrower = intent.getStringExtra("borrower") ?: ""
        val due = intent.getStringExtra("due")
        if (loanId < 0) return
        // Suppress if the cache says this loan is no longer active
        // (returned since scheduling). If the cache cannot answer,
        // still post: a possibly-stale reminder beats a missed one,
        // and the text names the borrower/due date to check.
        val pending = goAsync()
        CoroutineScope(Dispatchers.IO).launch {
            try {
                val app = context.applicationContext as? InventoryApplication
                val stillOut = app?.let {
                    runCatching {
                        it.container.repository.items.first()
                            .firstOrNull { item -> item.id == itemId }
                            ?.activeLoan?.id == loanId
                    }.getOrNull()
                }
                if (stillOut != false) {
                    LoanReminders.post(context, loanId, title, borrower, due)
                }
            } finally {
                pending.finish()
            }
        }
    }
}

// SPDX-License-Identifier: GPL-3.0-only
package com.agentic.inventory.util

import com.agentic.inventory.data.dto.LoanDto
import java.time.LocalDate
import java.time.temporal.ChronoUnit

enum class LoanDueState { OVERDUE, DUE_TODAY, DUE_SOON, OK, NO_DUE_DATE }

/**
 * Loan due-date classification and reminder planning (pure,
 * unit-tested). Dates are compared as calendar days in the device
 * timezone: a loan due today is not overdue until tomorrow.
 */
object LoanDue {
    const val DUE_SOON_DAYS = 3L

    fun dueDate(loan: LoanDto): LocalDate? {
        val raw = loan.dueAt?.trim()?.takeIf { it.isNotEmpty() } ?: return null
        if (!raw.contains('T')) {
            return runCatching { LocalDate.parse(raw.take(10)) }.getOrNull()
        }
        // RFC 3339 with offset: the local calendar date, which can
        // differ from the UTC date part near midnight.
        runCatching {
            return java.time.OffsetDateTime.parse(raw)
                .atZoneSameInstant(java.time.ZoneId.systemDefault())
                .toLocalDate()
        }
        return runCatching { LocalDate.parse(raw.take(10)) }.getOrNull()
    }

    fun state(loan: LoanDto, today: LocalDate = LocalDate.now()): LoanDueState {
        if (loan.returnedAt != null) return LoanDueState.OK
        val due = dueDate(loan) ?: return LoanDueState.NO_DUE_DATE
        val days = ChronoUnit.DAYS.between(today, due)
        return when {
            days < 0 -> LoanDueState.OVERDUE
            days == 0L -> LoanDueState.DUE_TODAY
            days <= DUE_SOON_DAYS -> LoanDueState.DUE_SOON
            else -> LoanDueState.OK
        }
    }

    /** Loans worth reminding about now, most urgent first. */
    fun needingReminder(
        loans: List<LoanDto>,
        today: LocalDate = LocalDate.now(),
    ): List<LoanDto> = loans
        .filter { state(it, today) in setOf(
            LoanDueState.OVERDUE, LoanDueState.DUE_TODAY, LoanDueState.DUE_SOON,
        ) }
        .sortedBy { dueDate(it) }

    fun describe(loan: LoanDto, today: LocalDate = LocalDate.now()): String {
        val due = dueDate(loan) ?: return "No due date"
        val days = ChronoUnit.DAYS.between(today, due)
        return when {
            days < -1 -> "${-days} days overdue"
            days == -1L -> "1 day overdue"
            days == 0L -> "Due today"
            days == 1L -> "Due tomorrow"
            else -> "Due in $days days"
        }
    }
}

/** One planned reminder alarm for a loan. */
data class ReminderSlot(
    val slot: Int,
    val fireAtMillis: Long,
    /** Stable identity of this reminder, for once-only catch-ups. */
    val key: String,
)

/**
 * Reminder planning (pure, unit-tested): slot 0 fires at 09:00
 * local on the day the loan enters the due-soon window, slot 1 at
 * 09:00 on the due date. A slot whose time has already passed —
 * reminders enabled late, phone off, app not opened — is not
 * silently dropped (the old behaviour: an overdue loan simply
 * never reminded): the most recent passed slot becomes a one-off
 * catch-up a minute from now, unless [notified] shows it already
 * posted. Only the most recent passed slot catches up, so a loan
 * found long overdue produces one notification, not two.
 */
fun reminderPlan(
    loan: LoanDto,
    now: java.time.ZonedDateTime,
    notified: Set<String>,
): List<ReminderSlot> {
    if (loan.returnedAt != null) return emptyList()
    val due = LoanDue.dueDate(loan) ?: return emptyList()
    val dates = listOf(due.minusDays(LoanDue.DUE_SOON_DAYS), due)
    val slots = dates.mapIndexed { slot, date ->
        ReminderSlot(
            slot = slot,
            fireAtMillis = date.atTime(9, 0).atZone(now.zone)
                .toInstant().toEpochMilli(),
            key = "${loan.id}:$slot:${loan.dueAt}",
        )
    }
    val nowMillis = now.toInstant().toEpochMilli()
    val future = slots.filter { it.fireAtMillis > nowMillis }
    val passed = slots.filter {
        it.fireAtMillis <= nowMillis && it.key !in notified
    }
    val catchUp = passed.maxByOrNull { it.slot }?.let {
        it.copy(fireAtMillis = nowMillis + 60_000L)
    }
    return listOfNotNull(catchUp) + future
}

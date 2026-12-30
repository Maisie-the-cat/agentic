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

    fun dueDate(loan: LoanDto): LocalDate? =
        loan.dueAt?.take(10)?.let { runCatching { LocalDate.parse(it) }.getOrNull() }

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

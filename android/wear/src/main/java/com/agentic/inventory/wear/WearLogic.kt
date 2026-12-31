package com.agentic.inventory.wear

import com.agentic.inventory.wear.data.LoanDto
import com.agentic.inventory.wear.data.StatsDto
import java.text.NumberFormat
import java.time.LocalDate
import java.time.temporal.ChronoUnit

/**
 * Pure glance logic (due dates, snapshot, reminder selection),
 * split out of the UI/services so it is unit-testable on the JVM.
 * Dates on the wire are YYYY-MM-DD or RFC 3339; only the date part
 * matters on a watch.
 */

fun parseDueDate(raw: String?): LocalDate? =
    raw?.take(10)?.let { runCatching { LocalDate.parse(it) }.getOrNull() }

fun isOverdue(loan: LoanDto, today: LocalDate): Boolean =
    loan.returnedAt == null && parseDueDate(loan.dueAt)?.isBefore(today) == true

/** "Overdue by 2d", "Due today", "Due tomorrow", "Due in 5d", or "". */
fun dueLabel(loan: LoanDto, today: LocalDate): String {
    val due = parseDueDate(loan.dueAt) ?: return ""
    return when (val days = ChronoUnit.DAYS.between(today, due)) {
        0L -> "Due today"
        1L -> "Due tomorrow"
        -1L -> "Overdue by 1d"
        else -> if (days > 1) "Due in ${days}d" else "Overdue by ${-days}d"
    }
}

/** Active loans first by due date (no due date last), then title. */
fun sortLoansForGlance(loans: List<LoanDto>): List<LoanDto> =
    // Parse each due date once, not per comparison.
    loans.filter { it.returnedAt == null }
        .map { it to (parseDueDate(it.dueAt) ?: LocalDate.MAX) }
        .sortedWith(
            compareBy<Pair<LoanDto, LocalDate>> { it.second }
                .thenBy { it.first.itemTitle.lowercase() }
        )
        .map { it.first }

/**
 * Loans worth reminding about: overdue, or due within [withinDays]
 * (inclusive). Returned loans and loans with no/unparseable due
 * date never remind.
 */
fun loansDueSoon(
    loans: List<LoanDto>,
    today: LocalDate,
    withinDays: Long = 3,
): List<LoanDto> = sortLoansForGlance(loans).filter { loan ->
    val due = parseDueDate(loan.dueAt) ?: return@filter false
    !due.isAfter(today.plusDays(withinDays))
}

/**
 * Stable signature of a reminder set for one day, so the periodic
 * worker notifies once per day per set instead of every run.
 */
fun reminderSignature(loans: List<LoanDto>, today: LocalDate): String =
    today.toString() + "|" + loans.joinToString(",") { "${it.id}:${it.dueAt}" }

/** What the tile / complication / home screen show without network. */
data class GlanceSnapshot(
    val configured: Boolean = false,
    val totalItems: Long = 0,
    val activeLoans: Long = 0,
    val totalValueCents: Long = 0,
    val overdueCount: Int = 0,
    val nextDueTitle: String = "",
    val nextDueDate: String = "",
    val nextDueBorrower: String = "",
    val updatedAtMillis: Long = 0,
    /**
     * A server is configured but no snapshot for *this* server has
     * been fetched yet (just changed server/token, or the stored
     * snapshot belonged to a previous identity). Distinct from
     * unconfigured ("Set up") and from a real empty library
     * ("Nothing out"): the counts are unknown, not zero.
     */
    val awaitingRefresh: Boolean = false,
) {
    /** Short complication text, e.g. "3 out · 1 overdue" / "Nothing out". */
    fun complicationShortText(): String = when {
        awaitingRefresh -> "Refresh"
        !configured -> "Set up"
        activeLoans == 0L -> "Nothing out"
        overdueCount > 0 -> "$activeLoans out · $overdueCount overdue"
        else -> "$activeLoans out"
    }

    fun complicationLongText(today: LocalDate): String = when {
        awaitingRefresh -> "Agentic: open the app to refresh loans"
        !configured -> "Agentic: open the app to set up your server"
        activeLoans == 0L -> "Agentic: $totalItems items, nothing on loan"
        nextDueTitle.isNotBlank() -> {
            val due = parseDueDate(nextDueDate)
            val whenText = when {
                due == null -> ""
                due.isBefore(today) -> " (overdue)"
                due == today -> " (due today)"
                else -> " (due $nextDueDate)"
            }
            "Agentic: $activeLoans on loan, next \"$nextDueTitle\"$whenText"
        }
        else -> "Agentic: $activeLoans on loan"
    }
}

fun snapshotFrom(
    stats: StatsDto,
    loans: List<LoanDto>,
    today: LocalDate,
    nowMillis: Long,
): GlanceSnapshot {
    val sorted = sortLoansForGlance(loans)
    val nextDue = sorted.firstOrNull { parseDueDate(it.dueAt) != null }
    return GlanceSnapshot(
        configured = true,
        totalItems = stats.totalItems,
        // Prefer the server's count; the loan list may be capped.
        activeLoans = maxOf(stats.activeLoans, sorted.size.toLong()),
        totalValueCents = stats.totalValueCents,
        overdueCount = sorted.count { isOverdue(it, today) },
        nextDueTitle = nextDue?.itemTitle ?: "",
        nextDueDate = nextDue?.dueAt?.take(10) ?: "",
        nextDueBorrower = nextDue?.borrower ?: "",
        updatedAtMillis = nowMillis,
    )
}

/**
 * The snapshot a glance surface may display, given the identity-
 * gated [stored] snapshot and whether a server is currently
 * configured. Unconfigured always reads as set-up (never a previous
 * server's numbers, e.g. after settings corruption or Keystore key
 * loss emptied the settings without a save/clear passing through
 * the identity pin); configured with no snapshot for this identity
 * reads as awaiting-refresh, not as an empty library.
 */
fun displaySnapshot(
    stored: GlanceSnapshot,
    settingsConfigured: Boolean,
): GlanceSnapshot = when {
    !settingsConfigured -> GlanceSnapshot()
    stored.configured -> stored
    else -> GlanceSnapshot(configured = true, awaitingRefresh = true)
}

/**
 * Whether a stored snapshot pinned to [storedIdentity] belongs to
 * the current [identityHash]. Strict: a missing pin (null, a
 * pre-identity install) has an unknown owner and matches nothing —
 * it may predate a server change made before pinning existed, so
 * showing it could show the previous household. The explicit
 * unconfigured pin is "".
 */
fun snapshotIdentityMatches(
    storedIdentity: String?,
    identityHash: String?,
): Boolean = storedIdentity != null && storedIdentity == (identityHash ?: "")

/**
 * Whether a fetch that ran under [identityHash] may store its
 * snapshot over a pin of [storedIdentity]. An unconfigured fetch
 * (null identity) never stores; a missing pin is adopted because
 * the data was just fetched from this identity; any other mismatch
 * is a fetch that started under a previous server.
 */
fun canSaveSnapshot(
    storedIdentity: String?,
    identityHash: String?,
): Boolean = identityHash != null &&
    (storedIdentity == null || storedIdentity == identityHash)

/** Cents -> locale currency (the API contract carries no currency). */
fun formatMoney(cents: Long): String =
    // BigDecimal, not Double: large cent values lose pennies in binary FP.
    NumberFormat.getCurrencyInstance()
        .format(java.math.BigDecimal(cents).movePointLeft(2))

/** "★ 4" style rating, or "" when unrated. */
fun ratingLabel(rating: Int?): String =
    if (rating == null || rating <= 0) "" else "★ $rating"

/**
 * Phone-sent settings are accepted only when fresh and not a
 * replay: sent within the last 15 minutes (small clock skew
 * allowed), and newer than the last send this watch applied.
 * A DataItem/message left over from an old send — possibly with a
 * since-rotated token, or for a server the user has since changed
 * on the watch by hand — must not silently overwrite current
 * settings.
 */
fun isFreshPhoneSettings(
    sentAtMillis: Long,
    nowMillis: Long,
    lastAppliedSentAtMillis: Long,
): Boolean {
    if (sentAtMillis <= 0L) return false
    if (sentAtMillis <= lastAppliedSentAtMillis) return false
    val age = nowMillis - sentAtMillis
    return age in -5 * 60 * 1000L..15 * 60 * 1000L
}

/**
 * Whether a failed fetch is worth WorkManager retrying. Network
 * failures, 429 and 5xx may heal; auth/redirect/not-found/other
 * 4xx and malformed responses will fail identically until the
 * user changes something, so retrying them just burns watch
 * battery (the periodic schedule still re-checks later).
 */
fun isRetryableWearError(httpCode: Int?, isNetworkFailure: Boolean): Boolean =
    isNetworkFailure || httpCode == 429 || (httpCode != null && httpCode >= 500)

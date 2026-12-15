package com.agentic.inventory.util

import java.text.NumberFormat
import java.time.LocalDate
import java.time.OffsetDateTime
import java.time.format.DateTimeFormatter
import java.time.format.FormatStyle
import java.util.Currency
import java.util.Locale

/** Pure formatting helpers (unit-tested, no Android dependencies). */
object Format {

    /**
     * Cents -> localised currency, e.g. 1299 -> "£12.99" (en-GB).
     * The contract carries no currency, so the device locale's currency is
     * used; this is documented in the README.
     */
    fun price(cents: Long?, locale: Locale = Locale.getDefault()): String? {
        if (cents == null) return null
        val fmt = NumberFormat.getCurrencyInstance(locale)
        return fmt.format(cents / 100.0)
    }

    fun priceOrDash(cents: Long?, locale: Locale = Locale.getDefault()): String =
        price(cents, locale) ?: "—"

    /** "12.99" / "£12.99" / "12" -> cents, or null if unparseable/blank. */
    fun parsePriceToCents(text: String): Long? {
        val cleaned = text.trim()
            .replace(Regex("[^0-9.\\-]"), "")
        if (cleaned.isEmpty() || cleaned == "-" || cleaned == ".") return null
        val value = cleaned.toDoubleOrNull() ?: return null
        if (value < 0) return null
        return Math.round(value * 100.0)
    }

    /** Cents -> plain editable text, e.g. 1299 -> "12.99". */
    fun centsToEditable(cents: Long?): String =
        cents?.let { String.format(Locale.US, "%.2f", it / 100.0) } ?: ""

    /**
     * ISO date ("2026-12-15") or ISO date-time -> medium localised date.
     * Unparseable input is returned unchanged rather than hidden.
     */
    fun date(iso: String?, locale: Locale = Locale.getDefault()): String? {
        if (iso.isNullOrBlank()) return null
        val formatter = DateTimeFormatter.ofLocalizedDate(FormatStyle.MEDIUM).withLocale(locale)
        runCatching { return LocalDate.parse(iso.take(10)).format(formatter) }
        runCatching { return OffsetDateTime.parse(iso).toLocalDate().format(formatter) }
        return iso
    }

    fun currencySymbol(locale: Locale = Locale.getDefault()): String =
        runCatching { Currency.getInstance(locale).symbol }.getOrDefault("")

    /** "1 item" / "42 items". */
    fun count(n: Long, singular: String, plural: String = singular + "s"): String =
        if (n == 1L) "1 $singular" else "$n $plural"
}

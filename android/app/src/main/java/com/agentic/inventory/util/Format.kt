package com.agentic.inventory.util

import java.text.NumberFormat
import java.time.LocalDate
import java.math.BigDecimal
import java.time.Instant
import java.time.OffsetDateTime
import java.time.ZoneId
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
        // BigDecimal: exact for large cent values where Double loses pennies.
        return fmt.format(BigDecimal(cents).movePointLeft(2))
    }

    fun priceOrDash(cents: Long?, locale: Locale = Locale.getDefault()): String =
        price(cents, locale) ?: "—"

    /**
     * "12.99" / "£12.99" / "12" / "12,99" / "1,299.99" -> cents, or null if
     * unparseable/blank/negative. A single comma followed by 1-2 digits is
     * a decimal comma; comma groups of three are thousands separators.
     * (Previously "12,99" silently became £1,299.00.)
     */
    fun parsePriceToCents(text: String): Long? {
        var cleaned = text.trim().replace(Regex("[^0-9.,\\-]"), "")
        if (cleaned.isEmpty() || cleaned.startsWith("-")) return null
        cleaned = when {
            // European grouping: 1.299,99 (dot thousands, comma decimal).
            Regex("^\\d{1,3}(\\.\\d{3})+,\\d{1,2}$").matches(cleaned) ->
                cleaned.replace(".", "").replace(",", ".")
            cleaned.contains('.') -> cleaned.replace(",", "")
            Regex("^\\d{1,3}(,\\d{3})+$").matches(cleaned) ->
                cleaned.replace(",", "")
            Regex("^\\d+,\\d{1,2}$").matches(cleaned) ->
                cleaned.replace(",", ".")
            else -> cleaned
        }
        // ".99" and "12." are plainly meant as amounts.
        if (cleaned.startsWith(".")) cleaned = "0$cleaned"
        if (cleaned.endsWith(".")) cleaned = cleaned.dropLast(1)
        if (!Regex("^\\d+(\\.\\d{1,2})?$").matches(cleaned)) return null
        return runCatching {
            BigDecimal(cleaned).movePointRight(2).longValueExact()
        }.getOrNull()
    }

    /** Cents -> plain editable text, e.g. 1299 -> "12.99". */
    fun centsToEditable(cents: Long?): String =
        cents?.let { BigDecimal(it).movePointLeft(2).toPlainString() } ?: ""

    /**
     * ISO date ("2026-12-15") or ISO date-time -> medium localised date.
     * Unparseable input is returned unchanged rather than hidden.
     */
    fun date(iso: String?, locale: Locale = Locale.getDefault()): String? {
        if (iso.isNullOrBlank()) return null
        val formatter = DateTimeFormatter.ofLocalizedDate(FormatStyle.MEDIUM).withLocale(locale)
        if (!iso.contains('T')) {
            runCatching { return LocalDate.parse(iso).format(formatter) }
            return iso
        }
        // Date-times are instants: show the local calendar date, which can
        // differ from the UTC date near midnight.
        runCatching {
            return OffsetDateTime.parse(iso)
                .atZoneSameInstant(ZoneId.systemDefault()).toLocalDate()
                .format(formatter)
        }
        runCatching {
            return Instant.parse(iso).atZone(ZoneId.systemDefault())
                .toLocalDate().format(formatter)
        }
        // Offset-less date-time: its calendar date as written.
        runCatching {
            return java.time.LocalDateTime.parse(iso)
                .toLocalDate().format(formatter)
        }
        return iso
    }

    fun currencySymbol(locale: Locale = Locale.getDefault()): String =
        runCatching { Currency.getInstance(locale).symbol }.getOrDefault("")

    /** "1 item" / "42 items". */
    fun count(n: Long, singular: String, plural: String = singular + "s"): String =
        if (n == 1L) "1 $singular" else "$n $plural"
}

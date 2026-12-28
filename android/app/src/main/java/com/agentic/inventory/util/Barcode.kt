package com.agentic.inventory.util

/** Barcode / ISBN validation, normalisation and equivalence (pure, unit-tested). */
object Barcode {

    /** Strip spaces and hyphens; upper-case the ISBN-10 check character. */
    fun normalise(raw: String): String =
        raw.trim().replace(" ", "").replace("-", "").uppercase()

    /**
     * Format-aware normalisation. [format] is an ML Kit format name
     * ("EAN_13", "UPC_E", "CODE_128", ...) or null for typed input.
     * Retail formats are digits-only; free-form formats (Code 128 / QR)
     * keep their characters apart from surrounding whitespace, because
     * hyphens/spaces can be significant in a publisher/game code.
     */
    fun normaliseForFormat(raw: String, format: String?): String = when (format) {
        "EAN_13", "EAN_8", "UPC_A", "UPC_E", "ITF", "CODABAR" ->
            raw.filter { it.isDigit() }
        "CODE_128", "CODE_39", "CODE_93", "QR_CODE", "DATA_MATRIX", "AZTEC", "PDF417" ->
            raw.trim()
        else -> normalise(raw)
    }

    /** ISBN-13: 13 digits, prefix 978/979, mod-10 checksum. */
    fun isValidIsbn13(raw: String): Boolean {
        val s = normalise(raw)
        if (s.length != 13 || !s.all { it.isDigit() }) return false
        if (!s.startsWith("978") && !s.startsWith("979")) return false
        return ean13ChecksumOk(s)
    }

    /** ISBN-10: 9 digits + check digit or 'X', mod-11 checksum. */
    fun isValidIsbn10(raw: String): Boolean {
        val s = normalise(raw)
        if (s.length != 10) return false
        if (!s.take(9).all { it.isDigit() }) return false
        val check = s[9]
        if (!check.isDigit() && check != 'X') return false
        var sum = 0
        for (i in 0 until 9) sum += (10 - i) * (s[i] - '0')
        sum += if (check == 'X') 10 else (check - '0')
        return sum % 11 == 0
    }

    fun isValidIsbn(raw: String): Boolean = isValidIsbn13(raw) || isValidIsbn10(raw)

    /** ISBN-10 -> ISBN-13 (978 prefix + recomputed check digit), or null. */
    fun isbn10To13(raw: String): String? {
        val s = normalise(raw)
        if (!isValidIsbn10(s)) return null
        val core = "978" + s.take(9)
        var sum = 0
        for (i in core.indices) sum += (core[i] - '0') * if (i % 2 == 0) 1 else 3
        return core + ((10 - sum % 10) % 10)
    }

    /** ISBN-13 -> ISBN-10; only possible for the 978 prefix, else null. */
    fun isbn13To10(raw: String): String? {
        val s = normalise(raw)
        if (!isValidIsbn13(s) || !s.startsWith("978")) return null
        val core = s.substring(3, 12)
        var sum = 0
        for (i in core.indices) sum += (10 - i) * (core[i] - '0')
        val check = (11 - sum % 11) % 11
        return core + if (check == 10) "X" else check.toString()
    }

    /** EAN-13 checksum (also covers ISBN-13 and UPC-A padded to 13). */
    fun ean13ChecksumOk(s: String): Boolean {
        if (s.length != 13 || !s.all { it.isDigit() }) return false
        var sum = 0
        for (i in 0 until 12) {
            val d = s[i] - '0'
            sum += if (i % 2 == 0) d else d * 3
        }
        val check = (10 - (sum % 10)) % 10
        return check == (s[12] - '0')
    }

    /** UPC-A: 12 digits, mod-10 checksum with alternating 3/1 weights. */
    fun isValidUpcA(raw: String): Boolean {
        val s = normalise(raw)
        if (s.length != 12 || !s.all { it.isDigit() }) return false
        var sum = 0
        for (i in 0 until 11) {
            val d = s[i] - '0'
            sum += if (i % 2 == 0) d * 3 else d
        }
        val check = (10 - (sum % 10)) % 10
        return check == (s[11] - '0')
    }

    /** EAN-8: 8 digits. */
    fun isValidEan8(raw: String): Boolean {
        val s = normalise(raw)
        if (s.length != 8 || !s.all { it.isDigit() }) return false
        var sum = 0
        for (i in 0 until 7) {
            val d = s[i] - '0'
            sum += if (i % 2 == 0) d * 3 else d
        }
        val check = (10 - (sum % 10)) % 10
        return check == (s[7] - '0')
    }

    /**
     * Expand a UPC-E (8 digits: number-system, 6 compressed digits, check)
     * to its UPC-A form, or null if it is not a well-formed UPC-E.
     * The check digit is carried over, so a valid UPC-E expands to a
     * valid UPC-A; [isValidUpcE] verifies that.
     */
    fun upcEToUpcA(raw: String): String? {
        val s = normalise(raw)
        if (s.length != 8 || !s.all { it.isDigit() }) return null
        if (s[0] != '0' && s[0] != '1') return null
        val d = s.substring(1, 7)
        val manufacturer: String
        val product: String
        when (d[5]) {
            '0', '1', '2' -> {
                manufacturer = "${d[0]}${d[1]}${d[5]}00"
                product = "00${d[2]}${d[3]}${d[4]}"
            }
            '3' -> {
                manufacturer = "${d[0]}${d[1]}${d[2]}00"
                product = "000${d[3]}${d[4]}"
            }
            '4' -> {
                manufacturer = "${d[0]}${d[1]}${d[2]}${d[3]}0"
                product = "0000${d[4]}"
            }
            else -> {
                manufacturer = d.substring(0, 5)
                product = "0000${d[5]}"
            }
        }
        return "${s[0]}$manufacturer$product${s[7]}"
    }

    fun isValidUpcE(raw: String): Boolean =
        upcEToUpcA(raw)?.let { isValidUpcA(it) } ?: false

    /**
     * Every code that denotes the same product as [raw]: ISBN-10/13 pair,
     * UPC-A with its EAN-13 zero-padded form, UPC-E with its UPC-A (and
     * EAN-13) expansion. Used for duplicate detection so the same book
     * scanned as ISBN-10 and later as ISBN-13 is one item, not two.
     * [format] (ML Kit name) disambiguates 8-digit codes: a UPC_E scan
     * expands, an EAN_8 scan does not; typed input tries both readings.
     */
    fun equivalentCodes(raw: String, format: String? = null): Set<String> {
        val s = normaliseForFormat(raw, format)
        if (s.isEmpty()) return emptySet()
        val out = linkedSetOf(s, normalise(raw))
        isbn10To13(s)?.let { out += it }
        isbn13To10(s)?.let { out += it }
        if (isValidUpcA(s)) out += "0$s" // UPC-A as EAN-13
        if (s.length == 13 && s.startsWith("0") && ean13ChecksumOk(s)) {
            val upc = s.substring(1)
            if (isValidUpcA(upc)) out += upc
        }
        if ((format == null || format == "UPC_E") && isValidUpcE(s)) {
            upcEToUpcA(s)?.let { upcA ->
                out += upcA
                out += "0$upcA"
            }
        }
        return out
    }

    /** True if two codes denote the same product (see [equivalentCodes]). */
    fun matches(a: String?, b: String?): Boolean {
        if (a.isNullOrBlank() || b.isNullOrBlank()) return false
        val ea = equivalentCodes(a)
        return equivalentCodes(b).any { it in ea } ||
            a.trim().equals(b.trim(), ignoreCase = true)
    }

    /**
     * True if the code looks like a plausible retail barcode. Unknown
     * formats (Code 128 etc.) are accepted if non-trivial, because games and
     * DVDs occasionally carry non-EAN codes; ISBNs are checksum-checked.
     */
    fun isPlausible(raw: String): Boolean {
        val s = normalise(raw)
        if (s.length < 6) return false
        return when {
            s.length == 13 && s.all { it.isDigit() } -> ean13ChecksumOk(s)
            s.length == 12 && s.all { it.isDigit() } -> isValidUpcA(s)
            // 8 digits is EAN-8 or UPC-E; either valid reading counts.
            s.length == 8 && s.all { it.isDigit() } -> isValidEan8(s) || isValidUpcE(s)
            s.length == 10 && s.take(9).all { it.isDigit() } -> isValidIsbn10(s)
            else -> true
        }
    }

    /** If this barcode is an ISBN, return it as the ISBN value, else null. */
    fun isbnFromBarcode(raw: String): String? {
        val s = normalise(raw)
        return if (isValidIsbn(s)) s else null
    }
}

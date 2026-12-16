package com.agentic.inventory.util

/** Barcode / ISBN validation and normalisation (pure, unit-tested). */
object Barcode {

    /** Strip spaces and hyphens; upper-case the ISBN-10 check character. */
    fun normalise(raw: String): String =
        raw.trim().replace(" ", "").replace("-", "").uppercase()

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
            s.length == 8 && s.all { it.isDigit() } -> isValidEan8(s)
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

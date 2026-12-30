package com.agentic.inventory

import com.agentic.inventory.util.Barcode
import com.agentic.inventory.util.Format
import java.util.Locale
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class FormatTest {

    @Test
    fun `price formats cents as currency`() {
        assertEquals("£12.99", Format.price(1299, Locale.UK))
        assertEquals("£0.05", Format.price(5, Locale.UK))
        assertEquals("$12.99", Format.price(1299, Locale.US))
        assertNull(Format.price(null, Locale.UK))
        assertEquals("—", Format.priceOrDash(null, Locale.UK))
    }

    @Test
    fun `price parsing`() {
        assertEquals(1299L, Format.parsePriceToCents("12.99"))
        assertEquals(1299L, Format.parsePriceToCents("£12.99"))
        assertEquals(1200L, Format.parsePriceToCents("12"))
        assertEquals(5L, Format.parsePriceToCents("0.05"))
        assertNull(Format.parsePriceToCents(""))
        assertNull(Format.parsePriceToCents("abc"))
        assertNull(Format.parsePriceToCents("-3"))
        // Decimal comma must not become thousands.
        assertEquals(1299L, Format.parsePriceToCents("12,99"))
        assertEquals(129999L, Format.parsePriceToCents("1,299.99"))
        assertEquals(129900L, Format.parsePriceToCents("1,299"))
        assertNull(Format.parsePriceToCents("12.999"))
        assertNull(Format.parsePriceToCents("1.2.3"))
        // European grouping and bare decimal forms.
        assertEquals(129999L, Format.parsePriceToCents("1.299,99"))
        assertEquals(99L, Format.parsePriceToCents(".99"))
        assertEquals(1200L, Format.parsePriceToCents("12."))
    }

    @Test
    fun `cents to editable round-trips`() {
        assertEquals("12.99", Format.centsToEditable(1299))
        assertEquals("", Format.centsToEditable(null))
        assertEquals(1299L, Format.parsePriceToCents(Format.centsToEditable(1299)))
    }

    @Test
    fun `dates format and pass through garbage`() {
        assertEquals("15 Dec 2026", Format.date("2026-12-15", Locale.UK))
        assertEquals("15 Dec 2026", Format.date("2026-12-15T10:30:00Z", Locale.UK))
        assertEquals("not-a-date", Format.date("not-a-date", Locale.UK))
        assertNull(Format.date(null, Locale.UK))
        assertNull(Format.date("", Locale.UK))
    }

    @Test
    fun `counts pluralise`() {
        assertEquals("1 item", Format.count(1, "item"))
        assertEquals("0 items", Format.count(0, "item"))
        assertEquals("42 items", Format.count(42, "item"))
    }
}

class BarcodeTest {

    @Test
    fun `isbn13 checksum`() {
        assertTrue(Barcode.isValidIsbn13("9780441172719")) // Dune paperback
        assertTrue(Barcode.isValidIsbn13("978-0-441-17271-9"))
        assertFalse(Barcode.isValidIsbn13("9780441172718")) // bad check digit
        assertFalse(Barcode.isValidIsbn13("1234567890128")) // not 978/979
        assertFalse(Barcode.isValidIsbn13("978044117271")) // too short
    }

    @Test
    fun `isbn10 checksum including X`() {
        assertTrue(Barcode.isValidIsbn10("0441172717"))
        assertTrue(Barcode.isValidIsbn10("0-8044-2957-X"))
        assertFalse(Barcode.isValidIsbn10("0441172718"))
        assertFalse(Barcode.isValidIsbn10("044117271X"))
    }

    @Test
    fun `upc and ean8 checksums`() {
        assertTrue(Barcode.isValidUpcA("036000291452"))
        assertFalse(Barcode.isValidUpcA("036000291453"))
        assertTrue(Barcode.isValidEan8("96385074"))
        assertFalse(Barcode.isValidEan8("96385075"))
    }

    @Test
    fun `plausibility and isbn extraction`() {
        assertTrue(Barcode.isPlausible("9780441172719"))
        assertFalse(Barcode.isPlausible("9780441172718"))
        assertFalse(Barcode.isPlausible("123"))
        assertTrue(Barcode.isPlausible("SOME-GAME-CODE-42")) // Code 128 style
        assertTrue(Barcode.isPlausible("0441172717")) // ISBN-10
        assertFalse(Barcode.isPlausible("0441172718")) // ISBN-10 bad check
        assertEquals("9780441172719", Barcode.isbnFromBarcode("978-0-441-17271-9"))
        assertNull(Barcode.isbnFromBarcode("036000291452"))
    }

    @Test
    fun `isbn 10 and 13 convert and match`() {
        assertEquals("9780441172719", Barcode.isbn10To13("0441172717"))
        assertEquals("0441172717", Barcode.isbn13To10("9780441172719"))
        assertTrue(Barcode.matches("0441172717", "978-0-441-17271-9"))
        assertTrue(Barcode.matches("9780441172719", "0441172717"))
        // 979 ISBN-13 has no ISBN-10 form.
        assertEquals(null, Barcode.isbn13To10("9791090636071"))
    }

    @Test
    fun `upc-e expands and matches upc-a`() {
        // 01234565 (UPC-E) == 012345000065 (UPC-A).
        assertTrue(Barcode.isValidUpcE("01234565"))
        assertEquals("012345000065", Barcode.upcEToUpcA("01234565"))
        assertTrue(Barcode.matches("01234565", "012345000065"))
        assertTrue(Barcode.matches("01234565", "0012345000065")) // EAN-13 form
        assertTrue(Barcode.isPlausible("01234565"))
        // Format-aware: an EAN-8 reading must not expand as UPC-E.
        assertTrue(
            "012345000065" !in Barcode.equivalentCodes("01234565", "EAN_8")
        )
        assertTrue(
            "012345000065" in Barcode.equivalentCodes("01234565", "UPC_E")
        )
    }

    @Test
    fun `upc-a matches zero-padded ean13`() {
        assertTrue(Barcode.matches("036000291452", "0036000291452"))
    }

    @Test
    fun `format-aware normalisation keeps code128 characters`() {
        assertEquals("ABC-123 x", Barcode.normaliseForFormat(" ABC-123 x ", "CODE_128"))
        assertEquals("9780441172719", Barcode.normaliseForFormat("978-0-441-17271-9", "EAN_13"))
    }

    @Test
    fun `normalise strips separators`() {
        assertEquals("9780441172719", Barcode.normalise(" 978-0-441 17271-9 "))
        assertEquals("080442957X", Barcode.normalise("0-8044-2957-x"))
    }
}

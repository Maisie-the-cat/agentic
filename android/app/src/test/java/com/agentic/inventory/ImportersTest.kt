// SPDX-License-Identifier: GPL-3.0-only
package com.agentic.inventory

import com.agentic.inventory.data.importers.ImportParsers
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.assertThrows
import org.junit.Test

class ImportersTest {

    @Test
    fun goodreadsCsvParsesQuotedFieldsAndIsbn() {
        val csv = """
            Book Id,Title,Author,Additional Authors,ISBN,ISBN13,My Rating,Exclusive Shelf,Publisher,Year Published,Binding
            123,"Dune, Part One",Frank Herbert,,0441172717,9780441172719,5,read,Ace,1990,Paperback
            124,Untitled,,,,,0,to-read,,,
        """.trimIndent()
        val items = ImportParsers.parseGoodreadsCsv(csv)
        // to-read is a wishlist, not ownership: skipped.
        assertEquals(1, items.size)
        assertEquals("Dune, Part One", items[0].title)
        assertEquals("Frank Herbert", items[0].creator)
        assertEquals("9780441172719", items[0].isbn)
        assertEquals(5, items[0].rating)
        assertEquals("goodreads:123", items[0].dedupeTag)
        assertEquals("Books", items[0].category)
    }

    @Test
    fun genericCsvNeedsTitleAndReadsColumns() {
        val csv = "title,creator,category,rating,tags\n" +
            "Kind of Blue,Miles Davis,Music,5,jazz;vinyl\n" +
            ",Nobody,Music,3,\n"
        val items = ImportParsers.parseGenericCsv(csv)
        assertEquals(1, items.size)
        assertEquals("Music", items[0].category)
        assertEquals(listOf("jazz", "vinyl"), items[0].tags)
    }

    @Test
    fun steamOwnedGamesParsesPlaytimeAndCover() {
        val json = """{"response":{"game_count":1,"games":[
            {"appid":730,"name":"Counter-Strike 2","playtime_forever":125}]}}"""
        val items = ImportParsers.parseSteamOwnedGames(json)
        assertEquals(1, items.size)
        assertEquals("steam:730", items[0].dedupeTag)
        assertEquals("Games", items[0].category)
        assertTrue(items[0].notes!!.contains("2h 5m"))
        assertTrue(items[0].coverUrl!!.contains("/730/"))
    }

    @Test
    fun steamClaimedIdValidation() {
        assertEquals(
            "76561198000000000",
            ImportParsers.steamIdFromClaimedId(
                "https://steamcommunity.com/openid/id/76561198000000000"
            ),
        )
        assertNull(ImportParsers.steamIdFromClaimedId("https://evil.example/id/76561198000000000"))
        assertTrue(ImportParsers.steamOpenIdUrl("a".repeat(64)).startsWith("https://steamcommunity.com/openid/login?"))
    }

    @Test
    fun discogsCollectionParsesRelease() {
        val json = """{"pagination":{"urls":{}},"releases":[
            {"instance_id":99,"rating":4,"basic_information":{
              "id":249504,"title":"Nevermind","year":1991,
              "artists":[{"name":"Nirvana"}],
              "formats":[{"name":"Vinyl"}],
              "identifiers":[{"type":"Barcode","value":"7 20642 44251 7"}],
              "cover_image":"https://i.discogs.com/abc.jpg"}}]}"""
        val items = ImportParsers.parseDiscogsCollection(json)
        assertEquals(1, items.size)
        assertEquals("Nirvana", items[0].creator)
        assertEquals("Music", items[0].category)
        assertEquals("720642442517", items[0].barcode)
        assertEquals("discogs:99", items[0].dedupeTag)
        assertNull(ImportParsers.discogsNextPage(json))
    }

    @Test
    fun traktCollectionParsesMoviesAndShows() {
        val movies = """[{"movie":{"title":"Alien","year":1979,
            "ids":{"trakt":1,"imdb":"tt0078748"}}}]"""
        val shows = """[{"show":{"title":"Dark","year":2017,
            "ids":{"trakt":2}}}]"""
        val items = ImportParsers.parseTraktCollection(movies, shows = false) +
            ImportParsers.parseTraktCollection(shows, shows = true)
        assertEquals(2, items.size)
        assertEquals("trakt:movie:1", items[0].dedupeTag)
        assertEquals("TV", items[1].format)
    }

    @Test
    fun csvImportIsBounded() {
        // Too many rows.
        val manyRows = "title\n" + (1..ImportParsers.MAX_CSV_ROWS + 1)
            .joinToString("\n") { "Book $it" }
        assertThrows(IllegalArgumentException::class.java) {
            ImportParsers.parseGenericCsv(manyRows)
        }
        // One giant field.
        val giantField = "title\n" + "x".repeat(
            ImportParsers.MAX_CSV_FIELD_CHARS + 1
        )
        assertThrows(IllegalArgumentException::class.java) {
            ImportParsers.parseGenericCsv(giantField)
        }
        // Too many columns.
        val wide = (1..ImportParsers.MAX_CSV_COLUMNS + 1)
            .joinToString(",") { "c$it" } + "\n" +
            (1..ImportParsers.MAX_CSV_COLUMNS + 1)
                .joinToString(",") { "v$it" }
        assertThrows(IllegalArgumentException::class.java) {
            ImportParsers.parseCsv(wide)
        }
        // Oversized file.
        assertThrows(IllegalArgumentException::class.java) {
            ImportParsers.parseCsv("x".repeat(ImportParsers.MAX_CSV_CHARS + 1))
        }
    }

    @Test
    fun csvQuoteEdges() {
        // Stray quote inside an unquoted field is literal.
        val rows = ImportParsers.parseCsv("title,note\n12\" record,ok\n")
        assertEquals(listOf("title", "note"), rows[0])
        assertEquals(listOf("12\" record", "ok"), rows[1])
        // Unterminated quoted field is an error, not a merged row.
        assertThrows(IllegalArgumentException::class.java) {
            ImportParsers.parseCsv("title\n\"never closed\nnext\n")
        }
        // Duplicate headers: first column wins.
        val dup = ImportParsers.parseGenericCsv(
            "title,title\nFirst,Second\n"
        )
        assertEquals("First", dup[0].title)
        // Checksum-invalid ISBN is dropped, not imported.
        val badIsbn = ImportParsers.parseGenericCsv(
            "title,isbn\nBook,9780441172710\n"
        )
        assertEquals(null, badIsbn[0].isbn)
    }

    @Test
    fun malformedInputIsEmptyNotCrash() {
        assertTrue(ImportParsers.parseSteamOwnedGames("not json").isEmpty())
        assertTrue(ImportParsers.parseDiscogsCollection("{}").isEmpty())
        assertTrue(ImportParsers.parseTraktCollection("{}", shows = false).isEmpty())
        assertTrue(ImportParsers.parseGoodreadsCsv("").isEmpty())
    }
}

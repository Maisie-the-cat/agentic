package com.agentic.inventory

import com.agentic.inventory.data.dto.LocationDto
import com.agentic.inventory.data.metadata.IsbnLookup
import com.agentic.inventory.data.repository.SettingsRepository
import com.agentic.inventory.viewmodels.ManageViewModel
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class IsbnLookupTest {

    @Test
    fun `open library parses`() {
        val meta = IsbnLookup.parseOpenLibrary(
            """
            {"title":"Dune","subtitle":"A Novel",
             "authors":[{"name":"Frank Herbert"}],
             "publishers":["Ace Books"],"publish_date":"August 1, 2005",
             "covers":[12345]}
            """.trimIndent()
        )
        assertEquals("Dune: A Novel", meta?.title)
        assertEquals("Frank Herbert", meta?.author)
        assertEquals("Ace Books", meta?.publisher)
        assertEquals("2005", meta?.year)
        assertEquals("https://covers.openlibrary.org/b/id/12345-L.jpg", meta?.coverUrl)
        assertEquals("Open Library", meta?.source)
    }

    @Test
    fun `open library author keys are not shown as names`() {
        val meta = IsbnLookup.parseOpenLibrary(
            """{"title":"Dune","authors":[{"key":"/authors/OL1A"}]}"""
        )
        assertEquals("Dune", meta?.title)
        assertNull(meta?.author)
    }

    @Test
    fun `google books parses and upgrades cover to https`() {
        val meta = IsbnLookup.parseGoogleBooks(
            """
            {"items":[{"volumeInfo":{"title":"Dune",
              "authors":["Frank Herbert"],"publisher":"Ace",
              "publishedDate":"2005-08-01",
              "imageLinks":{"thumbnail":"http://books.google.com/cover.jpg"}}}]}
            """.trimIndent()
        )
        assertEquals("Dune", meta?.title)
        assertEquals("Frank Herbert", meta?.author)
        assertEquals("2005", meta?.year)
        assertEquals("https://books.google.com/cover.jpg", meta?.coverUrl)
    }

    @Test
    fun `cover url allowlist rejects lan file and http`() {
        assertTrue(IsbnLookup.isAllowedCoverUrl("https://covers.openlibrary.org/b/id/1-L.jpg"))
        assertTrue(IsbnLookup.isAllowedCoverUrl("https://books.google.com/cover.jpg"))
        assertEquals(false, IsbnLookup.isAllowedCoverUrl("http://covers.openlibrary.org/x.jpg"))
        assertEquals(false, IsbnLookup.isAllowedCoverUrl("https://${testIp(192,168,1,10)}/x.jpg"))
        assertEquals(false, IsbnLookup.isAllowedCoverUrl("https://${testIp(169,254,169,254)}/latest/meta-data"))
        assertEquals(false, IsbnLookup.isAllowedCoverUrl("file:///etc/passwd"))
        assertEquals(false, IsbnLookup.isAllowedCoverUrl("https://covers.openlibrary.org.evil.example/x.jpg"))
        assertEquals(false, IsbnLookup.isAllowedMetadataUrl("https://evil.example/isbn.json"))
    }

    @Test
    fun `google books drops non-allowlisted cover`() {
        val meta = IsbnLookup.parseGoogleBooks(
            """{"items":[{"volumeInfo":{"title":"Dune",
              "imageLinks":{"thumbnail":"https://${testIp(192,168,1,5)}/cover.jpg"}}}]}"""
        )
        assertEquals("Dune", meta?.title)
        assertNull(meta?.coverUrl)
    }

    @Test
    fun `garbage parses to null`() {
        assertNull(IsbnLookup.parseOpenLibrary("not json"))
        assertNull(IsbnLookup.parseOpenLibrary("""{"error":"notfound"}"""))
        assertNull(IsbnLookup.parseGoogleBooks("""{"totalItems":0}"""))
    }
}

class LocationHierarchyTest {

    private val locations = listOf(
        LocationDto(1, "House"),
        LocationDto(2, "Living room", parentId = 1),
        LocationDto(3, "Shelf A", parentId = 2),
        LocationDto(4, "Attic"),
    )

    @Test
    fun `descendants and allowed parents prevent cycles`() {
        assertEquals(setOf(2L, 3L), ManageViewModel.descendantIds(1, locations))
        // House cannot move inside itself or its descendants.
        assertEquals(
            listOf(4L),
            ManageViewModel.allowedParents(1, locations).map { it.id },
        )
        // Shelf A can go anywhere except itself.
        assertEquals(
            listOf(1L, 2L, 4L),
            ManageViewModel.allowedParents(3, locations).map { it.id },
        )
        // New location: anywhere.
        assertEquals(4, ManageViewModel.allowedParents(null, locations).size)
    }

    @Test
    fun `path shows hierarchy and survives a cycle in bad data`() {
        assertEquals(
            "House / Living room / Shelf A",
            ManageViewModel.locationPath(locations[2], locations),
        )
        val cyclic = listOf(
            LocationDto(1, "A", parentId = 2),
            LocationDto(2, "B", parentId = 1),
        )
        assertTrue(ManageViewModel.locationPath(cyclic[0], cyclic).isNotEmpty())
    }

    @Test
    fun `cover photo prefs parse`() {
        assertEquals(
            mapOf(1L to 7L, 2L to 9L),
            SettingsRepository.parseCoverPhotos("1:7,2:9"),
        )
        assertEquals(emptyMap<Long, Long>(), SettingsRepository.parseCoverPhotos(null))
        assertEquals(
            mapOf(1L to 7L),
            SettingsRepository.parseCoverPhotos("junk,1:7,x:y"),
        )
    }
}

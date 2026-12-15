package com.agentic.inventory

import com.agentic.inventory.data.api.normaliseBaseUrl
import com.agentic.inventory.data.api.photoUrl
import com.agentic.inventory.data.dto.ApiJson
import com.agentic.inventory.data.dto.ErrorEnvelopeDto
import com.agentic.inventory.data.dto.ItemDto
import com.agentic.inventory.data.dto.ItemListDto
import com.agentic.inventory.data.dto.ItemUpsertDto
import com.agentic.inventory.data.dto.StatsDto
import com.agentic.inventory.data.repository.InventoryRepository
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class DtoTest {

    @Test
    fun `item parses full contract payload`() {
        val json = """
        {
          "id": 7, "title": "Dune", "creator": "Frank Herbert",
          "category_id": 1, "category_name": "Books",
          "format": "Paperback", "platform": null, "condition": "Good",
          "location_id": 3, "location_name": "Living room shelf",
          "barcode": "9780441172719", "isbn": "9780441172719",
          "purchase_price_cents": 899, "purchase_date": "2024-03-01",
          "purchase_source": "Charity shop", "notes": "Spine creased",
          "rating": 5, "tags": ["sci-fi", "classic"], "photo_ids": [11, 12],
          "active_loan": {"id": 2, "item_id": 7, "borrower": "Alex",
                          "loaned_at": "2026-12-01", "due_at": "2026-12-20",
                          "returned_at": null, "notes": null},
          "created_at": "2024-03-01T10:00:00Z", "updated_at": "2024-03-02T10:00:00Z",
          "some_future_field": {"ignored": true}
        }
        """.trimIndent()
        val item = ApiJson.decodeFromString<ItemDto>(json)
        assertEquals(7L, item.id)
        assertEquals("Dune", item.title)
        assertEquals(1L, item.categoryId)
        assertEquals("Books", item.categoryName)
        assertEquals(899L, item.purchasePriceCents)
        assertEquals(listOf("sci-fi", "classic"), item.tags)
        assertEquals(listOf(11L, 12L), item.photoIds)
        assertEquals("Alex", item.activeLoan?.borrower)
    }

    @Test
    fun `item tolerates missing optional fields`() {
        val item = ApiJson.decodeFromString<ItemDto>("""{"id":1,"title":"Untitled"}""")
        assertNull(item.creator)
        assertTrue(item.tags.isEmpty())
        assertTrue(item.photoIds.isEmpty())
        assertNull(item.activeLoan)
    }

    @Test
    fun `item list envelope parses`() {
        val list = ApiJson.decodeFromString<ItemListDto>(
            """{"items":[{"id":1,"title":"A"}],"total":42}"""
        )
        assertEquals(1, list.items.size)
        assertEquals(42L, list.total)
    }

    @Test
    fun `upsert omits nulls and uses snake_case`() {
        val encoded = ApiJson.encodeToString(
            ItemUpsertDto(title = "Dune", categoryId = 1, purchasePriceCents = 899)
        )
        assertTrue(encoded.contains("\"category_id\":1"))
        assertTrue(encoded.contains("\"purchase_price_cents\":899"))
        assertTrue(!encoded.contains("creator"))
    }

    @Test
    fun `stats parses`() {
        val stats = ApiJson.decodeFromString<StatsDto>(
            """{"total_items":10,"by_category":[{"name":"Books","count":6}],
                "by_location":[{"name":"Shelf","count":10}],
                "total_value_cents":12345,"active_loans":2}"""
        )
        assertEquals(10L, stats.totalItems)
        assertEquals("Books", stats.byCategory[0].name)
        assertEquals(12345L, stats.totalValueCents)
        assertEquals(2L, stats.activeLoans)
    }

    @Test
    fun `error envelope parses`() {
        val err = ApiJson.decodeFromString<ErrorEnvelopeDto>(
            """{"error":{"code":"unauthorized","message":"Bad token"}}"""
        )
        assertEquals("unauthorized", err.error?.code)
        assertEquals("Bad token", err.error?.message)
    }

    @Test
    fun `tags parse both shapes`() {
        val objects = Json.parseToJsonElement(
            """[{"name":"sci-fi","count":3},{"name":"classic","count":1}]"""
        )
        assertEquals(2, InventoryRepository.parseTags(objects).size)
        assertEquals(3L, InventoryRepository.parseTags(objects)[0].count)

        val strings = Json.parseToJsonElement("""["sci-fi","classic"]""")
        assertEquals(listOf("sci-fi", "classic"),
            InventoryRepository.parseTags(strings).map { it.name })
    }

    @Test
    fun `base url normalisation`() {
        assertEquals("http://192.168.1.10:8471/api/v1/",
            normaliseBaseUrl("192.168.1.10:8471"))
        assertEquals("http://192.168.1.10:8471/api/v1/",
            normaliseBaseUrl("http://192.168.1.10:8471/"))
        assertEquals("https://inv.example.com/api/v1/",
            normaliseBaseUrl("https://inv.example.com/api/v1"))
        assertNull(normaliseBaseUrl(""))
        assertNull(normaliseBaseUrl("   "))
        assertEquals("http://192.168.1.10:8471/api/v1/photos/5",
            photoUrl("192.168.1.10:8471", 5))
    }
}

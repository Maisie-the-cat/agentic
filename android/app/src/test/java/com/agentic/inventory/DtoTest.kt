package com.agentic.inventory

import com.agentic.inventory.data.api.normaliseBaseUrl
import com.agentic.inventory.data.api.photoUrl
import com.agentic.inventory.data.dto.ApiJson
import com.agentic.inventory.data.dto.ErrorEnvelopeDto
import com.agentic.inventory.data.dto.ItemDto
import com.agentic.inventory.data.dto.ItemListDto
import com.agentic.inventory.data.dto.HealthDto
import com.agentic.inventory.data.dto.ItemUpsertDto
import com.agentic.inventory.data.dto.LoanCreateDto
import com.agentic.inventory.data.dto.StatsDto
import kotlinx.serialization.encodeToString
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
    fun `strict json bodies carry no unknown fields`() {
        // Server rejects unknown fields: item PUT must not send id,
        // loan create must not send item_id.
        val item = ApiJson.encodeToString(ItemUpsertDto(title = "Dune"))
        assertTrue(!item.contains("\"id\""))
        val loan = ApiJson.encodeToString(LoanCreateDto(borrower = "Alex"))
        assertTrue(!loan.contains("item_id"))
        assertTrue(loan.contains("\"borrower\":\"Alex\""))
    }

    @Test
    fun `health parses without version`() {
        val health = ApiJson.decodeFromString<HealthDto>("""{"status":"ok"}""")
        assertEquals("ok", health.status)
        assertNull(health.version)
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
    fun `tags parse contract shape`() {
        val tags = ApiJson.decodeFromString<List<com.agentic.inventory.data.dto.TagDto>>(
            """[{"id":1,"name":"sci-fi","count":3},{"id":2,"name":"classic","count":1}]"""
        )
        assertEquals(2, tags.size)
        assertEquals(1L, tags[0].id)
        assertEquals(3L, tags[0].count)
    }

    @Test
    fun `stats parse null bucket id`() {
        val stats = ApiJson.decodeFromString<StatsDto>(
            """{"total_items":2,"by_category":[{"id":null,"name":"Uncategorised","count":2}],
                "by_location":[],"total_value_cents":0,"active_loans":0}"""
        )
        assertNull(stats.byCategory[0].id)
        assertEquals("Uncategorised", stats.byCategory[0].name)
    }

    @Test
    fun `base url normalisation`() {
        assertEquals("http://${testIp(192,168,1,10)}:8471/api/v1/",
            normaliseBaseUrl("${testIp(192,168,1,10)}:8471"))
        // Bare IP/host: default server port assumed.
        assertEquals("http://${testIp(192,168,1,10)}:8471/api/v1/",
            normaliseBaseUrl(testIp(192,168,1,10)))
        assertEquals("http://nas.local:8471/api/v1/",
            normaliseBaseUrl("nas.local"))
        // https without a port stays 443 (TLS proxy), explicit
        // ports are never rewritten.
        assertEquals("https://inv.example.com/api/v1/",
            normaliseBaseUrl("https://inv.example.com"))
        assertEquals("http://${testIp(192,168,1,10)}:9000/api/v1/",
            normaliseBaseUrl("${testIp(192,168,1,10)}:9000"))
        assertEquals("http://${testIp(192,168,1,10)}:8471/api/v1/",
            normaliseBaseUrl("http://${testIp(192,168,1,10)}:8471/"))
        assertEquals("https://inv.example.com/api/v1/",
            normaliseBaseUrl("https://inv.example.com/api/v1"))
        assertNull(normaliseBaseUrl(""))
        assertNull(normaliseBaseUrl("   "))
        assertEquals("http://${testIp(192,168,1,10)}:8471/api/v1/photos/5",
            photoUrl("${testIp(192,168,1,10)}:8471", 5))
        // Rejected: credentials, other paths, query, nonsense.
        assertNull(normaliseBaseUrl("http://user:pass@${testIp(192,168,1,10)}:8471"))
        assertNull(normaliseBaseUrl("http://${testIp(192,168,1,10)}:8471/some/path"))
        assertNull(normaliseBaseUrl("http://${testIp(192,168,1,10)}:8471/?x=1"))
        assertNull(normaliseBaseUrl("ftp://${testIp(192,168,1,10)}"))
        assertNull(normaliseBaseUrl("http://example.com:8471"))
        assertNull(normaliseBaseUrl("http://fda.example.com:8471"))
        assertEquals("https://example.com/api/v1/", normaliseBaseUrl("example.com"))
        assertNull(normaliseBaseUrl("not a url"))
        assertEquals("https://inv.example.com/api/v1/",
            normaliseBaseUrl("https://inv.example.com/api/v1/"))
    }

    @Test
    fun `always-present name fields parse empty and default empty`() {
        // Contract: category_name/location_name/item_title are always
        // present, "" when unset -- never null/missing.
        val item = ApiJson.decodeFromString<ItemDto>(
            """{"id":1,"title":"A","category_id":null,"category_name":"",
                "location_id":null,"location_name":""}"""
        )
        assertEquals("", item.categoryName)
        assertEquals("", item.locationName)
        val loan = ApiJson.decodeFromString<com.agentic.inventory.data.dto.LoanDto>(
            """{"id":1,"item_id":1,"item_title":"Dune","borrower":"Alex"}"""
        )
        assertEquals("Dune", loan.itemTitle)
        // Defensive: absent still defaults to "" rather than crashing.
        val bare = ApiJson.decodeFromString<ItemDto>("""{"id":2,"title":"B"}""")
        assertEquals("", bare.categoryName)
        assertEquals("", bare.locationName)
    }

    @Test
    fun `export tags carry count`() {
        // Export document tags include count (import recomputes it);
        // the DTO must round-trip it, not drop it.
        val tag = ApiJson.decodeFromString<com.agentic.inventory.data.dto.TagDto>(
            """{"id":4,"name":"sci-fi","count":7}"""
        )
        assertEquals(7L, tag.count)
    }
}

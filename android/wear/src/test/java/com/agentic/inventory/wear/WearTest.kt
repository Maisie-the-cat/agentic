package com.agentic.inventory.wear

import com.agentic.inventory.wear.data.ItemListDto
import com.agentic.inventory.wear.data.LoanDto
import com.agentic.inventory.wear.data.StatsDto
import com.agentic.inventory.wear.data.WearApi
import com.agentic.inventory.wear.data.WearApiException
import com.agentic.inventory.wear.data.WearJson
import com.agentic.inventory.wear.data.WearTokenCrypto
import com.agentic.inventory.wear.data.normaliseWearBaseUrl
import com.agentic.inventory.wear.data.WearSettings
import org.junit.Assert.assertFalse
import java.io.ByteArrayInputStream
import java.time.LocalDate
import javax.crypto.KeyGenerator
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test

class WearUrlTest {

    @Test
    fun `bare host gets http and default port`() {
        val ip = listOf(192, 168, 1, 10).joinToString(".")
        assertEquals("http://$ip:8471/api/v1/", normaliseWearBaseUrl(ip))
        assertEquals(
            "http://$ip:8471/api/v1/",
            normaliseWearBaseUrl("http://$ip:8471/"),
        )
        assertEquals(
            "http://myserver.local:9000/api/v1/",
            normaliseWearBaseUrl("myserver.local:9000"),
        )
    }

    @Test
    fun `https keeps implicit port and api root is accepted`() {
        assertEquals(
            "https://inventory.example.com/api/v1/",
            normaliseWearBaseUrl("https://inventory.example.com"),
        )
        assertEquals(
            "https://inventory.example.com:8443/api/v1/",
            normaliseWearBaseUrl("https://inventory.example.com:8443/api/v1"),
        )
    }

    @Test
    fun `ipv6 host is bracketed`() {
        assertEquals(
            "http://[::1]:8471/api/v1/",
            normaliseWearBaseUrl("http://[::1]:8471"),
        )
    }

    @Test
    fun `plain http is local only and bare public host defaults to https`() {
        assertNull(normaliseWearBaseUrl("http://inventory.example.com:8471"))
        assertNull(normaliseWearBaseUrl("http://fda.example.com:8471"))
        assertNull(normaliseWearBaseUrl("http://fe80.example.com:8471"))
        assertEquals("http://[fd00::1]:8471/api/v1/", normaliseWearBaseUrl("http://[fd00::1]:8471"))
        assertEquals(
            "https://inventory.example.com/api/v1/",
            normaliseWearBaseUrl("inventory.example.com"),
        )
        assertEquals(
            "http://myserver.local:8471/api/v1/",
            normaliseWearBaseUrl("myserver.local"),
        )
        // Tailscale CGNAT + MagicDNS names are local; leading-zero
        // quads are not (other parsers read them as octal).
        assertEquals("http://100.64.1.2:8471/api/v1/", normaliseWearBaseUrl("100.64.1.2"))
        assertEquals("http://host.ts.net:8471/api/v1/", normaliseWearBaseUrl("host.ts.net"))
        assertNull(normaliseWearBaseUrl("http://010.0.0.1:8471"))
    }

    @Test
    fun `rejects credentials query fragment paths and garbage`() {
        assertNull(normaliseWearBaseUrl(""))
        assertNull(normaliseWearBaseUrl("  "))
        assertNull(normaliseWearBaseUrl("http://user:pass@host:8471"))
        assertNull(normaliseWearBaseUrl("http://host:8471/?x=1"))
        assertNull(normaliseWearBaseUrl("http://host:8471/#frag"))
        assertNull(normaliseWearBaseUrl("http://host:8471/other"))
        assertNull(normaliseWearBaseUrl("ftp://host"))
        assertNull(normaliseWearBaseUrl("not a host"))
        assertNull(normaliseWearBaseUrl("http://host:99999"))
    }
}

class WearDtoTest {

    @Test
    fun `item list parses contract payload and ignores unknown fields`() {
        val list = WearJson.decodeFromString<ItemListDto>(
            """
            {"items":[{"id":7,"title":"Dune","creator":"Frank Herbert",
              "category_name":"Books","location_name":"Shelf",
              "tags":["sci-fi"],"photo_ids":[1],
              "active_loan":{"id":2,"item_id":7,"borrower":"Alex",
                "due_at":"2026-12-20","item_title":"Dune"},
              "future_field":true}],"total":42}
            """.trimIndent()
        )
        assertEquals(42L, list.total)
        assertEquals("Dune", list.items[0].title)
        assertEquals("Alex", list.items[0].activeLoan?.borrower)
    }

    @Test
    fun `stats defaults when fields missing`() {
        val stats = WearJson.decodeFromString<StatsDto>("{}")
        assertEquals(0L, stats.totalItems)
        assertTrue(stats.byCategory.isEmpty())
    }

    @Test
    fun `bounded reader refuses oversized bodies`() {
        val big = ByteArrayInputStream(ByteArray(2048) { 'x'.code.toByte() })
        assertThrows(WearApiException::class.java) {
            WearApi.readBounded(big, 1024)
        }
        assertEquals(
            "ok",
            WearApi.readBounded(ByteArrayInputStream("ok".toByteArray()), 1024),
        )
    }

    @Test
    fun `token crypto round-trips`() {
        val key = KeyGenerator.getInstance("AES").apply { init(256) }.generateKey()
        val payload = WearTokenCrypto.encrypt(key, "secret-token")
        assertEquals("secret-token", WearTokenCrypto.decrypt(key, payload))
    }
}

class WearLogicTest {

    private val today: LocalDate = LocalDate.of(2026, 12, 30)

    private fun loan(
        id: Long,
        due: String?,
        returned: String? = null,
        title: String = "Item $id",
    ) = LoanDto(
        id = id, itemId = id, borrower = "Alex",
        dueAt = due, returnedAt = returned, itemTitle = title,
    )

    @Test
    fun `due labels cover overdue today tomorrow future and none`() {
        assertEquals("Overdue by 2d", dueLabel(loan(1, "2026-12-28"), today))
        assertEquals("Overdue by 1d", dueLabel(loan(1, "2026-12-29"), today))
        assertEquals("Due today", dueLabel(loan(1, "2026-12-30"), today))
        assertEquals("Due tomorrow", dueLabel(loan(1, "2026-12-31"), today))
        assertEquals("Due in 5d", dueLabel(loan(1, "2027-01-04"), today))
        assertEquals("", dueLabel(loan(1, null), today))
        assertEquals("", dueLabel(loan(1, "not-a-date"), today))
        // RFC 3339 due dates use their date part.
        assertEquals(
            "Due today",
            dueLabel(loan(1, "2026-12-30T23:59:00Z"), today),
        )
    }

    @Test
    fun `loans due soon includes overdue and 3 day window only`() {
        val loans = listOf(
            loan(1, "2026-12-01"),                 // overdue
            loan(2, "2027-01-02"),                 // within 3 days
            loan(3, "2027-01-03"),                 // 4 days: no
            loan(4, null),                         // no due date: no
            loan(5, "2026-12-30", returned = "2026-12-29"), // returned: no
        )
        assertEquals(
            listOf(1L, 2L),
            loansDueSoon(loans, today).map { it.id },
        )
    }

    @Test
    fun `snapshot picks next due and counts overdue`() {
        val stats = StatsDto(totalItems = 10, activeLoans = 2, totalValueCents = 12345)
        val loans = listOf(
            loan(2, "2027-01-10", title = "Later"),
            loan(1, "2026-12-28", title = "Dune"),
            loan(3, null, title = "No date"),
        )
        val snapshot = snapshotFrom(stats, loans, today, nowMillis = 99)
        assertTrue(snapshot.configured)
        assertEquals(10L, snapshot.totalItems)
        // Loan list (3 active) wins over a smaller server count.
        assertEquals(3L, snapshot.activeLoans)
        assertEquals(1, snapshot.overdueCount)
        assertEquals("Dune", snapshot.nextDueTitle)
        assertEquals("2026-12-28", snapshot.nextDueDate)
        assertEquals("3 out · 1 overdue", snapshot.complicationShortText())
        assertTrue(snapshot.complicationLongText(today).contains("overdue"))
    }

    @Test
    fun `unconfigured and empty snapshots read sensibly`() {
        assertEquals("Set up", GlanceSnapshot().complicationShortText())
        val empty = snapshotFrom(StatsDto(totalItems = 5), emptyList(), today, 0)
        assertEquals("Nothing out", empty.complicationShortText())
        assertTrue(empty.complicationLongText(today).contains("nothing on loan"))
    }

    @Test
    fun `glance display never shows previous identity or unknown counts`() {
        val stored = snapshotFrom(
            StatsDto(totalItems = 10, activeLoans = 3),
            listOf(loan(1, "2026-12-28", title = "Dune")),
            today, nowMillis = 99,
        )
        // Configured with its own snapshot: shown as-is.
        assertEquals(stored, displaySnapshot(stored, settingsConfigured = true))
        // Unconfigured (incl. corruption / key loss emptying the
        // settings): set-up, never the stored numbers/title.
        val unconfigured = displaySnapshot(stored, settingsConfigured = false)
        assertFalse(unconfigured.configured)
        assertEquals("Set up", unconfigured.complicationShortText())
        assertEquals("", unconfigured.nextDueTitle)
        // Configured but no snapshot for this identity yet:
        // awaiting refresh, not "Set up" and not "Nothing out".
        val awaiting = displaySnapshot(
            GlanceSnapshot(), settingsConfigured = true,
        )
        assertTrue(awaiting.awaitingRefresh)
        assertEquals("Refresh", awaiting.complicationShortText())
        assertTrue(
            awaiting.complicationLongText(today).contains("refresh")
        )
    }

    @Test
    fun `snapshot identity matching is strict`() {
        assertTrue(snapshotIdentityMatches("abc", "abc"))
        assertTrue(snapshotIdentityMatches("", null))
        assertFalse(snapshotIdentityMatches("abc", "def"))
        assertFalse(snapshotIdentityMatches("abc", null))
        assertFalse(snapshotIdentityMatches("", "abc"))
        // Pre-identity snapshot: owner unknown, matches nothing.
        assertFalse(snapshotIdentityMatches(null, "abc"))
        assertFalse(snapshotIdentityMatches(null, null))
        // Saving: fresh fetch may adopt a missing pin; an
        // unconfigured or previous-server fetch never stores.
        assertTrue(canSaveSnapshot(null, "abc"))
        assertTrue(canSaveSnapshot("abc", "abc"))
        assertFalse(canSaveSnapshot("abc", "def"))
        assertFalse(canSaveSnapshot("", "abc"))
        assertFalse(canSaveSnapshot(null, null))
        assertFalse(canSaveSnapshot("abc", null))
    }

    @Test
    fun `phone settings must be fresh and not a replay`() {
        val now = 1_000_000_000L
        assertTrue(isFreshPhoneSettings(now - 60_000, now, 0))
        // Stale send (e.g. leftover DataItem) is rejected.
        assertFalse(isFreshPhoneSettings(now - 16 * 60_000, now, 0))
        // Replay of an already-applied send is rejected.
        assertFalse(isFreshPhoneSettings(now - 60_000, now, now - 60_000))
        assertFalse(isFreshPhoneSettings(now - 120_000, now, now - 60_000))
        // Small clock skew is tolerated; far-future is not.
        assertTrue(isFreshPhoneSettings(now + 60_000, now, 0))
        assertFalse(isFreshPhoneSettings(now + 60 * 60_000, now, 0))
        assertFalse(isFreshPhoneSettings(0, now, 0))
    }

    @Test
    fun `only transient wear errors are retryable`() {
        assertTrue(isRetryableWearError(null, isNetworkFailure = true))
        assertTrue(isRetryableWearError(429, isNetworkFailure = false))
        assertTrue(isRetryableWearError(500, isNetworkFailure = false))
        assertTrue(isRetryableWearError(503, isNetworkFailure = false))
        assertFalse(isRetryableWearError(401, isNetworkFailure = false))
        assertFalse(isRetryableWearError(403, isNetworkFailure = false))
        assertFalse(isRetryableWearError(404, isNetworkFailure = false))
        assertFalse(isRetryableWearError(302, isNetworkFailure = false))
        assertFalse(isRetryableWearError(null, isNetworkFailure = false))
    }

    @Test
    fun `wear identity changes with server or token`() {
        val a = WearSettings("http://192.168.1.10:8471", "token-a") // NOSONAR test fixture: IP classification under test
        val same = WearSettings("192.168.1.10", "token-a") // NOSONAR test fixture: IP classification under test
        val otherToken = WearSettings("http://192.168.1.10:8471", "token-b") // NOSONAR test fixture: IP classification under test
        val otherServer = WearSettings("http://192.168.1.11:8471", "token-a") // NOSONAR test fixture: IP classification under test
        assertEquals(a.identityHash(), same.identityHash())
        assertTrue(a.identityHash() != otherToken.identityHash())
        assertTrue(a.identityHash() != otherServer.identityHash())
        assertNull(WearSettings("", "").identityHash())
    }

    @Test
    fun `reminder signature is stable per day and set`() {
        val loans = listOf(loan(1, "2026-12-30"), loan(2, "2026-12-31"))
        assertEquals(
            reminderSignature(loans, today),
            reminderSignature(loans, today),
        )
        assertTrue(
            reminderSignature(loans, today) !=
                reminderSignature(loans, today.plusDays(1))
        )
    }
}

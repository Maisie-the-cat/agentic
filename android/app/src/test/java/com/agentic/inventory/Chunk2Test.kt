package com.agentic.inventory

import com.agentic.inventory.data.db.WishlistEntity
import com.agentic.inventory.data.dto.ApiJson
import com.agentic.inventory.data.dto.ItemDto
import com.agentic.inventory.data.dto.LoanDto
import com.agentic.inventory.data.dto.StatsDto
import com.agentic.inventory.data.dto.SyncResponseDto
import com.agentic.inventory.data.repository.InventoryRepository
import com.agentic.inventory.util.DuplicateReason
import com.agentic.inventory.util.Duplicates
import com.agentic.inventory.util.LoanDue
import com.agentic.inventory.util.LoanDueState
import com.agentic.inventory.util.reminderPlan
import com.agentic.inventory.viewmodels.BatchScanState
import com.agentic.inventory.data.repository.Outcome
import java.time.LocalDate
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class Chunk2Test {

    private fun item(
        id: Long,
        title: String = "Dune",
        creator: String? = "Frank Herbert",
        barcode: String? = null,
        isbn: String? = null,
    ) = ItemDto(id = id, title = title, creator = creator, barcode = barcode, isbn = isbn)

    @Test
    fun duplicatesByEquivalentIsbn() {
        // ISBN-10 and its ISBN-13 form are the same book.
        val groups = Duplicates.find(
            listOf(
                item(1, isbn = "0-441-17271-7"),
                item(2, isbn = "9780441172719"),
                item(3, title = "Other", creator = "Someone"),
            )
        )
        assertEquals(1, groups.size)
        assertEquals(DuplicateReason.SAME_CODE, groups[0].reason)
        assertEquals(setOf(1L, 2L), groups[0].items.map { it.id }.toSet())
    }

    @Test
    fun duplicatesByTitleAndCreatorOnly() {
        val groups = Duplicates.find(
            listOf(
                item(1, title = "The Dune", creator = "Frank Herbert"),
                item(2, title = "dune", creator = "frank herbert"),
                // Same title, different creator: not a duplicate group.
                item(3, title = "Dune", creator = "Brian Herbert"),
                // No creator: title alone never groups.
                item(4, title = "Dune", creator = null),
                item(5, title = "Dune", creator = null),
            )
        )
        assertEquals(1, groups.size)
        assertEquals(setOf(1L, 2L), groups[0].items.map { it.id }.toSet())
    }

    @Test
    fun mergeBodyFillsBlanksUnionsTagsKeepsNotes() {
        val keeper = item(1).copy(tags = listOf("sci-fi"), notes = "First note")
        val dupe = item(2).copy(
            format = "Paperback", rating = 5,
            tags = listOf("Sci-Fi", "classic"), notes = "Second note",
            locationId = 7,
        )
        val body = Duplicates.mergedBody(keeper, listOf(dupe))
        assertEquals("Paperback", body.format)
        assertEquals(5, body.rating)
        assertEquals(7L, body.locationId)
        assertEquals(listOf("sci-fi", "classic"), body.tags)
        assertTrue(body.notes!!.contains("First note"))
        assertTrue(body.notes!!.contains("Second note"))
    }

    @Test
    fun mergeRefusedWithPhotosOrLoan() {
        val keeper = item(1)
        assertNotNull(
            Duplicates.mergeBlocker(keeper, listOf(item(2).copy(photoIds = listOf(9))))
        )
        assertNotNull(
            Duplicates.mergeBlocker(
                keeper,
                listOf(
                    item(2).copy(
                        activeLoan = LoanDto(1, 2, "Alex", dueAt = "2026-12-31")
                    )
                ),
            )
        )
        assertNull(Duplicates.mergeBlocker(keeper, listOf(item(2))))
    }

    @Test
    fun loanDueStates() {
        val today = LocalDate.of(2026, 12, 30)
        fun loan(due: String?) = LoanDto(1, 1, "Alex", dueAt = due)
        assertEquals(LoanDueState.OVERDUE, LoanDue.state(loan("2026-12-29"), today))
        assertEquals(LoanDueState.DUE_TODAY, LoanDue.state(loan("2026-12-30"), today))
        assertEquals(LoanDueState.DUE_SOON, LoanDue.state(loan("2027-01-02"), today))
        assertEquals(LoanDueState.OK, LoanDue.state(loan("2027-02-01"), today))
        assertEquals(LoanDueState.NO_DUE_DATE, LoanDue.state(loan(null), today))
        assertEquals("1 day overdue", LoanDue.describe(loan("2026-12-29"), today))
        assertEquals("Due tomorrow", LoanDue.describe(loan("2026-12-31"), today))
    }

    @Test
    fun reminderPlanFutureCatchUpAndNotified() {
        val zone = java.time.ZoneId.of("Europe/London")
        fun loan(due: String?) = LoanDto(1, 1, "Alex", dueAt = due)
        // Both slots in the future.
        val early = java.time.ZonedDateTime.of(2026, 12, 20, 12, 0, 0, 0, zone)
        assertEquals(
            listOf(0, 1),
            reminderPlan(loan("2026-12-30"), early, emptySet()).map { it.slot },
        )
        // Due-soon slot passed, due date ahead: one catch-up + slot 1.
        val late = java.time.ZonedDateTime.of(2026, 12, 29, 12, 0, 0, 0, zone)
        val plan = reminderPlan(loan("2026-12-30"), late, emptySet())
        assertEquals(listOf(0, 1), plan.map { it.slot })
        assertEquals(
            late.toInstant().toEpochMilli() + 60_000L,
            plan[0].fireAtMillis,
        )
        // Already notified catch-up is not re-armed.
        val notified = setOf(plan[0].key)
        assertEquals(
            listOf(1),
            reminderPlan(loan("2026-12-30"), late, notified).map { it.slot },
        )
        // Long overdue: exactly one catch-up (the due-date slot).
        val overdue = reminderPlan(loan("2026-12-01"), late, emptySet())
        assertEquals(listOf(1), overdue.map { it.slot })
        // Returned / no due date: nothing.
        assertTrue(
            reminderPlan(
                loan("2026-12-30").copy(returnedAt = "2026-12-29"),
                late, emptySet(),
            ).isEmpty()
        )
        assertTrue(reminderPlan(loan(null), late, emptySet()).isEmpty())
    }

    @Test
    fun wishlistAtTarget() {
        assertTrue(
            WishlistEntity(
                title = "X", targetPriceCents = 1000, currentPriceCents = 999,
            ).atTarget
        )
        assertFalse(
            WishlistEntity(
                title = "X", targetPriceCents = 1000, currentPriceCents = 1001,
            ).atTarget
        )
        assertFalse(WishlistEntity(title = "X", targetPriceCents = 1000).atTarget)
    }

    @Test
    fun batchScanDedupesEquivalentCodes() {
        val batch = BatchScanState()
        assertTrue(batch.add("0-441-17271-7", null))
        // Same book as ISBN-13: not a second entry.
        assertFalse(batch.add("9780441172719", "EAN_13"))
        assertTrue(batch.add("9780000000002", "EAN_13"))
        batch.resolve("0441172717", Outcome.Ok(item(1)))
        val first = batch.entries.value.first()
        assertTrue(first.checked)
        assertEquals(1L, first.existing?.id)
        batch.remove(first.code)
        assertEquals(1, batch.entries.value.size)
    }

    @Test
    fun extendedStatsDecode() {
        val json = """
            {"total_items":3,"by_category":[],"by_location":[],
             "total_value_cents":3000,"active_loans":1,
             "by_tag":[{"name":"sci-fi","count":2}],
             "ratings":{"rated":2,"unrated":1,"average":4.5,
                        "distribution":[{"rating":5,"count":1}]},
             "value":{"priced_items":2,"unpriced_items":1,
                      "min_cents":500,"max_cents":2500,
                      "average_cents":1500.0},
             "completeness":{"without_photo":1,"photos":4,
                             "duplicate_barcode_groups":1,
                             "duplicate_barcode_items":2},
             "loans":{"active":1,"overdue":1,"due_next_7_days":0,
                      "returned":3,"average_loan_days":12.0},
             "added":{"last_30_days":1,"last_90_days":2,"last_365_days":3}}
        """.trimIndent()
        val stats = ApiJson.decodeFromString<StatsDto>(json)
        assertEquals(2L, stats.byTag[0].count)
        assertEquals(4.5, stats.ratings.average!!, 0.001)
        assertEquals(1L, stats.completeness.duplicateBarcodeGroups)
        assertEquals(1L, stats.loans.overdue)
        // Older server shape still decodes with defaults.
        val old = ApiJson.decodeFromString<StatsDto>(
            """{"total_items":1,"total_value_cents":0,"active_loans":0}"""
        )
        assertEquals(1L, old.totalItems)
        assertTrue(old.byTag.isEmpty())
    }

    @Test
    fun syncResponseDecode() {
        val json = """
            {"mode":"delta","reset_required":false,"cursor":"djE6MQ",
             "next_cursor":"djE6Mg","has_more":false,
             "changes":[{"seq":2,"entity":"item","id":7,
                         "action":"delete","changed_at":"2026-12-30T00:00:00Z",
                         "data":null}]}
        """.trimIndent()
        val sync = ApiJson.decodeFromString<SyncResponseDto>(json)
        assertEquals("delta", sync.mode)
        assertEquals("djE6Mg", sync.nextCursor)
        assertEquals("delete", sync.changes[0].action)
    }

    @Test
    fun cacheStatsExtended() {
        val stats = InventoryRepository.statsFromCache(
            listOf(
                item(1, barcode = "111").copy(
                    purchasePriceCents = 1000, rating = 5,
                    tags = listOf("sci-fi"), format = "Book",
                ),
                item(2, title = "Other", creator = "X", barcode = "111")
                    .copy(purchasePriceCents = 3000),
            )
        )
        assertEquals(2L, stats.totalItems)
        assertEquals(1L, stats.completeness.duplicateBarcodeGroups)
        assertEquals(1L, stats.ratings.rated)
        assertEquals(2000.0, stats.value.averageCents!!, 0.001)
        assertEquals("sci-fi", stats.byTag[0].name)
    }
}

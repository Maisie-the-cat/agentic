// SPDX-License-Identifier: GPL-3.0-only
package com.agentic.inventory.util

import com.agentic.inventory.data.dto.ItemDto
import com.agentic.inventory.data.dto.ItemUpsertDto
import java.text.Normalizer
import java.util.Locale

/** Why a group of items is believed to be duplicates of one thing. */
enum class DuplicateReason(val label: String) {
    SAME_CODE("Same barcode / ISBN"),
    SAME_TITLE_CREATOR("Same title and creator"),
}

data class DuplicateGroup(
    val reason: DuplicateReason,
    val items: List<ItemDto>,
) {
    /** Most complete record first: the suggested keeper. */
    val suggestedKeeper: ItemDto get() = items.first()
}

/**
 * Duplicate detection and merge planning (pure, unit-tested).
 *
 * Two items are grouped when they share an equivalent barcode/ISBN
 * (ISBN-10 vs ISBN-13, UPC-A vs EAN-13, UPC-E expansion — see
 * [Barcode.equivalentCodes]), or when normalised title *and* creator
 * both match and a creator is present. Title alone never groups:
 * different editions/volumes share titles legitimately. Grouping is
 * transitive within each reason (A=B by code, B=C by code is one
 * group), but a code group and a title group are reported separately
 * so the user sees why.
 */
object Duplicates {

    fun find(items: List<ItemDto>): List<DuplicateGroup> {
        val groups = mutableListOf<DuplicateGroup>()
        groups += groupBy(items, DuplicateReason.SAME_CODE) { item ->
            (listOfNotNull(item.barcode, item.isbn))
                .flatMap { Barcode.equivalentCodes(it) }
                .map { "code:$it" }
        }
        val alreadyGrouped = groups.flatMap { g -> g.items.map { it.id } }.toSet()
        groups += groupBy(items, DuplicateReason.SAME_TITLE_CREATOR) { item ->
            val title = normaliseText(item.title)
            val creator = normaliseText(item.creator ?: "")
            if (title.isEmpty() || creator.isEmpty()) emptyList()
            else listOf("title:$title\u0000$creator")
        }.filter { group ->
            // Do not re-report a title group that is exactly a code
            // group already shown; a wider title group still shows.
            group.items.map { it.id }.toSet() !in
                groups.map { g -> g.items.map { it.id }.toSet() } ||
                group.items.any { it.id !in alreadyGrouped }
        }
        return groups.sortedWith(
            compareBy<DuplicateGroup> { it.reason.ordinal }
                .thenByDescending { it.items.size }
                .thenBy { it.suggestedKeeper.title.lowercase(Locale.ROOT) }
        )
    }

    private fun groupBy(
        items: List<ItemDto>,
        reason: DuplicateReason,
        keysOf: (ItemDto) -> List<String>,
    ): List<DuplicateGroup> {
        // Union-find over shared keys.
        val parent = items.indices.associateWith { it }.toMutableMap()
        fun root(i: Int): Int {
            var r = i
            while (parent[r] != r) r = parent[r]!!
            var c = i
            while (parent[c] != r) { val next = parent[c]!!; parent[c] = r; c = next }
            return r
        }
        val firstWithKey = mutableMapOf<String, Int>()
        items.forEachIndexed { index, item ->
            for (key in keysOf(item)) {
                val first = firstWithKey[key]
                if (first == null) firstWithKey[key] = index
                else parent[root(index)] = root(first)
            }
        }
        return items.indices.groupBy { root(it) }.values
            .filter { it.size > 1 }
            .map { indices ->
                DuplicateGroup(
                    reason,
                    indices.map { items[it] }
                        .sortedWith(
                            compareByDescending<ItemDto> { completeness(it) }
                                .thenBy { it.createdAt ?: "" }
                                .thenBy { it.id }
                        ),
                )
            }
    }

    /** How much metadata a record carries; more is a better keeper. */
    fun completeness(item: ItemDto): Int = listOf(
        item.creator, item.format, item.platform, item.condition,
        item.barcode, item.isbn, item.purchaseDate, item.purchaseSource,
        item.notes,
    ).count { !it.isNullOrBlank() } +
        listOfNotNull(
            item.categoryId, item.locationId, item.purchasePriceCents,
            item.rating,
        ).size + item.tags.size + item.photoIds.size * 2

    fun normaliseText(raw: String): String =
        Normalizer.normalize(raw, Normalizer.Form.NFKD)
            .replace(Regex("\\p{Mn}+"), "")
            .lowercase(Locale.ROOT)
            .replace(Regex("[^\\p{L}\\p{N}]+"), " ")
            .trim()
            .removePrefix("the ")

    /**
     * The merged record: keeper's values win, blank keeper fields are
     * filled from the duplicates (in order), tags are unioned, and
     * distinct notes are appended rather than dropped. Rating keeps
     * the keeper's, else the highest duplicate rating.
     */
    fun mergedBody(keeper: ItemDto, duplicates: List<ItemDto>): ItemUpsertDto {
        fun firstText(pick: (ItemDto) -> String?): String? =
            pick(keeper)?.takeIf { it.isNotBlank() }
                ?: duplicates.firstNotNullOfOrNull { pick(it)?.takeIf { v -> v.isNotBlank() } }
        val notes = (listOfNotNull(keeper.notes) + duplicates.mapNotNull { it.notes })
            .map { it.trim() }.filter { it.isNotEmpty() }.distinct()
        return ItemUpsertDto(
            title = keeper.title,
            creator = firstText { it.creator },
            categoryId = keeper.categoryId
                ?: duplicates.firstNotNullOfOrNull { it.categoryId },
            format = firstText { it.format },
            platform = firstText { it.platform },
            condition = firstText { it.condition },
            locationId = keeper.locationId
                ?: duplicates.firstNotNullOfOrNull { it.locationId },
            barcode = firstText { it.barcode },
            isbn = firstText { it.isbn },
            purchasePriceCents = keeper.purchasePriceCents
                ?: duplicates.firstNotNullOfOrNull { it.purchasePriceCents },
            purchaseDate = firstText { it.purchaseDate },
            purchaseSource = firstText { it.purchaseSource },
            notes = notes.joinToString("\n\n").ifBlank { null },
            rating = keeper.rating
                ?: duplicates.mapNotNull { it.rating }.maxOrNull(),
            tags = (keeper.tags + duplicates.flatMap { it.tags })
                .distinctBy { it.lowercase(Locale.ROOT) },
        )
    }

    /**
     * Why merging [duplicates] into [keeper] must not proceed, or null
     * if it is safe. Deleting a duplicate on the server cascades to
     * its photos and loans, and there is no API to move them, so a
     * merge that would silently destroy either is refused outright.
     */
    fun mergeBlocker(keeper: ItemDto, duplicates: List<ItemDto>): String? {
        if (duplicates.isEmpty()) return "Nothing to merge."
        if (duplicates.any { it.id == keeper.id }) {
            return "An item cannot be merged into itself."
        }
        val withPhotos = duplicates.filter { it.photoIds.isNotEmpty() }
        if (withPhotos.isNotEmpty()) {
            return "“${withPhotos.first().title}” has photos that would be " +
                "deleted with it. Move or delete those photos first, or " +
                "keep that copy as the main record."
        }
        val onLoan = duplicates.filter { it.activeLoan != null }
        if (onLoan.isNotEmpty()) {
            return "“${onLoan.first().title}” is on loan to " +
                "${onLoan.first().activeLoan?.borrower}. Wait for it to " +
                "come back before merging."
        }
        return null
    }
}

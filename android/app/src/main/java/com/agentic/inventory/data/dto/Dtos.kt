package com.agentic.inventory.data.dto

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement

/**
 * Wire DTOs for the /api/v1 contract. Field names are snake_case on the wire;
 * unknown fields are ignored so the server can add fields without breaking
 * older app versions.
 */
val ApiJson: Json = Json {
    ignoreUnknownKeys = true
    explicitNulls = false // omit nulls on write; treat missing as null on read
    encodeDefaults = false
    coerceInputValues = true
}

@Serializable
data class HealthDto(val status: String = "ok", val version: String? = null)

@Serializable
data class ItemDto(
    val id: Long,
    val title: String,
    val creator: String? = null,
    @SerialName("category_id") val categoryId: Long? = null,
    /** Always present in the contract ("" when uncategorised). */
    @SerialName("category_name") val categoryName: String = "",
    val format: String? = null,
    val platform: String? = null,
    val condition: String? = null,
    @SerialName("location_id") val locationId: Long? = null,
    /** Always present in the contract ("" when no location). */
    @SerialName("location_name") val locationName: String = "",
    val barcode: String? = null,
    val isbn: String? = null,
    @SerialName("purchase_price_cents") val purchasePriceCents: Long? = null,
    @SerialName("purchase_date") val purchaseDate: String? = null,
    @SerialName("purchase_source") val purchaseSource: String? = null,
    val notes: String? = null,
    val rating: Int? = null,
    val tags: List<String> = emptyList(),
    @SerialName("photo_ids") val photoIds: List<Long> = emptyList(),
    @SerialName("active_loan") val activeLoan: LoanDto? = null,
    @SerialName("created_at") val createdAt: String? = null,
    @SerialName("updated_at") val updatedAt: String? = null,
)

/** Body for POST /items and PUT /items/{id}. Null fields are omitted. */
@Serializable
data class ItemUpsertDto(
    val title: String,
    val creator: String? = null,
    @SerialName("category_id") val categoryId: Long? = null,
    val format: String? = null,
    val platform: String? = null,
    val condition: String? = null,
    @SerialName("location_id") val locationId: Long? = null,
    val barcode: String? = null,
    val isbn: String? = null,
    @SerialName("purchase_price_cents") val purchasePriceCents: Long? = null,
    @SerialName("purchase_date") val purchaseDate: String? = null,
    @SerialName("purchase_source") val purchaseSource: String? = null,
    val notes: String? = null,
    val rating: Int? = null,
    val tags: List<String> = emptyList(),
    /**
     * Optimistic concurrency for PUT only: the updated_at the edit
     * form was initialised from. The server 409s if the item has
     * changed since, instead of a stale form overwriting newer data.
     * Null (omitted) on create.
     */
    @SerialName("expected_updated_at") val expectedUpdatedAt: String? = null,
)

@Serializable
data class ItemListDto(
    val items: List<ItemDto> = emptyList(),
    val total: Long = 0,
)

@Serializable
data class CategoryDto(
    val id: Long,
    val name: String,
    val icon: String? = null,
    val color: String? = null,
    @SerialName("created_at") val createdAt: String? = null,
)

@Serializable
data class CategoryUpsertDto(
    val name: String,
    val icon: String? = null,
    val color: String? = null,
)

@Serializable
data class LocationDto(
    val id: Long,
    val name: String,
    @SerialName("parent_id") val parentId: Long? = null,
    val notes: String? = null,
)

@Serializable
data class LocationUpsertDto(
    val name: String,
    @SerialName("parent_id") val parentId: Long? = null,
    val notes: String? = null,
)

@Serializable
data class LoanDto(
    val id: Long,
    @SerialName("item_id") val itemId: Long,
    val borrower: String,
    @SerialName("loaned_at") val loanedAt: String? = null,
    @SerialName("due_at") val dueAt: String? = null,
    @SerialName("returned_at") val returnedAt: String? = null,
    val notes: String? = null,
    /** Always present in the contract ("" only if the item is gone). */
    @SerialName("item_title") val itemTitle: String = "",
)

@Serializable
data class LoanCreateDto(
    val borrower: String,
    @SerialName("due_at") val dueAt: String? = null,
    val notes: String? = null,
)

@Serializable
data class PhotoDto(
    val id: Long,
    @SerialName("item_id") val itemId: Long? = null,
    val filename: String? = null,
    val mime: String? = null,
    val size: Long? = null,
    @SerialName("created_at") val createdAt: String? = null,
)

@Serializable
/** `count` = items using the tag; present in GET /tags and in the
 *  export document's `tags` array (import recomputes it). */
data class TagDto(
    val id: Long? = null,
    val name: String,
    val count: Long = 0,
)

@Serializable
data class TagCreateDto(val name: String)

@Serializable
data class CountByNameDto(
    /** Null for the synthetic "Uncategorised" / "No location" buckets. */
    val id: Long? = null,
    val name: String,
    val count: Long,
    @SerialName("value_cents") val valueCents: Long? = null,
)

@Serializable
data class RatingBucketDto(val rating: Int = 0, val count: Long = 0)

@Serializable
data class RatingsStatsDto(
    val rated: Long = 0,
    val unrated: Long = 0,
    val average: Double? = null,
    val distribution: List<RatingBucketDto> = emptyList(),
)

@Serializable
data class ValueStatsDto(
    @SerialName("priced_items") val pricedItems: Long = 0,
    @SerialName("unpriced_items") val unpricedItems: Long = 0,
    @SerialName("min_cents") val minCents: Long? = null,
    @SerialName("max_cents") val maxCents: Long? = null,
    @SerialName("average_cents") val averageCents: Double? = null,
)

@Serializable
data class CompletenessStatsDto(
    @SerialName("without_photo") val withoutPhoto: Long = 0,
    @SerialName("without_location") val withoutLocation: Long = 0,
    @SerialName("without_category") val withoutCategory: Long = 0,
    @SerialName("without_barcode_or_isbn") val withoutBarcodeOrIsbn: Long = 0,
    val photos: Long = 0,
    @SerialName("duplicate_barcode_groups") val duplicateBarcodeGroups: Long = 0,
    @SerialName("duplicate_barcode_items") val duplicateBarcodeItems: Long = 0,
)

@Serializable
data class LoanStatsDto(
    val active: Long = 0,
    val overdue: Long = 0,
    @SerialName("due_next_7_days") val dueNext7Days: Long = 0,
    val returned: Long = 0,
    @SerialName("average_loan_days") val averageLoanDays: Double? = null,
)

@Serializable
data class AddedStatsDto(
    @SerialName("last_30_days") val last30Days: Long = 0,
    @SerialName("last_90_days") val last90Days: Long = 0,
    @SerialName("last_365_days") val last365Days: Long = 0,
)

/**
 * Stats. The first five fields are the original contract; the rest are
 * additive server extensions and default to empty/zero so an older
 * server (or the cache-computed fallback) still decodes.
 */
@Serializable
data class StatsDto(
    @SerialName("total_items") val totalItems: Long = 0,
    @SerialName("by_category") val byCategory: List<CountByNameDto> = emptyList(),
    @SerialName("by_location") val byLocation: List<CountByNameDto> = emptyList(),
    @SerialName("total_value_cents") val totalValueCents: Long = 0,
    @SerialName("active_loans") val activeLoans: Long = 0,
    @SerialName("by_tag") val byTag: List<CountByNameDto> = emptyList(),
    @SerialName("by_format") val byFormat: List<CountByNameDto> = emptyList(),
    @SerialName("by_platform") val byPlatform: List<CountByNameDto> = emptyList(),
    @SerialName("by_condition") val byCondition: List<CountByNameDto> = emptyList(),
    @SerialName("by_purchase_year") val byPurchaseYear: List<CountByNameDto> = emptyList(),
    @SerialName("top_creators") val topCreators: List<CountByNameDto> = emptyList(),
    val ratings: RatingsStatsDto = RatingsStatsDto(),
    val value: ValueStatsDto = ValueStatsDto(),
    val completeness: CompletenessStatsDto = CompletenessStatsDto(),
    val added: AddedStatsDto = AddedStatsDto(),
    @SerialName("added_by_month") val addedByMonth: List<CountByNameDto> = emptyList(),
    val loans: LoanStatsDto = LoanStatsDto(),
)

/** Delta sync (GET /sync). [data] is decoded per entity by the client. */
@Serializable
data class SyncChangeDto(
    val seq: Long = 0,
    val entity: String = "",
    val id: Long = 0,
    val action: String = "",
    @SerialName("changed_at") val changedAt: String? = null,
    val data: JsonElement? = null,
)

@Serializable
data class SyncSnapshotDto(
    val items: List<ItemDto> = emptyList(),
    val categories: List<CategoryDto> = emptyList(),
    val locations: List<LocationDto> = emptyList(),
    val tags: List<TagDto> = emptyList(),
    val loans: List<LoanDto> = emptyList(),
    val photos: List<PhotoDto> = emptyList(),
)

@Serializable
data class SyncResponseDto(
    val mode: String = "",
    @SerialName("reset_required") val resetRequired: Boolean = false,
    val cursor: String? = null,
    @SerialName("next_cursor") val nextCursor: String? = null,
    @SerialName("has_more") val hasMore: Boolean = false,
    val snapshot: SyncSnapshotDto? = null,
    val changes: List<SyncChangeDto> = emptyList(),
)

/** Error envelope: {"error":{"code":"...","message":"..."}} */
@Serializable
data class ErrorEnvelopeDto(val error: ErrorBodyDto? = null)

@Serializable
data class ErrorBodyDto(
    val code: String? = null,
    val message: String? = null,
)

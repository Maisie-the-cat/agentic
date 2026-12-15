package com.agentic.inventory.data.repository

import com.agentic.inventory.data.api.ApiProvider
import com.agentic.inventory.data.api.InventoryApi
import com.agentic.inventory.data.api.ServerSettings
import com.agentic.inventory.data.api.isNetworkFailure
import com.agentic.inventory.data.api.toUserMessage
import com.agentic.inventory.data.db.CategoryEntity
import com.agentic.inventory.data.db.CategoryDao
import com.agentic.inventory.data.db.ItemDao
import com.agentic.inventory.data.db.LocationDao
import com.agentic.inventory.data.db.ItemEntity
import com.agentic.inventory.data.db.LocationEntity
import com.agentic.inventory.data.dto.CategoryDto
import com.agentic.inventory.data.dto.CategoryUpsertDto
import com.agentic.inventory.data.dto.CountByNameDto
import com.agentic.inventory.data.dto.ItemDto
import com.agentic.inventory.data.dto.ItemUpsertDto
import com.agentic.inventory.data.dto.LoanCreateDto
import com.agentic.inventory.data.dto.LoanDto
import com.agentic.inventory.data.dto.LocationDto
import com.agentic.inventory.data.dto.LocationUpsertDto
import com.agentic.inventory.data.dto.StatsDto
import com.agentic.inventory.data.dto.TagDto
import java.io.File
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.map
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.longOrNull
import okhttp3.MediaType.Companion.toMediaTypeOrNull
import okhttp3.MultipartBody
import okhttp3.RequestBody.Companion.toRequestBody

/** Result wrapper so screens never see raw exceptions. */
sealed interface Outcome<out T> {
    data class Ok<T>(val value: T) : Outcome<T>
    data class Err(val message: String, val offline: Boolean = false) : Outcome<Nothing>
}

/**
 * Server-first repository with a Room read cache.
 *
 * Reads: UI observes Room flows; [sync] refreshes the cache from the server.
 * When sync fails the cached data stays visible and [offline] is set so the
 * UI can show a banner.
 * Writes: go straight to the server and then update the cache. They require
 * a connection — offline write queueing is a roadmap item, not faked here.
 */
class InventoryRepository(
    private val itemDao: ItemDao,
    private val categoryDao: CategoryDao,
    private val locationDao: LocationDao,
    private val apiProvider: ApiProvider,
    /** Seam for unit tests: supply a fake API + fixed settings. */
    private val apiOverride: InventoryApi? = null,
    private val settingsOverride: ServerSettings? = null,
) {
    private val _offline = MutableStateFlow(false)
    val offline: StateFlow<Boolean> = _offline.asStateFlow()

    private val _lastSyncError = MutableStateFlow<String?>(null)
    val lastSyncError: StateFlow<String?> = _lastSyncError.asStateFlow()

    val items: Flow<List<ItemDto>> =
        itemDao.observeAll().map { list -> list.map { it.toDto() } }
    val categories: Flow<List<CategoryDto>> =
        categoryDao.observeAll().map { list -> list.map { it.toDto() } }
    val locations: Flow<List<LocationDto>> =
        locationDao.observeAll().map { list -> list.map { it.toDto() } }

    fun item(id: Long): Flow<ItemDto?> =
        itemDao.observeById(id).map { it?.toDto() }

    private suspend fun api(): InventoryApi =
        apiOverride ?: settingsOverride?.let { apiProvider.apiFor(it) } ?: apiProvider.api()

    private suspend fun <T> call(block: suspend (InventoryApi) -> T): Outcome<T> =
        try {
            val result = block(api())
            _offline.value = false
            Outcome.Ok(result)
        } catch (t: Throwable) {
            if (t.isNetworkFailure()) _offline.value = true
            Outcome.Err(t.toUserMessage(), offline = t.isNetworkFailure())
        }

    /** Full refresh: every item (paged), categories, locations. */
    suspend fun sync(): Outcome<Unit> {
        val result = call { api ->
            val all = mutableListOf<ItemDto>()
            var offset = 0
            val pageSize = 500
            while (true) {
                val page = api.items(limit = pageSize, offset = offset)
                all += page.items
                offset += page.items.size
                if (page.items.isEmpty() || offset >= page.total) break
            }
            val cats = api.categories()
            val locs = api.locations()
            Triple(all, cats, locs)
        }
        return when (result) {
            is Outcome.Ok -> {
                val (items, cats, locs) = result.value
                itemDao.replaceAll(items.map { ItemEntity.fromDto(it) })
                categoryDao.replaceAll(cats.map { CategoryEntity.fromDto(it) })
                locationDao.replaceAll(locs.map { LocationEntity.fromDto(it) })
                _lastSyncError.value = null
                Outcome.Ok(Unit)
            }
            is Outcome.Err -> {
                _lastSyncError.value = result.message
                result
            }
        }
    }

    suspend fun testConnection(settings: ServerSettings): Outcome<String> =
        try {
            val api = apiOverride ?: apiProvider.apiFor(settings)
            val health = api.health()
            Outcome.Ok(health.status)
        } catch (t: Throwable) {
            Outcome.Err(t.toUserMessage(), offline = t.isNetworkFailure())
        }

    suspend fun refreshItem(id: Long): Outcome<ItemDto> = call { api ->
        val dto = api.item(id)
        itemDao.upsert(ItemEntity.fromDto(dto))
        dto
    }

    suspend fun createItem(body: ItemUpsertDto): Outcome<ItemDto> = call { api ->
        val dto = api.createItem(body)
        itemDao.upsert(ItemEntity.fromDto(dto))
        dto
    }

    suspend fun updateItem(id: Long, body: ItemUpsertDto): Outcome<ItemDto> = call { api ->
        val dto = api.updateItem(id, body)
        itemDao.upsert(ItemEntity.fromDto(dto))
        dto
    }

    suspend fun deleteItem(id: Long): Outcome<Unit> = call { api ->
        api.deleteItem(id)
        itemDao.delete(id)
    }

    suspend fun uploadPhoto(itemId: Long, bytes: ByteArray, fileName: String, mime: String): Outcome<Long> =
        call { api ->
            val part = MultipartBody.Part.createFormData(
                "file", fileName,
                bytes.toRequestBody(mime.toMediaTypeOrNull()),
            )
            val photo = api.uploadPhoto(itemId, part)
            // Refresh the item so photo_ids in the cache include the new photo.
            runCatching { itemDao.upsert(ItemEntity.fromDto(api.item(itemId))) }
            photo.id
        }

    suspend fun deletePhoto(photoId: Long, itemId: Long): Outcome<Unit> = call { api ->
        api.deletePhoto(photoId)
        runCatching { itemDao.upsert(ItemEntity.fromDto(api.item(itemId))) }
    }

    suspend fun createCategory(body: CategoryUpsertDto): Outcome<CategoryDto> = call { api ->
        val dto = api.createCategory(body)
        categoryDao.replaceAll(api.categories().map { CategoryEntity.fromDto(it) })
        dto
    }

    suspend fun deleteCategory(id: Long): Outcome<Unit> = call { api ->
        api.deleteCategory(id)
        categoryDao.replaceAll(api.categories().map { CategoryEntity.fromDto(it) })
    }

    suspend fun createLocation(body: LocationUpsertDto): Outcome<LocationDto> = call { api ->
        val dto = api.createLocation(body)
        locationDao.replaceAll(api.locations().map { LocationEntity.fromDto(it) })
        dto
    }

    suspend fun deleteLocation(id: Long): Outcome<Unit> = call { api ->
        api.deleteLocation(id)
        locationDao.replaceAll(api.locations().map { LocationEntity.fromDto(it) })
    }

    suspend fun tags(): Outcome<List<TagDto>> = call { api -> parseTags(api.tagsRaw()) }

    suspend fun loanItem(itemId: Long, borrower: String, dueAt: String?, notes: String?): Outcome<LoanDto> =
        call { api ->
            val loan = api.loanItem(itemId, LoanCreateDto(borrower, dueAt, notes))
            runCatching { itemDao.upsert(ItemEntity.fromDto(api.item(itemId))) }
            loan
        }

    suspend fun returnLoan(loanId: Long, itemId: Long?): Outcome<LoanDto> = call { api ->
        val loan = api.returnLoan(loanId)
        val id = itemId ?: loan.itemId
        runCatching { itemDao.upsert(ItemEntity.fromDto(api.item(id))) }
        loan
    }

    suspend fun activeLoans(): Outcome<List<LoanDto>> = call { it.loans(active = true) }

    suspend fun stats(): Outcome<StatsDto> = call { it.stats() }

    /** Download an export to [destDir]; returns the written file. */
    suspend fun export(format: String, destDir: File): Outcome<File> = call { api ->
        val body = api.export(format)
        destDir.mkdirs()
        val ext = if (format == "csv") "csv" else "json"
        val file = File(destDir, "inventory-export.$ext")
        body.byteStream().use { input -> file.outputStream().use { input.copyTo(it) } }
        file
    }

    suspend fun findByCode(code: String): ItemDto? {
        itemDao.findByCode(code)?.let { return it.toDto() }
        // Cache miss: ask the server (search matches barcode/isbn per contract q).
        return when (val r = call { it.items(q = code, limit = 20) }) {
            is Outcome.Ok -> r.value.items.firstOrNull {
                it.barcode == code || it.isbn == code
            }
            is Outcome.Err -> null
        }
    }

    companion object {
        /** Accept [{"name","count"}] or ["name", ...] from GET /tags. */
        fun parseTags(element: kotlinx.serialization.json.JsonElement): List<TagDto> {
            val array = element as? JsonArray ?: return emptyList()
            return array.mapNotNull { entry ->
                when (entry) {
                    is JsonPrimitive -> entry.contentOrNull?.let { TagDto(it) }
                    is JsonObject -> {
                        val name = (entry["name"] as? JsonPrimitive)?.contentOrNull
                            ?: return@mapNotNull null
                        val count = (entry["count"] as? JsonPrimitive)?.longOrNull ?: 0
                        TagDto(name, count)
                    }
                    else -> null
                }
            }
        }

        /** Local stats from cached items, for offline display (labelled in UI). */
        fun statsFromCache(items: List<ItemDto>): StatsDto = StatsDto(
            totalItems = items.size.toLong(),
            byCategory = items.groupingBy { it.categoryName ?: "Uncategorised" }
                .eachCount().entries
                .map { CountByNameDto(it.key, it.value.toLong()) }
                .sortedByDescending { it.count },
            byLocation = items.groupingBy { it.locationName ?: "No location" }
                .eachCount().entries
                .map { CountByNameDto(it.key, it.value.toLong()) }
                .sortedByDescending { it.count },
            totalValueCents = items.sumOf { it.purchasePriceCents ?: 0 },
            activeLoans = items.count { it.activeLoan != null }.toLong(),
        )
    }
}

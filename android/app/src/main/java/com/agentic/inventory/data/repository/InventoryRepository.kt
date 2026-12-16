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
import com.agentic.inventory.data.dto.TagCreateDto
import com.agentic.inventory.data.dto.TagDto
import java.io.File
import java.time.LocalDateTime
import java.time.format.DateTimeFormatter
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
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
        } catch (t: CancellationException) {
            throw t // never swallow coroutine cancellation as an "error"
        } catch (t: Throwable) {
            if (t.isNetworkFailure()) _offline.value = true
            Outcome.Err(t.toUserMessage(), offline = t.isNetworkFailure())
        }

    private val syncMutex = Mutex()

    /** Full refresh: every item (paged), categories, locations. */
    suspend fun sync(): Outcome<Unit> = syncMutex.withLock { syncLocked() }

    private suspend fun syncLocked(): Outcome<Unit> {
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
            // Items created/deleted mid-sync can repeat across pages.
            val deduped = all.distinctBy { it.id }
            if (deduped.size != all.size) {
                all.clear(); all += deduped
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

    /**
     * Health alone is unauthenticated, so a wrong token would "pass".
     * Also call an authenticated endpoint (stats) so Test really tests
     * the token the user typed.
     */
    suspend fun testConnection(settings: ServerSettings): Outcome<String> =
        try {
            val api = apiOverride ?: apiProvider.apiFor(settings)
            val health = api.health()
            api.stats() // 401 here means the token is wrong
            Outcome.Ok(
                listOfNotNull(health.status, health.version?.let { "v$it" })
                    .joinToString(" ")
            )
        } catch (t: CancellationException) {
            throw t
        } catch (t: Throwable) {
            Outcome.Err(t.toUserMessage(), offline = t.isNetworkFailure())
        }

    /** Best-effort cache refresh after a write; failure leaves stale cache. */
    private suspend fun refreshCacheQuietly(api: InventoryApi, itemId: Long) {
        try {
            itemDao.upsert(ItemEntity.fromDto(api.item(itemId)))
        } catch (t: CancellationException) {
            throw t
        } catch (_: Throwable) {
            // The write itself succeeded; next sync will repair the cache.
        }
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

    suspend fun uploadPhoto(itemId: Long, bytes: ByteArray, fileName: String, mime: String): Outcome<Long> {
        if (bytes.size > MAX_PHOTO_BYTES) {
            return Outcome.Err("That photo is over the server's 10 MB limit.")
        }
        if (mime !in ALLOWED_PHOTO_MIMES) {
            return Outcome.Err(
                "Only JPEG, PNG, GIF or WebP photos are accepted (this is $mime)."
            )
        }
        return call { api ->
            val part = MultipartBody.Part.createFormData(
                "file", fileName,
                bytes.toRequestBody(mime.toMediaTypeOrNull()),
            )
            val photo = api.uploadPhoto(itemId, part)
            // Refresh the item so photo_ids in the cache include the new photo.
            refreshCacheQuietly(api, itemId)
            photo.id
        }
    }

    suspend fun deletePhoto(photoId: Long, itemId: Long): Outcome<Unit> = call { api ->
        api.deletePhoto(photoId)
        refreshCacheQuietly(api, itemId)
    }

    suspend fun createCategory(body: CategoryUpsertDto): Outcome<CategoryDto> = call { api ->
        val dto = api.createCategory(body)
        categoryDao.upsert(CategoryEntity.fromDto(dto))
        dto
    }

    suspend fun updateCategory(id: Long, body: CategoryUpsertDto): Outcome<CategoryDto> =
        call { api ->
            val dto = api.updateCategory(id, body)
            categoryDao.upsert(CategoryEntity.fromDto(dto))
            // Cached items carry the old category name; resync names.
            syncLocked()
            dto
        }

    suspend fun deleteCategory(id: Long, force: Boolean = false): Outcome<Unit> = call { api ->
        api.deleteCategory(id, force = if (force) true else null)
        categoryDao.delete(id)
        if (force) itemDao.clearCategory(id)
    }

    suspend fun createLocation(body: LocationUpsertDto): Outcome<LocationDto> = call { api ->
        val dto = api.createLocation(body)
        locationDao.upsert(LocationEntity.fromDto(dto))
        dto
    }

    suspend fun updateLocation(id: Long, body: LocationUpsertDto): Outcome<LocationDto> =
        call { api ->
            val dto = api.updateLocation(id, body)
            locationDao.upsert(LocationEntity.fromDto(dto))
            syncLocked()
            dto
        }

    suspend fun deleteLocation(id: Long, force: Boolean = false): Outcome<Unit> = call { api ->
        api.deleteLocation(id, force = if (force) true else null)
        locationDao.delete(id)
        if (force) {
            itemDao.clearLocation(id)
            locationDao.clearParent(id)
        }
    }

    suspend fun tags(): Outcome<List<TagDto>> = call { it.tags() }

    suspend fun createTag(name: String): Outcome<TagDto> =
        call { it.createTag(TagCreateDto(name.trim())) }

    suspend fun deleteTag(id: Long): Outcome<Unit> = call { it.deleteTag(id) }

    suspend fun loanItem(itemId: Long, borrower: String, dueAt: String?, notes: String?): Outcome<LoanDto> =
        call { api ->
            val loan = api.loanItem(itemId, LoanCreateDto(borrower, dueAt, notes))
            refreshCacheQuietly(api, itemId)
            loan
        }

    suspend fun returnLoan(loanId: Long, itemId: Long?): Outcome<LoanDto> = call { api ->
        val loan = api.returnLoan(loanId)
        val id = itemId ?: loan.itemId
        refreshCacheQuietly(api, id)
        loan
    }

    suspend fun activeLoans(): Outcome<List<LoanDto>> = call { it.loans(active = true) }

    suspend fun stats(): Outcome<StatsDto> = call { it.stats() }

    /** Download an export to [destDir]; returns the written file. */
    suspend fun export(format: String, destDir: File): Outcome<File> {
        if (format != "json" && format != "csv") {
            return Outcome.Err("Export format must be json or csv.")
        }
        return call { api ->
            val body = api.export(format)
            withContext(Dispatchers.IO) {
                destDir.mkdirs()
                val stamp = LocalDateTime.now()
                    .format(DateTimeFormatter.ofPattern("yyyyMMdd-HHmmss"))
                val file = File(destDir, "agentic-inventory-$stamp.$format")
                body.byteStream().use { input ->
                    file.outputStream().use { input.copyTo(it) }
                }
                file
            }
        }
    }

    /**
     * Look a barcode/ISBN up in cache, then server. Returns Err (not
     * "not found") when the server can't be reached, so the scan flow
     * never offers to create a duplicate of an item it couldn't check.
     */
    suspend fun findByCode(code: String): Outcome<ItemDto?> {
        itemDao.findByCode(code)?.let { return Outcome.Ok(it.toDto()) }
        return when (val r = call { it.items(q = code, limit = 20) }) {
            is Outcome.Ok -> Outcome.Ok(
                r.value.items.firstOrNull {
                    it.barcode.equals(code, ignoreCase = true) ||
                        it.isbn.equals(code, ignoreCase = true)
                }
            )
            is Outcome.Err -> r
        }
    }

    companion object {
        const val MAX_PHOTO_BYTES = 10 * 1024 * 1024
        val ALLOWED_PHOTO_MIMES = setOf(
            "image/jpeg", "image/png", "image/gif", "image/webp",
        )

        /** Local stats from cached items, for offline display (labelled in UI). */
        fun statsFromCache(items: List<ItemDto>): StatsDto = StatsDto(
            totalItems = items.size.toLong(),
            byCategory = items
                .groupingBy { it.categoryId to it.categoryName.ifBlank { "Uncategorised" } }
                .eachCount().entries
                .map { CountByNameDto(it.key.first, it.key.second, it.value.toLong()) }
                .sortedByDescending { it.count },
            byLocation = items
                .groupingBy { it.locationId to it.locationName.ifBlank { "No location" } }
                .eachCount().entries
                .map { CountByNameDto(it.key.first, it.key.second, it.value.toLong()) }
                .sortedByDescending { it.count },
            totalValueCents = items.sumOf { it.purchasePriceCents ?: 0 },
            activeLoans = items.count { it.activeLoan != null }.toLong(),
        )
    }
}

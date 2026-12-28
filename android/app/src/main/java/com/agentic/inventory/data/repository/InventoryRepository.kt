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
import com.agentic.inventory.util.Barcode
import java.io.File
import java.security.MessageDigest
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap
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
    /**
     * Cache scoping: identity of the configured server+token, and the
     * identity the cache was last filled for. When they differ the cache
     * (Room here, cover choices + image caches via [clearExternalCaches])
     * is cleared before anything reads or writes it, so one server's
     * library is never shown under another. Null provider (tests) skips
     * scoping.
     */
    private val cacheIdentity: (suspend () -> String?)? = null,
    private val storedCacheIdentity: (suspend () -> String?)? = null,
    private val storeCacheIdentity: (suspend (String?) -> Unit)? = null,
    private val clearExternalCaches: (suspend () -> Unit)? = null,
    /** Runs [block] in one DB transaction across all three DAOs. */
    private val runInTransaction: suspend (suspend () -> Unit) -> Unit = { it() },
) {
    private val _offline = MutableStateFlow(false)
    val offline: StateFlow<Boolean> = _offline.asStateFlow()

    /** Connectivity callback: show the offline banner promptly; the
     *  next successful call (or the recovery sync) clears it. */
    fun noteConnectivityLost() { _offline.value = true }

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

    /**
     * One gate for sync AND every write: a sync can no longer interleave
     * with a write and resurrect/delete rows the write just changed, and
     * writes cannot race each other. Reads stay ungated.
     */
    private val gate = Mutex()

    /**
     * Idempotency keys for creates the server now honours: a key is
     * minted per logical operation (identified by a fingerprint of its
     * payload) and *reused on every retry* of that operation until it
     * succeeds, so a retry after a lost response replays on the server
     * instead of creating a duplicate. A successful (or replayed)
     * response clears the key, so deliberately creating a second
     * identical item later gets a fresh key. Keys are in-memory only:
     * a process death between send and retry falls back to the
     * client-side dedupe checks below.
     */
    private val pendingIdempotencyKeys = ConcurrentHashMap<String, String>()

    private fun idempotencyKeyFor(fingerprint: String): String =
        pendingIdempotencyKeys.getOrPut(fingerprint) { UUID.randomUUID().toString() }

    private fun clearIdempotencyKey(fingerprint: String) {
        pendingIdempotencyKeys.remove(fingerprint)
    }

    private fun fingerprint(vararg parts: Any?): String {
        val digest = MessageDigest.getInstance("SHA-256")
            .digest(parts.joinToString("\u0000") { it?.toString() ?: "" }
                .toByteArray(Charsets.UTF_8))
        return digest.joinToString("") { "%02x".format(it.toInt() and 0xFF) }
    }

    private suspend fun <T> gated(block: suspend () -> Outcome<T>): Outcome<T> =
        gate.withLock {
            ensureCacheScopeLocked()
            block()
        }

    /** A write: serialised against sync and other writes. */
    private suspend fun <T> writeCall(block: suspend (InventoryApi) -> T): Outcome<T> =
        gated { call(block) }

    /** Caller must hold [gate]. Clears every cache if the configured
     *  server identity is not the one the cache belongs to. */
    private suspend fun ensureCacheScopeLocked() {
        val identityFn = cacheIdentity ?: return
        val current = identityFn() ?: return
        val stored = storedCacheIdentity?.invoke()
        if (stored == current) return
        // Includes stored == null (upgrade / first run): a cache of
        // unknown provenance is not trusted under this server.
        clearCachesLocked()
        storeCacheIdentity?.invoke(current)
    }

    private suspend fun clearCachesLocked() {
        runInTransaction {
            itemDao.clear()
            categoryDao.clear()
            locationDao.clear()
        }
        clearExternalCaches?.invoke()
        _offline.value = false
        _lastSyncError.value = null
    }

    /**
     * Server identity changed in Settings: drop the old server's cache
     * immediately (before the next sync), and forget live credentials
     * so image loading stops using the old token.
     */
    suspend fun onServerChanged() {
        gate.withLock {
            clearCachesLocked()
            storeCacheIdentity?.invoke(cacheIdentity?.invoke())
            apiProvider.invalidate()
        }
    }

    /** Full refresh: every item (paged), categories, locations. */
    suspend fun sync(): Outcome<Unit> = gated { syncLocked() }

    /** Caller must hold [gate] (via [sync] or a gated write). */
    private suspend fun syncLocked(): Outcome<Unit> {
        val result = call { api ->
            // Stable paging: explicit title sort (server orders by
            // title, id). If the total moves or a page repeats an id,
            // the library changed mid-sync and offset paging may have
            // skipped a row: restart, up to 3 attempts, then fail and
            // keep the previous cache rather than caching a torn copy.
            var all: List<ItemDto>? = null
            var attempt = 0
            while (all == null && attempt < 3) {
                attempt++
                val collected = mutableListOf<ItemDto>()
                val seen = HashSet<Long>()
                var offset = 0
                var total = -1L
                var torn = false
                while (true) {
                    val page = api.items(sort = "title", limit = 500, offset = offset)
                    if (total < 0) total = page.total
                    else if (page.total != total) { torn = true; break }
                    if (page.items.any { !seen.add(it.id) }) { torn = true; break }
                    collected += page.items
                    offset += page.items.size
                    if (page.items.isEmpty() || offset >= total) break
                }
                if (!torn && collected.size.toLong() == total) all = collected
            }
            val items = all ?: throw IllegalStateException(
                "The library kept changing while syncing; keeping the previous copy."
            )
            Triple(items, api.categories(), api.locations())
        }
        return when (result) {
            is Outcome.Ok -> {
                val (items, cats, locs) = result.value
                // One transaction across all three tables, and each
                // replaceAll writes only changed rows (no delta/ETag
                // support on the server for items, so this diff is the
                // saving available client-side).
                runInTransaction {
                    itemDao.replaceAll(items.map { ItemEntity.fromDto(it) })
                    categoryDao.replaceAll(cats.map { CategoryEntity.fromDto(it) })
                    locationDao.replaceAll(locs.map { LocationEntity.fromDto(it) })
                }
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
            // Isolated: testing candidate settings must not replace the
            // live credentials Coil/sync are using.
            val api = apiOverride ?: apiProvider.isolatedApiFor(settings)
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

    suspend fun refreshItem(id: Long): Outcome<ItemDto> = writeCall { api ->
        val dto = api.item(id)
        itemDao.upsert(ItemEntity.fromDto(dto))
        dto
    }

    suspend fun createItem(body: ItemUpsertDto): Outcome<ItemDto> = writeCall { api ->
        // Retry safety: the server has no idempotency-key support yet
        // (the header is sent for when it does), so a retried create
        // with a barcode/ISBN first checks for the item it may already
        // have created, including ISBN-10/13-equivalent codes.
        val code = body.barcode?.takeIf { it.isNotBlank() }
            ?: body.isbn?.takeIf { it.isNotBlank() }
        if (code != null) {
            // Same code AND same title = a retry of this create; a
            // second copy under a different title is a real new item.
            findOnServer(api, code)
                ?.takeIf { it.title.equals(body.title, ignoreCase = true) }
                ?.let { existing ->
                itemDao.upsert(ItemEntity.fromDto(existing))
                return@writeCall existing
            }
        }
        val fp = fingerprint("createItem", body)
        val dto = api.createItem(body, idempotencyKeyFor(fp))
        // Success or server replay of our earlier attempt: either way
        // this logical create is done and its key must not be reused.
        clearIdempotencyKey(fp)
        itemDao.upsert(ItemEntity.fromDto(dto))
        dto
    }

    suspend fun updateItem(id: Long, body: ItemUpsertDto): Outcome<ItemDto> = writeCall { api ->
        val dto = api.updateItem(id, body)
        itemDao.upsert(ItemEntity.fromDto(dto))
        dto
    }

    suspend fun deleteItem(id: Long): Outcome<Unit> = writeCall { api ->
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
        return writeCall { api ->
            val part = MultipartBody.Part.createFormData(
                "file", fileName,
                bytes.toRequestBody(mime.toMediaTypeOrNull()),
            )
            val fp = fingerprint(
                "uploadPhoto", itemId, fileName, mime,
                MessageDigest.getInstance("SHA-256").digest(bytes)
                    .joinToString("") { "%02x".format(it.toInt() and 0xFF) },
            )
            val photo = api.uploadPhoto(itemId, part, idempotencyKeyFor(fp))
            clearIdempotencyKey(fp)
            // Refresh the item so photo_ids in the cache include the new photo.
            refreshCacheQuietly(api, itemId)
            photo.id
        }
    }

    suspend fun deletePhoto(photoId: Long, itemId: Long): Outcome<Unit> = writeCall { api ->
        api.deletePhoto(photoId)
        refreshCacheQuietly(api, itemId)
    }

    suspend fun createCategory(body: CategoryUpsertDto): Outcome<CategoryDto> = writeCall { api ->
        // Dedupe a retried create by name (server has no idempotency).
        api.categories().firstOrNull { it.name.equals(body.name, ignoreCase = true) }
            ?.let { existing ->
                categoryDao.upsert(CategoryEntity.fromDto(existing))
                return@writeCall existing
            }
        val fp = fingerprint("createCategory", body)
        val dto = api.createCategory(body, idempotencyKeyFor(fp))
        clearIdempotencyKey(fp)
        categoryDao.upsert(CategoryEntity.fromDto(dto))
        dto
    }

    suspend fun updateCategory(id: Long, body: CategoryUpsertDto): Outcome<CategoryDto> =
        writeCall { api ->
            val dto = api.updateCategory(id, body)
            categoryDao.upsert(CategoryEntity.fromDto(dto))
            // Cached items carry the old category name; resync names.
            syncLocked()
            dto
        }

    suspend fun deleteCategory(id: Long, force: Boolean = false): Outcome<Unit> = writeCall { api ->
        api.deleteCategory(id, force = if (force) true else null)
        categoryDao.delete(id)
        if (force) itemDao.clearCategory(id)
    }

    suspend fun createLocation(body: LocationUpsertDto): Outcome<LocationDto> = writeCall { api ->
        api.locations().firstOrNull {
            it.name.equals(body.name, ignoreCase = true) && it.parentId == body.parentId
        }?.let { existing ->
            locationDao.upsert(LocationEntity.fromDto(existing))
            return@writeCall existing
        }
        val fp = fingerprint("createLocation", body)
        val dto = api.createLocation(body, idempotencyKeyFor(fp))
        clearIdempotencyKey(fp)
        locationDao.upsert(LocationEntity.fromDto(dto))
        dto
    }

    suspend fun updateLocation(id: Long, body: LocationUpsertDto): Outcome<LocationDto> =
        writeCall { api ->
            val dto = api.updateLocation(id, body)
            locationDao.upsert(LocationEntity.fromDto(dto))
            syncLocked()
            dto
        }

    suspend fun deleteLocation(id: Long, force: Boolean = false): Outcome<Unit> = writeCall { api ->
        api.deleteLocation(id, force = if (force) true else null)
        locationDao.delete(id)
        if (force) {
            itemDao.clearLocation(id)
            locationDao.clearParent(id)
        }
    }

    suspend fun tags(): Outcome<List<TagDto>> = call { it.tags() }

    suspend fun createTag(name: String): Outcome<TagDto> = writeCall { api ->
        val existing = api.tags()
            .firstOrNull { it.name.equals(name.trim(), ignoreCase = true) }
        if (existing != null) {
            existing
        } else {
            val fp = fingerprint("createTag", name.trim())
            val created = api.createTag(TagCreateDto(name.trim()), idempotencyKeyFor(fp))
            clearIdempotencyKey(fp)
            created
        }
    }

    suspend fun deleteTag(id: Long): Outcome<Unit> = writeCall { it.deleteTag(id) }

    suspend fun loanItem(itemId: Long, borrower: String, dueAt: String?, notes: String?): Outcome<LoanDto> =
        writeCall { api ->
            // A retried lend to the same borrower returns the existing
            // loan instead of erroring or double-lending.
            val current = runCatching { api.item(itemId) }.getOrNull()
            val existing = current?.activeLoan
            if (existing != null && existing.borrower.equals(borrower, ignoreCase = true)) {
                return@writeCall existing
            }
            val fp = fingerprint("loanItem", itemId, borrower, dueAt, notes)
            val loan = api.loanItem(
                itemId, LoanCreateDto(borrower, dueAt, notes),
                idempotencyKeyFor(fp),
            )
            clearIdempotencyKey(fp)
            refreshCacheQuietly(api, itemId)
            loan
        }

    suspend fun returnLoan(loanId: Long, itemId: Long?): Outcome<LoanDto> = writeCall { api ->
        val loan = api.returnLoan(loanId)
        val id = itemId ?: loan.itemId
        refreshCacheQuietly(api, id)
        loan
    }

    suspend fun activeLoans(): Outcome<List<LoanDto>> = call { api ->
        // Server defaults to limit=1000; page explicitly so a larger
        // loan list is never silently truncated.
        val all = mutableListOf<LoanDto>()
        var offset = 0
        while (true) {
            val page = api.loans(active = true, limit = 1000, offset = offset)
            all += page
            offset += page.size
            if (page.size < 1000) break
        }
        all.distinctBy { it.id }
    }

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
                // Unique name (two exports in one second must not
                // collide) and atomic publish: write a temp file in the
                // same directory, then rename, so a failed download
                // never leaves a truncated export looking complete.
                val stamp = LocalDateTime.now()
                    .format(DateTimeFormatter.ofPattern("yyyyMMdd-HHmmss"))
                val unique = UUID.randomUUID().toString().take(8)
                val file = File(destDir, "agentic-inventory-$stamp-$unique.$format")
                val temp = File(destDir, ".export-$unique.tmp")
                try {
                    body.byteStream().use { input ->
                        temp.outputStream().use { out ->
                            input.copyTo(out)
                            out.flush()
                        }
                    }
                    check(temp.renameTo(file)) { "Couldn't finish the export file." }
                } catch (t: Throwable) {
                    temp.delete()
                    throw t
                }
                file
            }
        }
    }

    /**
     * Search the server for [code] and every equivalent form (ISBN-10/13,
     * UPC-E expansion, UPC-A/EAN-13), paging through *all* matches for
     * each form — not just the first 20 — and matching by equivalence,
     * so a duplicate cannot hide beyond the first page or behind the
     * other ISBN form.
     */
    private suspend fun findOnServer(api: InventoryApi, code: String): ItemDto? {
        for (variant in Barcode.equivalentCodes(code)) {
            var offset = 0
            while (true) {
                val page = api.items(q = variant, limit = 500, offset = offset)
                page.items.firstOrNull {
                    Barcode.matches(it.barcode, code) || Barcode.matches(it.isbn, code)
                }?.let { return it }
                offset += page.items.size
                if (page.items.isEmpty() || offset >= page.total) break
            }
        }
        return null
    }

    /**
     * Look a barcode/ISBN up in cache, then server. Returns Err (not
     * "not found") when the server can't be reached, so the scan flow
     * never offers to create a duplicate of an item it couldn't check.
     * [format] is the ML Kit format name when scanned, for
     * format-aware normalisation (UPC-E vs EAN-8).
     */
    suspend fun findByCode(code: String, format: String? = null): Outcome<ItemDto?> {
        val normalised = Barcode.normaliseForFormat(code, format)
        // Exact cache hit first, then an equivalence scan (stored
        // codes may be hyphenated or in the other ISBN form, which an
        // exact SQL match misses).
        itemDao.findByCode(normalised)?.let { return Outcome.Ok(it.toDto()) }
        itemDao.allOnce().firstOrNull {
            Barcode.matches(it.barcode, normalised) || Barcode.matches(it.isbn, normalised)
        }?.let { return Outcome.Ok(it.toDto()) }
        return call { api -> findOnServer(api, normalised) }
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

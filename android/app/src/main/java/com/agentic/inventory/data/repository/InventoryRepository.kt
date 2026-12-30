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
import com.agentic.inventory.data.db.WishlistDao
import com.agentic.inventory.data.db.WishlistEntity
import com.agentic.inventory.data.dto.CategoryDto
import com.agentic.inventory.data.dto.CategoryUpsertDto
import com.agentic.inventory.data.dto.CountByNameDto
import com.agentic.inventory.data.dto.ItemDto
import com.agentic.inventory.data.dto.ItemUpsertDto
import com.agentic.inventory.data.dto.LoanCreateDto
import com.agentic.inventory.data.dto.LoanDto
import com.agentic.inventory.data.dto.LocationDto
import com.agentic.inventory.data.dto.LocationUpsertDto
import com.agentic.inventory.data.dto.PhotoDto
import com.agentic.inventory.data.dto.AddedStatsDto
import com.agentic.inventory.data.dto.CompletenessStatsDto
import com.agentic.inventory.data.dto.LoanStatsDto
import com.agentic.inventory.data.dto.RatingBucketDto
import com.agentic.inventory.data.dto.RatingsStatsDto
import com.agentic.inventory.data.dto.StatsDto
import com.agentic.inventory.data.dto.SyncResponseDto
import com.agentic.inventory.data.dto.ValueStatsDto
import com.agentic.inventory.data.dto.TagCreateDto
import com.agentic.inventory.data.dto.TagDto
import com.agentic.inventory.data.importers.ImportCandidate
import com.agentic.inventory.data.importers.ImportResult
import com.agentic.inventory.data.importers.ImporterHttp
import com.agentic.inventory.data.dto.ApiJson
import com.agentic.inventory.util.Barcode
import com.agentic.inventory.util.Duplicates
import com.agentic.inventory.util.PhotoProcessing
import kotlinx.serialization.json.decodeFromJsonElement
import java.io.File
import java.security.MessageDigest
import java.util.UUID
import java.time.LocalDateTime
import java.time.format.DateTimeFormatter
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.emitAll
import kotlinx.coroutines.flow.flow
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.CompletableDeferred
import retrofit2.HttpException
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import okhttp3.MediaType.Companion.toMediaTypeOrNull
import okhttp3.MultipartBody
import okhttp3.RequestBody.Companion.toRequestBody

/** Result wrapper so screens never see raw exceptions. */
sealed interface Outcome<out T> {
    data class Ok<T>(val value: T) : Outcome<T>
    data class Err(
        val message: String,
        val offline: Boolean = false,
        /** HTTP status when the server answered, e.g. 409 conflict. */
        val httpCode: Int? = null,
    ) : Outcome<Nothing>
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
    /** Device-local wishlist storage; null in unit tests that skip it. */
    private val wishlistDao: WishlistDao? = null,
    /**
     * Delta-sync cursor persistence, keyed by cache identity.
     * Null providers (tests) mean every sync is a snapshot sync.
     */
    private val storedSyncCursor: (suspend (String?) -> String?)? = null,
    private val storeSyncCursor: (suspend (String?, String?) -> Unit)? = null,
) {
    private val _offline = MutableStateFlow(false)
    val offline: StateFlow<Boolean> = _offline.asStateFlow()

    /** Connectivity callback: show the offline banner promptly; the
     *  next successful call (or the recovery sync) clears it. */
    fun noteConnectivityLost() { _offline.value = true }

    private val _lastSyncError = MutableStateFlow<String?>(null)
    val lastSyncError: StateFlow<String?> = _lastSyncError.asStateFlow()

    /**
     * Cache reads are scope-gated: until the stored cache identity is
     * verified against the currently configured server, they emit
     * empty rather than the previous server's library. This covers
     * process death between saving new settings and clearing the
     * cache (saveServer drops the stored identity in the same edit,
     * so the mismatch is visible on the very first read), and a
     * token/server change made while a flow is already collecting is
     * handled by onServerChanged clearing the tables themselves.
     * On mismatch the gated clear runs, then live DAO emissions
     * (empty until the next sync) take over.
     */
    private fun <T> scopedRead(
        empty: T,
        source: () -> Flow<T>,
    ): Flow<T> = flow {
        if (cacheIdentity == null) {
            emitAll(source())
            return@flow
        }
        if (!cacheScopeCurrent()) {
            emit(empty)
            ensureCacheScope()
        }
        emitAll(source())
    }

    /** True only if the cache provably belongs to the configured
     *  server. Unconfigured (identity null) is never readable. */
    private suspend fun cacheScopeCurrent(): Boolean {
        val identityFn = cacheIdentity ?: return true
        val current = identityFn() ?: return false
        return storedCacheIdentity?.invoke() == current
    }

    /** Clear a mismatched cache (serialised with writes/sync apply). */
    suspend fun ensureCacheScope() {
        gate.withLock { ensureCacheScopeLocked() }
    }

    val items: Flow<List<ItemDto>> = scopedRead(emptyList()) {
        itemDao.observeAll().map { list -> list.map { it.toDto() } }
    }
    val categories: Flow<List<CategoryDto>> = scopedRead(emptyList()) {
        categoryDao.observeAll().map { list -> list.map { it.toDto() } }
    }
    val locations: Flow<List<LocationDto>> = scopedRead(emptyList()) {
        locationDao.observeAll().map { list -> list.map { it.toDto() } }
    }

    fun item(id: Long): Flow<ItemDto?> = scopedRead<ItemDto?>(null) {
        itemDao.observeById(id).map { it?.toDto() }
    }

    private suspend fun api(): InventoryApi =
        apiOverride ?: settingsOverride?.let { apiProvider.apiFor(it) } ?: apiProvider.api()

    /**
     * Identity pin for a multi-call operation (merge, import): the
     * API object and server identity captured when the operation
     * starts. Every [call] inside the pin reuses that API object —
     * never a freshly configured server — and aborts before sending
     * if the configured identity has changed, so numeric IDs from
     * one server can never be PUT/DELETEd against another. A change
     * landing after the check but before the request still sends to
     * the pinned (original) server, which is the safe direction.
     */
    @Volatile private var pinnedApi: InventoryApi? = null
    @Volatile private var pinnedIdentity: String? = null
    @Volatile private var pinDepth = 0

    private suspend fun <T> pinnedOperation(
        identity: String?,
        block: suspend () -> T,
    ): T {
        synchronized(this) {
            if (pinDepth == 0) {
                pinnedIdentity = identity
            }
            pinDepth++
        }
        try {
            if (pinnedApi == null) pinnedApi = api()
            return block()
        } finally {
            synchronized(this) {
                pinDepth--
                if (pinDepth == 0) {
                    pinnedApi = null
                    pinnedIdentity = null
                }
            }
        }
    }

    private suspend fun pinnedOrFreshApi(): InventoryApi {
        val pinned = pinnedApi ?: return api()
        if (cacheIdentity != null && cacheIdentity.invoke() != pinnedIdentity) {
            throw IllegalStateException(
                "The configured server changed during this operation, " +
                    "so it was stopped rather than sending this " +
                    "server's IDs to the new server."
            )
        }
        return pinned
    }

    private suspend fun <T> call(block: suspend (InventoryApi) -> T): Outcome<T> =
        try {
            val result = block(pinnedOrFreshApi())
            _offline.value = false
            Outcome.Ok(result)
        } catch (t: CancellationException) {
            throw t // never swallow coroutine cancellation as an "error"
        } catch (t: Throwable) {
            if (t.isNetworkFailure()) _offline.value = true
            Outcome.Err(
                t.toUserMessage(),
                offline = t.isNetworkFailure(),
                httpCode = (t as? HttpException)?.code(),
            )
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
    // Bounded, insertion-ordered: a long run of failed creates must
    // not grow this without limit. Evicting the oldest key only
    // loses retry-dedup for that long-abandoned operation.
    private val pendingIdempotencyKeys = LinkedHashMap<String, String>()

    private fun idempotencyKeyFor(fingerprint: String): String =
        synchronized(pendingIdempotencyKeys) {
            pendingIdempotencyKeys.getOrPut(fingerprint) {
                UUID.randomUUID().toString()
            }.also {
                while (pendingIdempotencyKeys.size > 64) {
                    pendingIdempotencyKeys.remove(
                        pendingIdempotencyKeys.keys.first()
                    )
                }
            }
        }

    private fun clearIdempotencyKey(fingerprint: String) {
        synchronized(pendingIdempotencyKeys) {
            pendingIdempotencyKeys.remove(fingerprint)
        }
    }

    private fun fingerprint(vararg parts: Any?): String {
        val digest = MessageDigest.getInstance("SHA-256")
            .digest(parts.joinToString("\u0000") { it?.toString() ?: "" }
                .toByteArray(Charsets.UTF_8))
        return digest.joinToString("") { "%02x".format(it.toInt() and 0xFF) }
    }

    /** Bumped by every write; a sync that fetched before a write
     *  must not apply its stale snapshot over that write. */
    @Volatile private var writeGeneration = 0L

    /**
     * Serialised write/sync-apply section. The Outcome contract is
     * total: failures in scope-checking, cache clearing or applying
     * results become Outcome.Err here, never an exception escaping
     * into a ViewModel queue (which would crash the app).
     */
    private suspend fun <T> gated(
        isWrite: Boolean = true,
        block: suspend () -> Outcome<T>,
    ): Outcome<T> = try {
        gate.withLock {
            ensureCacheScopeLocked()
            if (isWrite) writeGeneration++
            // Pin identity+API for the whole gated operation so a
            // settings change mid-operation cannot retarget later
            // calls (merge fetch -> update -> deletes) to the new
            // server; pinnedOrFreshApi aborts instead.
            pinnedOperation(cacheIdentity?.invoke()) { block() }
        }
    } catch (t: CancellationException) {
        throw t
    } catch (t: Throwable) {
        if (t.isNetworkFailure()) _offline.value = true
        Outcome.Err(
            t.toUserMessage(),
            offline = t.isNetworkFailure(),
            httpCode = (t as? HttpException)?.code(),
        )
    }

    /** A write: serialised against sync and other writes. */
    private suspend fun <T> writeCall(block: suspend (InventoryApi) -> T): Outcome<T> =
        gated { call(block) }

    /** Caller must hold [gate]. Clears every cache if the configured
     *  server identity is not the one the cache belongs to. */
    private suspend fun ensureCacheScopeLocked() {
        val identityFn = cacheIdentity ?: return
        val current = identityFn()
        val stored = storedCacheIdentity?.invoke()
        if (current != null && stored == current) return
        if (current == null && stored == null &&
            itemDao.allOnce().isEmpty() &&
            categoryDao.allOnce().isEmpty() &&
            locationDao.allOnce().isEmpty()
        ) {
            return // unconfigured and already empty: nothing to clear
        }
        // Includes stored == null (upgrade / first run / just-saved
        // new server) and current == null (server removed): a cache
        // of unknown or previous provenance is not trusted.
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
        storeSyncCursor?.invoke(cacheIdentity?.invoke(), null)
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

    // Sync coalescing: concurrent sync() callers (launch, connectivity
    // recovery, settings save, pull-to-refresh) share one run instead
    // of storming the server with parallel full syncs; a caller that
    // arrives mid-run flags one follow-up run, so a settings change
    // during a sync is still picked up before anyone is told "synced".
    private val syncStateLock = Mutex()
    private var inFlightSync: CompletableDeferred<Outcome<Unit>>? = null
    private var syncAgain = false

    /** Full refresh: every item (paged), categories, locations. */
    suspend fun sync(): Outcome<Unit> {
        val (deferred, owner) = syncStateLock.withLock {
            inFlightSync?.let {
                syncAgain = true
                it to false
            } ?: CompletableDeferred<Outcome<Unit>>()
                .also { inFlightSync = it } to true
        }
        if (!owner) return deferred.await()
        try {
            var result: Outcome<Unit>
            do {
                syncStateLock.withLock { syncAgain = false }
                result = syncOnce()
            } while (syncStateLock.withLock { syncAgain })
            deferred.complete(result)
            return result
        } catch (t: CancellationException) {
            deferred.completeExceptionally(t)
            throw t
        } catch (t: Throwable) {
            // Outcome contract is total, for waiters too.
            val err = Outcome.Err(t.toUserMessage(), offline = t.isNetworkFailure())
            _lastSyncError.value = err.message
            deferred.complete(err)
            return err
        } finally {
            syncStateLock.withLock {
                if (inFlightSync === deferred) inFlightSync = null
            }
        }
    }

    /**
     * One sync run. Fetching happens *outside* the write gate, so a
     * slow full sync no longer blocks every write behind it
     * (head-of-line); only applying the snapshot is gated. If a write
     * or a server-identity change landed while fetching, the snapshot
     * is stale and is discarded and refetched (bounded), never
     * applied over the newer state.
     */
    private suspend fun syncOnce(): Outcome<Unit> {
        repeat(3) {
            val generationAtFetch = writeGeneration
            val identityAtFetch = cacheIdentity?.invoke()
            val fetched = gated(isWrite = false) { Outcome.Ok(Unit) }
            if (fetched is Outcome.Err) {
                _lastSyncError.value = fetched.message
                return fetched
            }
            val result = call { api -> fetchSync(api, identityAtFetch) }
            when (result) {
                is Outcome.Err -> {
                    _lastSyncError.value = result.message
                    return result
                }
                is Outcome.Ok -> {
                    val fetchedSync = result.value
                    var stale = false
                    val applied = gated(isWrite = false) {
                        if (writeGeneration != generationAtFetch ||
                            cacheIdentity?.invoke() != identityAtFetch
                        ) {
                            stale = true
                        } else {
                            runInTransaction { applySync(fetchedSync) }
                            // Cursor only advances after the changes
                            // it covers are in the cache; a crash
                            // before this replays them next sync,
                            // which is idempotent.
                            storeSyncCursor?.invoke(
                                identityAtFetch, fetchedSync.nextCursor,
                            )
                        }
                        Outcome.Ok(Unit)
                    }
                    if (applied is Outcome.Err) {
                        _lastSyncError.value = applied.message
                        return applied
                    }
                    if (!stale) {
                        _lastSyncError.value = null
                        return Outcome.Ok(Unit)
                    }
                    // Stale snapshot discarded; refetch (bounded above).
                }
            }
        }
        val err = Outcome.Err(
            "The library kept changing while syncing; keeping the previous copy."
        )
        _lastSyncError.value = err.message
        return err
    }

    /** What one sync fetch produced: a snapshot, or delta pages. */
    private class FetchedSync(
        val snapshotItems: List<ItemDto>?,
        val snapshotCategories: List<CategoryDto> = emptyList(),
        val snapshotLocations: List<LocationDto> = emptyList(),
        val changes: List<com.agentic.inventory.data.dto.SyncChangeDto> =
            emptyList(),
        val nextCursor: String? = null,
    )

    /**
     * Delta sync first: with a stored cursor the server returns only
     * what changed (tombstones included); without one it returns a
     * full snapshot plus the cursor to store. An older server with
     * no /sync endpoint (404/405/501) falls back to the original
     * paged full sync — any other failure is reported, never masked
     * by silently re-downloading everything.
     */
    private suspend fun fetchSync(
        api: InventoryApi,
        identity: String?,
    ): FetchedSync {
        var cursor = storedSyncCursor?.invoke(identity)
        if (cursor != null && itemDao.allOnce().isEmpty() &&
            categoryDao.allOnce().isEmpty() &&
            locationDao.allOnce().isEmpty()
        ) {
            // Cache was wiped (e.g. destructive Room migration) but
            // the cursor survived in settings: a delta applied to an
            // empty cache would permanently miss everything older.
            // A genuinely empty library just re-snapshots cheaply.
            cursor = null
        }
        val changes = mutableListOf<com.agentic.inventory.data.dto.SyncChangeDto>()
        try {
            var pages = 0
            while (true) {
                if (++pages > MAX_SYNC_PAGES) {
                    throw IllegalStateException(
                        "The server returned too many sync pages; " +
                            "keeping the previous copy."
                    )
                }
                val page: SyncResponseDto = api.sync(since = cursor, limit = 500)
                if (page.resetRequired && page.mode != "snapshot") {
                    throw IllegalStateException(
                        "The server asked for a sync reset but sent no " +
                            "snapshot; keeping the previous copy."
                    )
                }
                if (page.mode !in setOf("snapshot", "delta")) {
                    throw IllegalStateException(
                        "The server sent an unknown sync mode; " +
                            "keeping the previous copy."
                    )
                }
                if (page.mode == "snapshot" || page.snapshot != null) {
                    val snap = page.snapshot ?: throw IllegalStateException(
                        "The server sent a snapshot sync with no snapshot; " +
                            "keeping the previous copy."
                    )
                    if (snap.items.size > MAX_SYNC_ITEMS) {
                        throw IllegalStateException(
                            "The server returned an implausible item " +
                                "count; keeping the previous copy."
                        )
                    }
                    return FetchedSync(
                        snapshotItems = snap.items,
                        snapshotCategories = snap.categories,
                        snapshotLocations = snap.locations,
                        nextCursor = page.nextCursor,
                    )
                }
                changes += page.changes
                if (changes.size > MAX_SYNC_ITEMS) {
                    throw IllegalStateException(
                        "The server returned an implausible number of " +
                            "changes; keeping the previous copy."
                    )
                }
                cursor = page.nextCursor
                if (!page.hasMore) {
                    return FetchedSync(
                        snapshotItems = null,
                        changes = changes,
                        nextCursor = cursor,
                    )
                }
                if (cursor.isNullOrBlank()) {
                    throw IllegalStateException(
                        "The server said more sync pages follow but " +
                            "sent no cursor; keeping the previous copy."
                    )
                }
            }
        } catch (e: HttpException) {
            if (e.code() == 400 && cursor != null && changes.isEmpty()) {
                // Stored cursor no longer valid (server reset /
                // pruned past it): drop it and take a snapshot once
                // instead of wedging every future sync on the 400.
                storeSyncCursor?.invoke(identity, null)
                return fetchSyncSnapshot(api)
            }
            if (e.code() !in setOf(404, 405, 501)) throw e
            // Older server without delta sync: full paged sync below.
        }
        return fetchFullSync(api)
    }

    /** Snapshot sync with no cursor (invalid-cursor recovery). */
    private suspend fun fetchSyncSnapshot(api: InventoryApi): FetchedSync {
        val page: SyncResponseDto = api.sync(since = null, limit = 500)
        val snap = page.snapshot ?: throw IllegalStateException(
            "The server sent a snapshot sync with no snapshot; " +
                "keeping the previous copy."
        )
        if (snap.items.size > MAX_SYNC_ITEMS) {
            throw IllegalStateException(
                "The server returned an implausible item count; " +
                    "keeping the previous copy."
            )
        }
        return FetchedSync(
            snapshotItems = snap.items,
            snapshotCategories = snap.categories,
            snapshotLocations = snap.locations,
            nextCursor = page.nextCursor,
        )
    }

    /** Original full sync: stable title-sorted paging, torn-copy safe. */
    private suspend fun fetchFullSync(api: InventoryApi): FetchedSync {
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
                if (page.total < 0 || page.total > MAX_SYNC_ITEMS ||
                    page.items.size > 500
                ) {
                    throw IllegalStateException(
                        "The server returned an implausible item " +
                            "count; keeping the previous copy."
                    )
                }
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
        return FetchedSync(
            snapshotItems = items,
            snapshotCategories = api.categories(),
            snapshotLocations = api.locations(),
            nextCursor = null,
        )
    }

    private inline fun <reified T> decodeChange(
        change: com.agentic.inventory.data.dto.SyncChangeDto,
    ): T {
        val data = change.data ?: throw IllegalStateException(
            "The server sent a ${change.entity} change with no data; " +
                "keeping the previous copy."
        )
        return try {
            ApiJson.decodeFromJsonElement<T>(data)
        } catch (e: Exception) {
            throw IllegalStateException(
                "The server sent a malformed ${change.entity} change; " +
                    "keeping the previous copy.", e,
            )
        }
    }

    /** Apply a fetched sync inside the caller's transaction. */
    private suspend fun applySync(fetched: FetchedSync) {
        val snapshot = fetched.snapshotItems
        if (snapshot != null) {
            // One transaction across all three tables, each
            // replaceAll writing only changed rows.
            itemDao.replaceAll(snapshot.map { ItemEntity.fromDto(it) })
            categoryDao.replaceAll(
                fetched.snapshotCategories.map { CategoryEntity.fromDto(it) }
            )
            locationDao.replaceAll(
                fetched.snapshotLocations.map { LocationEntity.fromDto(it) }
            )
            return
        }
        // Delta: apply in server order. Item upserts carry tags,
        // photo ids and the active loan; loan/photo changes also
        // patch the cached item row so the library stays correct
        // without refetching the item.
        val itemsById = itemDao.allOnce().associateBy { it.id }.toMutableMap()
        suspend fun putItem(entity: ItemEntity) {
            itemsById[entity.id] = entity
            itemDao.upsert(entity)
        }
        for (change in fetched.changes) {
            when (change.entity) {
                "item" -> if (change.action == "delete") {
                    itemsById.remove(change.id)
                    itemDao.delete(change.id)
                } else {
                    val dto = decodeChange<ItemDto>(change)
                    if (dto.id != change.id) throw IllegalStateException(
                        "The server sent a mismatched item change; " +
                            "keeping the previous copy."
                    )
                    putItem(ItemEntity.fromDto(dto))
                }
                "category" -> if (change.action == "delete") {
                    categoryDao.delete(change.id)
                    itemDao.clearCategory(change.id)
                    itemsById.replaceAll { _, e ->
                        if (e.categoryId == change.id) {
                            e.copy(categoryId = null, categoryName = null)
                        } else e
                    }
                } else {
                    val dto = decodeChange<CategoryDto>(change)
                    if (dto.id != change.id) throw IllegalStateException(
                        "The server sent a mismatched category change; " +
                            "keeping the previous copy."
                    )
                    categoryDao.upsert(CategoryEntity.fromDto(dto))
                    itemDao.renameCategory(dto.id, dto.name)
                    itemsById.replaceAll { _, e ->
                        if (e.categoryId == dto.id) e.copy(categoryName = dto.name) else e
                    }
                }
                "location" -> if (change.action == "delete") {
                    locationDao.delete(change.id)
                    locationDao.clearParent(change.id)
                    itemDao.clearLocation(change.id)
                    itemsById.replaceAll { _, e ->
                        if (e.locationId == change.id) {
                            e.copy(locationId = null, locationName = null)
                        } else e
                    }
                } else {
                    val dto = decodeChange<LocationDto>(change)
                    if (dto.id != change.id) throw IllegalStateException(
                        "The server sent a mismatched location change; " +
                            "keeping the previous copy."
                    )
                    locationDao.upsert(LocationEntity.fromDto(dto))
                    itemDao.renameLocation(dto.id, dto.name)
                    itemsById.replaceAll { _, e ->
                        if (e.locationId == dto.id) e.copy(locationName = dto.name) else e
                    }
                }
                "loan" -> {
                    val loan = if (change.action == "delete") null else {
                        decodeChange<LoanDto>(change).also {
                            if (it.id != change.id) throw IllegalStateException(
                                "The server sent a mismatched loan change; " +
                                    "keeping the previous copy."
                            )
                        }
                    }
                    val itemId = loan?.itemId
                        ?: itemsById.values.firstOrNull { it.loanId == change.id }?.id
                    val cached = itemId?.let { itemsById[it] }
                    if (cached != null) {
                        putItem(
                            if (loan != null && loan.returnedAt == null) {
                                cached.copy(
                                    loanId = loan.id,
                                    loanBorrower = loan.borrower,
                                    loanedAt = loan.loanedAt,
                                    loanDueAt = loan.dueAt,
                                )
                            } else {
                                cached.copy(
                                    loanId = null, loanBorrower = null,
                                    loanedAt = null, loanDueAt = null,
                                )
                            }
                        )
                    }
                }
                "photo" -> {
                    val photo = if (change.action == "delete") null else {
                        decodeChange<PhotoDto>(change).also {
                            if (it.id != change.id) throw IllegalStateException(
                                "The server sent a mismatched photo change; " +
                                    "keeping the previous copy."
                            )
                        }
                    }
                    val itemId = photo?.itemId
                        ?: itemsById.values.firstOrNull {
                            change.id in it.photoIds
                        }?.id
                    val cached = itemId?.let { itemsById[it] }
                    if (cached != null) {
                        val ids = if (photo != null) {
                            (cached.photoIds + change.id).distinct()
                        } else {
                            cached.photoIds - change.id
                        }
                        if (ids != cached.photoIds) {
                            putItem(cached.copy(photoIds = ids))
                        }
                    }
                }
                // "tag" changes need no cache work: tags live on the
                // item rows, and item_tags writes arrive as item
                // upserts. Unknown entities abort the sync rather
                // than advancing the cursor past data this client
                // cannot apply (which would diverge permanently).
                "tag" -> Unit
                else -> throw IllegalStateException(
                    "The server sent an unknown sync entity " +
                        "'${change.entity}'; keeping the previous copy."
                )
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
        // Retry dedup is by idempotency key only (the server honours
        // it): a retried create replays instead of duplicating, while
        // deliberately adding a second copy with the same barcode and
        // title is a real new item and must not be silently folded
        // into the first. (Process death between send and retry loses
        // the in-memory key and can duplicate; that is preferable to
        // never being able to own two copies.)
        val clean = body.copy(expectedUpdatedAt = null)
        val fp = fingerprint("createItem", clean)
        val dto = api.createItem(clean, idempotencyKeyFor(fp))
        // Success or server replay of our earlier attempt: either way
        // this logical create is done and its key must not be reused.
        clearIdempotencyKey(fp)
        itemDao.upsert(ItemEntity.fromDto(dto))
        dto
    }

    /**
     * Update with optimistic concurrency: [expectedUpdatedAt] is the
     * updated_at the edit form was initialised from; the server 409s
     * if the item changed since, so a stale form cannot overwrite a
     * newer edit. Null keeps the old unconditional behaviour for
     * callers with no base version.
     */
    suspend fun updateItem(
        id: Long,
        body: ItemUpsertDto,
        expectedUpdatedAt: String? = null,
    ): Outcome<ItemDto> = writeCall { api ->
        val dto = api.updateItem(
            id, body.copy(expectedUpdatedAt = expectedUpdatedAt)
        )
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
        // Idempotency-key dedup only. A same-name category with
        // different details is the server's call (it 409s: names are
        // unique), never silently folded into the existing row with
        // the new details dropped.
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
            // Cached items carry the old category name; rename it
            // locally instead of a full sync behind the write gate.
            itemDao.renameCategory(id, dto.name)
            dto
        }

    suspend fun deleteCategory(id: Long, force: Boolean = false): Outcome<Unit> = writeCall { api ->
        api.deleteCategory(id, force = if (force) true else null)
        categoryDao.delete(id)
        if (force) itemDao.clearCategory(id)
    }

    /**
     * Import external candidates (Steam/Goodreads/Discogs/Trakt/CSV).
     * De-duplication is by the stable source tag stored on each
     * imported item (e.g. "steam:730"), so re-running an import
     * skips what is already there instead of duplicating it; an
     * ISBN/barcode match also skips. Categories are created when
     * missing. Covers are downloaded from the source CDN,
     * re-encoded through [PhotoProcessing] (EXIF/metadata stripped,
     * orientation applied — a downloaded cover is third-party bytes
     * and must not carry its metadata onto the server), and
     * uploaded as the item's photo; a failed cover never fails the
     * item.
     *
     * The dedupe snapshot is never taken from the scoped cache
     * flows: on a scope mismatch those emit empty first, which
     * would dedupe against nothing and duplicate the whole import.
     * Instead this syncs first (aborting if the sync fails, rather
     * than guessing), then reads the DAOs directly, and pins the
     * server identity for the whole run: if the configured server
     * changes mid-import the run stops instead of writing the rest
     * of one library into another.
     */
    suspend fun importCandidates(
        candidates: List<ImportCandidate>,
        importerHttp: ImporterHttp = ImporterHttp(),
    ): Outcome<ImportResult> {
        if (candidates.size > MAX_IMPORT_CANDIDATES) {
            return Outcome.Err(
                "That import has ${candidates.size} items, over the " +
                    "$MAX_IMPORT_CANDIDATES-item safety limit. Split it " +
                    "and import in parts."
            )
        }
        when (val sync = sync()) {
            is Outcome.Err -> return Outcome.Err(
                "Sync before import failed, so nothing was imported: " +
                    sync.message,
                offline = sync.offline, httpCode = sync.httpCode,
            )
            is Outcome.Ok -> Unit
        }
        val identity = cacheIdentity?.invoke()
        val existing = itemDao.allOnce().map { it.toDto() }
        val seenTags = existing.flatMap { it.tags }.map { it.lowercase() }.toMutableSet()
        // Equivalent code forms dedupe too: ISBN-10 vs 13, UPC-A vs
        // EAN-13, UPC-E expansion (same equivalence as duplicates).
        val seenCodes = existing
            .flatMap { listOfNotNull(it.isbn, it.barcode) }
            .flatMap { Barcode.equivalentCodes(it) }
            .toMutableSet()
        val categoryIds = categoryDao.allOnce()
            .associate { it.name.lowercase() to it.id }.toMutableMap()
        var created = 0
        var skipped = 0
        var failed = 0
        var covers = 0
        // Pin for the whole import: each create/category/photo call
        // reuses this server's API and aborts if settings change,
        // instead of importing the rest into the new server.
        return pinnedOperation(identity) {
        for (candidate in candidates) {
            if (cacheIdentity?.invoke() != identity) {
                return@pinnedOperation Outcome.Err(
                    "The configured server changed during the import, " +
                        "so it stopped after $created added, $skipped " +
                        "already present, $failed failed. Re-run the " +
                        "import against the new server if that is what " +
                        "you want; already-imported items are skipped."
                )
            }
            val candidateCodes = listOfNotNull(
                candidate.isbn, candidate.barcode,
            ).flatMap { Barcode.equivalentCodes(it) }
            if (candidate.dedupeTag.lowercase() in seenTags ||
                candidateCodes.any { it in seenCodes }
            ) {
                skipped++
                continue
            }
            val categoryId = categoryIds[candidate.category.lowercase()] ?: run {
                when (val r = createCategory(CategoryUpsertDto(candidate.category))) {
                    is Outcome.Ok -> r.value.id.also {
                        categoryIds[candidate.category.lowercase()] = it
                    }
                    is Outcome.Err -> null
                }
            }
            val body = ItemUpsertDto(
                title = candidate.title,
                creator = candidate.creator,
                categoryId = categoryId,
                format = candidate.format,
                platform = candidate.platform,
                barcode = candidate.barcode,
                isbn = candidate.isbn,
                notes = candidate.notes,
                rating = candidate.rating,
                tags = (candidate.tags + candidate.dedupeTag).distinct(),
            )
            when (val r = createItem(body)) {
                is Outcome.Err -> failed++
                is Outcome.Ok -> {
                    created++
                    seenTags += candidate.dedupeTag.lowercase()
                    seenCodes += candidateCodes
                    val cover = candidate.coverUrl?.let { importerHttp.downloadCover(it) }
                    // Re-encode before upload: strips EXIF/XMP/GIF
                    // comment metadata and applies orientation, the
                    // same treatment picked/camera photos get. A
                    // cover that cannot be processed is skipped,
                    // never uploaded raw.
                    val processed = cover?.let { (bytes, _) ->
                        withContext(Dispatchers.Default) {
                            PhotoProcessing.process(bytes).getOrNull()
                        }
                    }
                    if (processed != null &&
                        uploadPhoto(
                            r.value.id, processed.bytes,
                            "${candidate.source}-${processed.name}",
                            processed.mime,
                        ) is Outcome.Ok
                    ) {
                        covers++
                    }
                }
            }
        }
        Outcome.Ok(ImportResult(created, skipped, failed, covers))
        }
    }

    suspend fun createLocation(body: LocationUpsertDto): Outcome<LocationDto> = writeCall { api ->
        // Idempotency-key dedup only: two locations may legitimately
        // share a name and parent (two "Shelf 1"s), and changed notes
        // on a retry must not be silently dropped.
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
            itemDao.renameLocation(id, dto.name)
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

    /** Server reads that bypass the cache still clear a mismatched
     *  cache first, so no screen can mix the previous server's cached
     *  library with this server's live data. */
    private suspend fun <T> scopedCall(block: suspend (InventoryApi) -> T): Outcome<T> {
        if (cacheIdentity != null && !cacheScopeCurrent()) {
            val cleared = gated(isWrite = false) { Outcome.Ok(Unit) }
            if (cleared is Outcome.Err) return cleared
        }
        return call(block)
    }

    suspend fun tags(): Outcome<List<TagDto>> = scopedCall { it.tags() }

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
            // Idempotency-key dedup only: a retry replays on the
            // server, while re-lending to the same borrower with a
            // changed due date/notes gets the server's honest 409
            // ("already on loan") instead of silently keeping the
            // old loan details.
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

    suspend fun activeLoans(): Outcome<List<LoanDto>> = scopedCall { api ->
        // Server defaults to limit=1000; page explicitly so a larger
        // loan list is never silently truncated — but cap the total
        // so a broken endpoint cannot page forever.
        val all = mutableListOf<LoanDto>()
        var offset = 0
        while (true) {
            val page = api.loans(active = true, limit = 1000, offset = offset)
            if (page.size > 1000 || all.size + page.size > MAX_SYNC_ITEMS) {
                throw IllegalStateException(
                    "The server returned an implausible loan count."
                )
            }
            all += page
            offset += page.size
            if (page.size < 1000) break
        }
        all.distinctBy { it.id }
    }

    suspend fun stats(): Outcome<StatsDto> = scopedCall { it.stats() }

    /**
     * Download an export to [destDir]; returns the written file.
     *
     * Scope-gated and identity-pinned like every other server
     * read: a mismatched cache is cleared first, and if the
     * configured server changes while the export downloads, the
     * file is discarded rather than published — an export must
     * never silently be a different server's library than the one
     * on screen. The download is size-capped, and only the newest
     * export is kept in [destDir]: exports are plaintext copies of
     * the whole inventory, so they must not accumulate in the
     * cache directory one per tap. (The share sheet for the
     * previous export cannot still be open: exports run through
     * the Settings action queue.)
     */
    suspend fun export(format: String, destDir: File): Outcome<File> {
        if (format != "json" && format != "csv") {
            return Outcome.Err("Export format must be json or csv.")
        }
        val identity = cacheIdentity?.invoke()
        return scopedCall { api ->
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
                            val buffer = ByteArray(64 * 1024)
                            var total = 0L
                            while (true) {
                                val read = input.read(buffer)
                                if (read < 0) break
                                total += read
                                if (total > MAX_EXPORT_BYTES) {
                                    throw IllegalStateException(
                                        "That export is over the " +
                                            "${MAX_EXPORT_BYTES / (1024 * 1024)} MiB " +
                                            "safety limit; refusing to write it."
                                    )
                                }
                                out.write(buffer, 0, read)
                            }
                            out.flush()
                        }
                    }
                    if (cacheIdentity?.invoke() != identity) {
                        throw IllegalStateException(
                            "The configured server changed while " +
                                "exporting, so the export was discarded. " +
                                "Export again from the new server if " +
                                "that is what you want."
                        )
                    }
                    check(temp.renameTo(file)) { "Couldn't finish the export file." }
                } catch (t: Throwable) {
                    temp.delete()
                    throw t
                }
                // Keep only the export just written (see above).
                destDir.listFiles { f ->
                    f.isFile && f != file &&
                        (f.name.startsWith("agentic-inventory-") ||
                            (f.name.startsWith(".export-") &&
                                f.name.endsWith(".tmp")))
                }?.forEach { it.delete() }
                file
            }
        }
    }

    /** Identity of the currently configured server+token, if any. */
    suspend fun currentCacheIdentity(): String? = cacheIdentity?.invoke()

    /**
     * Is [loanId] still the active loan on [itemId] in the cache?
     * Null when the cache cannot answer (scope mismatch / server
     * changed): callers must not read that as "returned". Reading
     * the scoped [items] flow's first emission here was a bug: on
     * a scope mismatch it emits empty, which looked exactly like
     * "loan gone" and suppressed valid reminders.
     */
    suspend fun cachedLoanStillOut(loanId: Long, itemId: Long): Boolean? {
        if (!cacheScopeCurrent()) return null
        val item = itemDao.allOnce().firstOrNull { it.id == itemId }
            ?: return null
        return item.loanId == loanId
    }

    /**
     * Active loans from the cache (for reminder scheduling), or
     * null when the cache scope cannot be proven current — the
     * caller must then leave existing alarms alone rather than
     * scheduling from an empty/foreign library.
     */
    suspend fun cachedActiveLoans(): List<LoanDto>? {
        if (!cacheScopeCurrent()) return null
        return itemDao.allOnce().mapNotNull { entity ->
            entity.toDto().activeLoan?.copy(itemTitle = entity.title)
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
                if (page.total < 0 || page.total > MAX_SYNC_ITEMS ||
                    page.items.size > 500
                ) {
                    throw IllegalStateException(
                        "The server returned an implausible item count."
                    )
                }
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
        // Cache only if it provably belongs to the configured server;
        // a previous server's cache must not answer for this one.
        if (cacheScopeCurrent()) {
            // Exact cache hit first, then an equivalence scan (stored
            // codes may be hyphenated or in the other ISBN form, which
            // an exact SQL match misses).
            itemDao.findByCode(normalised)?.let { return Outcome.Ok(it.toDto()) }
            // Equivalence scan over the id+codes projection only:
            // loading every full row (notes, tags, photos) per
            // batch-scan lookup was O(library) heavy rows each time.
            val equivalents = Barcode.equivalentCodes(normalised, format)
            val matchId = itemDao.allCodes().firstOrNull { row ->
                listOfNotNull(row.barcode, row.isbn).any { stored ->
                    Barcode.equivalentCodes(stored).any { it in equivalents } ||
                        stored.trim().equals(normalised, ignoreCase = true)
                }
            }?.id
            if (matchId != null) {
                itemDao.byId(matchId)?.let { return Outcome.Ok(it.toDto()) }
            }
        }
        return scopedCall { api -> findOnServer(api, normalised) }
    }

    /**
     * Merge [duplicateIds] into [keeperId]: write the merged record
     * (keeper wins, blanks filled, tags unioned, notes kept), then
     * delete the duplicates. Refused — before any write — when a
     * duplicate has photos or an active loan, because deleting it
     * would cascade-delete them with no API to move them. If a
     * delete fails after the merged write, the error says so; the
     * merged record is already saved and re-running is safe.
     *
     * Keeper and duplicates are re-read from the server inside the
     * write gate, never taken from the cache: the scoped cache
     * flow emits empty on a scope mismatch (which read as "item
     * gone"), and a stale cache could miss a photo or loan a
     * duplicate gained since the last sync — exactly the data the
     * blocker check exists to protect. The merged body and the
     * optimistic-concurrency version therefore always come from
     * the server's current records.
     */
    suspend fun mergeDuplicates(
        keeperId: Long,
        duplicateIds: List<Long>,
    ): Outcome<ItemDto> {
        val dupeIds = duplicateIds.distinct().filter { it != keeperId }
        if (dupeIds.isEmpty()) return Outcome.Err("Nothing to merge.")
        return gated {
            // Fetch authoritative records first; any failure (gone,
            // offline) aborts before a single write.
            val fetched = call { api ->
                val keeper = api.item(keeperId)
                val dupes = dupeIds.map { api.item(it) }
                // Returned-loan history cascades on delete too, and
                // ItemDto only carries the active loan: check the
                // full loan list for any loan on a duplicate.
                val dupeIdSet = dupeIds.toSet()
                var offset = 0
                var historyTitle: String? = null
                while (historyTitle == null) {
                    val page = api.loans(limit = 1000, offset = offset)
                    if (page.size > 1000) {
                        throw IllegalStateException(
                            "The server returned an implausible loan count."
                        )
                    }
                    historyTitle = page.firstOrNull {
                        it.itemId in dupeIdSet && it.returnedAt != null
                    }?.let { loan ->
                        dupes.firstOrNull { it.id == loan.itemId }?.title
                            ?: loan.itemTitle
                    }
                    offset += page.size
                    if (page.size < 1000) break
                }
                Triple(keeper, dupes, historyTitle)
            }
            when (fetched) {
                is Outcome.Err -> Outcome.Err(
                    if (fetched.httpCode == 404) {
                        "One of those items is no longer in the " +
                            "library; sync and try again."
                    } else {
                        fetched.message
                    },
                    offline = fetched.offline,
                    httpCode = fetched.httpCode,
                )
                is Outcome.Ok -> {
                    val (keeper, dupes, historyTitle) = fetched.value
                    val blocker = Duplicates.mergeBlocker(keeper, dupes)
                        ?: historyTitle?.let {
                            "\u201c$it\u201d has returned-loan history " +
                                "that would be deleted with it. Keep " +
                                "that copy as the main record instead."
                        }
                    if (blocker != null) {
                        // Refresh the cache rows we just read so the
                        // UI shows why (the photo/loan that blocks).
                        itemDao.upsert(ItemEntity.fromDto(keeper))
                        dupes.forEach { itemDao.upsert(ItemEntity.fromDto(it)) }
                        Outcome.Err(blocker)
                    } else {
                        val body = Duplicates.mergedBody(keeper, dupes)
                        when (val updated = call { api ->
                            val dto = api.updateItem(
                                keeperId,
                                body.copy(expectedUpdatedAt = keeper.updatedAt),
                            )
                            itemDao.upsert(ItemEntity.fromDto(dto))
                            dto
                        }) {
                            is Outcome.Err -> updated
                            is Outcome.Ok -> {
                                var failure: Outcome.Err? = null
                                for (dupe in dupes) {
                                    val deleted = call { api ->
                                        api.deleteItem(dupe.id)
                                        itemDao.delete(dupe.id)
                                    }
                                    if (deleted is Outcome.Err) {
                                        failure = Outcome.Err(
                                            "Merged into \u201c${keeper.title}\u201d, but " +
                                                "deleting \u201c${dupe.title}\u201d failed: " +
                                                deleted.message,
                                            offline = deleted.offline,
                                            httpCode = deleted.httpCode,
                                        )
                                        break
                                    }
                                }
                                failure ?: updated
                            }
                        }
                    }
                }
            }
        }
    }

    // ---- Wishlist (device-local; see WishlistEntity) ----

    val wishlist: Flow<List<WishlistEntity>> =
        wishlistDao?.observeAll() ?: MutableStateFlow(emptyList())

    suspend fun saveWishlistItem(item: WishlistEntity): Outcome<Long> {
        val dao = wishlistDao
            ?: return Outcome.Err("Wishlist storage is unavailable.")
        if (item.title.isBlank()) {
            return Outcome.Err("Give the wishlist item a title.")
        }
        if ((item.targetPriceCents ?: 0) < 0 ||
            (item.currentPriceCents ?: 0) < 0
        ) {
            return Outcome.Err("Wishlist prices cannot be negative.")
        }
        return try {
            Outcome.Ok(
                dao.upsert(
                    item.copy(
                        title = item.title.trim().take(500),
                        creator = item.creator?.trim()
                            ?.takeIf { it.isNotEmpty() }?.take(500),
                        barcode = item.barcode?.trim()
                            ?.takeIf { it.isNotEmpty() }?.take(64),
                        shop = item.shop?.trim()
                            ?.takeIf { it.isNotEmpty() }?.take(500),
                        notes = item.notes?.trim()
                            ?.takeIf { it.isNotEmpty() }?.take(10_000),
                        createdAt = item.createdAt
                            ?: java.time.LocalDate.now().toString(),
                    )
                )
            )
        } catch (t: CancellationException) {
            throw t
        } catch (t: Throwable) {
            Outcome.Err(t.toUserMessage())
        }
    }

    suspend fun deleteWishlistItem(id: Long): Outcome<Unit> {
        val dao = wishlistDao
            ?: return Outcome.Err("Wishlist storage is unavailable.")
        return try {
            dao.delete(id)
            Outcome.Ok(Unit)
        } catch (t: CancellationException) {
            throw t
        } catch (t: Throwable) {
            Outcome.Err(t.toUserMessage())
        }
    }

    companion object {
        const val MAX_PHOTO_BYTES = 10 * 1024 * 1024
        /** Safety cap on one import run (a home library, not a census). */
        const val MAX_IMPORT_CANDIDATES = 20_000
        /** Safety cap on one export download. */
        const val MAX_EXPORT_BYTES = 256L * 1024 * 1024
        /** Sanity cap on sync paging (a home inventory, not a census). */
        const val MAX_SYNC_ITEMS = 200_000L
        const val MAX_SYNC_PAGES = 1_000
        val ALLOWED_PHOTO_MIMES = setOf(
            "image/jpeg", "image/png", "image/gif", "image/webp",
        )

        private fun duplicateCodeCounts(items: List<ItemDto>): List<Int> =
            items.mapNotNull { item ->
                listOfNotNull(item.barcode, item.isbn)
                    .firstOrNull { it.isNotBlank() }
                    ?.let { code ->
                        Barcode.equivalentCodes(code)
                            .maxWithOrNull(
                                compareBy<String> { it.length }
                                    .thenBy { it }
                            ) ?: code
                    }
            }.groupingBy { it }.eachCount().values.toList()

        /** Local stats from cached items, for offline display (labelled in UI). */
        fun statsFromCache(items: List<ItemDto>): StatsDto {
            fun byName(pick: (ItemDto) -> String?): List<CountByNameDto> =
                items.groupingBy { pick(it)?.takeIf { v -> v.isNotBlank() } ?: "Unknown" }
                    .eachCount().entries
                    .map { CountByNameDto(null, it.key, it.value.toLong()) }
                    .sortedWith(
                        compareByDescending<CountByNameDto> { it.count }
                            .thenBy { it.name.lowercase() }
                    )
            val priced = items.mapNotNull { it.purchasePriceCents }
                .filter { it >= 0 }
            val rated = items.mapNotNull { it.rating }
                .filter { it in 1..5 }
            val now = java.time.LocalDate.now()
            fun addedWithin(days: Long): Long = items.count { item ->
                val created = item.createdAt?.take(10)?.let {
                    runCatching { java.time.LocalDate.parse(it) }.getOrNull()
                }
                // Future-dated rows (clock skew/import) are not
                // "added in the last N days" yet.
                created != null && !created.isBefore(now.minusDays(days)) &&
                    !created.isAfter(now)
            }.toLong()
            val activeLoans = items.mapNotNull { it.activeLoan }
            val duplicateCounts = duplicateCodeCounts(items)
            return StatsDto(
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
                totalValueCents = priced.fold(0L) { acc, cents ->
                    // Saturate rather than wrap on absurd server data.
                    if (Long.MAX_VALUE - acc < cents) Long.MAX_VALUE
                    else acc + cents
                },
                activeLoans = activeLoans.size.toLong(),
                byTag = items.flatMap { it.tags }
                    .groupingBy { it }.eachCount().entries
                    .map { CountByNameDto(null, it.key, it.value.toLong()) }
                    .sortedByDescending { it.count },
                byFormat = byName { it.format },
                byPlatform = byName { it.platform },
                byCondition = byName { it.condition },
                byPurchaseYear = items
                    .mapNotNull {
                        it.purchaseDate?.take(4)?.takeIf { y ->
                            y.length == 4 && y.all { c -> c.isDigit() }
                        }
                    }
                    .groupingBy { it }.eachCount().entries
                    .map { CountByNameDto(null, it.key, it.value.toLong()) }
                    .sortedBy { it.name },
                topCreators = items.mapNotNull { it.creator?.takeIf { c -> c.isNotBlank() } }
                    .groupingBy { it }.eachCount().entries
                    .map { CountByNameDto(null, it.key, it.value.toLong()) }
                    .sortedByDescending { it.count }.take(20),
                ratings = RatingsStatsDto(
                    rated = rated.size.toLong(),
                    unrated = (items.size - rated.size).toLong(),
                    average = rated.takeIf { it.isNotEmpty() }?.average(),
                    distribution = rated.groupingBy { it }.eachCount().entries
                        .map { RatingBucketDto(it.key, it.value.toLong()) }
                        .sortedBy { it.rating },
                ),
                value = ValueStatsDto(
                    pricedItems = priced.size.toLong(),
                    unpricedItems = (items.size - priced.size).toLong(),
                    minCents = priced.minOrNull(),
                    maxCents = priced.maxOrNull(),
                    averageCents = priced.takeIf { it.isNotEmpty() }
                        ?.average(),
                ),
                completeness = CompletenessStatsDto(
                    withoutPhoto = items.count { it.photoIds.isEmpty() }.toLong(),
                    withoutLocation = items.count { it.locationId == null }.toLong(),
                    withoutCategory = items.count { it.categoryId == null }.toLong(),
                    withoutBarcodeOrIsbn = items.count {
                        it.barcode.isNullOrBlank() && it.isbn.isNullOrBlank()
                    }.toLong(),
                    photos = items.sumOf { it.photoIds.size }.toLong(),
                    // Canonical equivalent form, so ISBN-10/13 and
                    // UPC-A/EAN-13 pairs count as duplicates here
                    // too (computed once, used for both figures).
                    duplicateBarcodeGroups = duplicateCounts
                        .count { it > 1 }.toLong(),
                    duplicateBarcodeItems = duplicateCounts
                        .filter { it > 1 }.sum().toLong(),
                ),
                added = AddedStatsDto(
                    last30Days = addedWithin(30),
                    last90Days = addedWithin(90),
                    last365Days = addedWithin(365),
                ),
                loans = LoanStatsDto(
                    active = activeLoans.size.toLong(),
                    overdue = activeLoans.count {
                        com.agentic.inventory.util.LoanDue.state(it) ==
                            com.agentic.inventory.util.LoanDueState.OVERDUE
                    }.toLong(),
                    dueNext7Days = activeLoans.count { loan ->
                        val due = com.agentic.inventory.util.LoanDue.dueDate(loan)
                        due != null && !due.isBefore(now) &&
                            !due.isAfter(now.plusDays(7))
                    }.toLong(),
                ),
            )
        }
    }
}

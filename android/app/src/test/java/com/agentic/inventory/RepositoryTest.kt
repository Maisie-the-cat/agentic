package com.agentic.inventory

import com.agentic.inventory.data.api.ApiProvider
import com.agentic.inventory.data.api.InventoryApi
import com.agentic.inventory.data.api.ServerSettings
import com.agentic.inventory.data.db.CategoryDao
import com.agentic.inventory.data.db.CategoryEntity
import com.agentic.inventory.data.db.ItemDao
import com.agentic.inventory.data.db.ItemEntity
import com.agentic.inventory.data.db.LocationDao
import com.agentic.inventory.data.db.LocationEntity
import com.agentic.inventory.data.dto.CategoryDto
import com.agentic.inventory.data.dto.CategoryUpsertDto
import com.agentic.inventory.data.dto.HealthDto
import com.agentic.inventory.data.dto.ItemDto
import com.agentic.inventory.data.dto.ItemListDto
import com.agentic.inventory.data.dto.ItemUpsertDto
import com.agentic.inventory.data.dto.LoanCreateDto
import com.agentic.inventory.data.dto.LoanDto
import com.agentic.inventory.data.dto.LocationDto
import com.agentic.inventory.data.dto.LocationUpsertDto
import com.agentic.inventory.data.dto.PhotoDto
import com.agentic.inventory.data.dto.StatsDto
import com.agentic.inventory.data.dto.SyncChangeDto
import com.agentic.inventory.data.dto.SyncResponseDto
import com.agentic.inventory.data.dto.SyncSnapshotDto
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.encodeToJsonElement
import com.agentic.inventory.data.dto.TagCreateDto
import com.agentic.inventory.data.dto.TagDto
import com.agentic.inventory.data.repository.InventoryRepository
import com.agentic.inventory.data.repository.Outcome
import com.agentic.inventory.data.importers.ImportCandidate
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import com.agentic.inventory.viewmodels.LibraryFilter
import com.agentic.inventory.viewmodels.LibraryViewModel
import com.agentic.inventory.viewmodels.SortOrder
import java.io.IOException
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.take
import kotlinx.coroutines.flow.toList
import kotlinx.coroutines.test.runTest
import okhttp3.MultipartBody
import okhttp3.ResponseBody
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

// ---------- Fakes ----------

private class FakeItemDao : ItemDao {
    val state = MutableStateFlow<List<ItemEntity>>(emptyList())
    override fun observeAll(): Flow<List<ItemEntity>> = state
    override fun observeById(id: Long): Flow<ItemEntity?> =
        state.map { list -> list.firstOrNull { it.id == id } }
    override suspend fun findByCode(code: String): ItemEntity? =
        state.value.firstOrNull { it.barcode == code || it.isbn == code }
    override suspend fun upsertAll(items: List<ItemEntity>) {
        state.value = (state.value.filterNot { old -> items.any { it.id == old.id } } + items)
    }
    override suspend fun upsert(item: ItemEntity) = upsertAll(listOf(item))
    override suspend fun delete(id: Long) { state.value = state.value.filterNot { it.id == id } }
    override suspend fun clearCategory(id: Long) {
        state.value = state.value.map {
            if (it.categoryId == id) it.copy(categoryId = null, categoryName = "") else it
        }
    }
    override suspend fun clearLocation(id: Long) {
        state.value = state.value.map {
            if (it.locationId == id) it.copy(locationId = null, locationName = "") else it
        }
    }
    override suspend fun renameCategory(id: Long, name: String) {
        state.value = state.value.map {
            if (it.categoryId == id) it.copy(categoryName = name) else it
        }
    }
    override suspend fun renameLocation(id: Long, name: String) {
        state.value = state.value.map {
            if (it.locationId == id) it.copy(locationName = name) else it
        }
    }
    override suspend fun clear() { state.value = emptyList() }
    override suspend fun allOnce(): List<ItemEntity> = state.value
    override suspend fun allCodes() = state.value
        .filter { it.barcode != null || it.isbn != null }
        .map { com.agentic.inventory.data.db.ItemCodeRow(it.id, it.barcode, it.isbn) }
    override suspend fun byId(id: Long): ItemEntity? =
        state.value.firstOrNull { it.id == id }
    override suspend fun deleteByIds(ids: List<Long>) {
        state.value = state.value.filterNot { it.id in ids }
    }
    override suspend fun replaceAll(items: List<ItemEntity>) { state.value = items }
}

private class FakeCategoryDao : CategoryDao {
    val state = MutableStateFlow<List<CategoryEntity>>(emptyList())
    override fun observeAll(): Flow<List<CategoryEntity>> = state
    override suspend fun upsertAll(items: List<CategoryEntity>) { state.value = items }
    override suspend fun upsert(item: CategoryEntity) {
        state.value = state.value.filterNot { it.id == item.id } + item
    }
    override suspend fun delete(id: Long) {
        state.value = state.value.filterNot { it.id == id }
    }
    override suspend fun clear() { state.value = emptyList() }
    override suspend fun allOnce(): List<CategoryEntity> = state.value
    override suspend fun deleteByIds(ids: List<Long>) {
        state.value = state.value.filterNot { it.id in ids }
    }
    override suspend fun replaceAll(items: List<CategoryEntity>) { state.value = items }
}

private class FakeLocationDao : LocationDao {
    val state = MutableStateFlow<List<LocationEntity>>(emptyList())
    override fun observeAll(): Flow<List<LocationEntity>> = state
    override suspend fun upsertAll(items: List<LocationEntity>) { state.value = items }
    override suspend fun upsert(item: LocationEntity) {
        state.value = state.value.filterNot { it.id == item.id } + item
    }
    override suspend fun delete(id: Long) {
        state.value = state.value.filterNot { it.id == id }
    }
    override suspend fun clearParent(id: Long) {
        state.value = state.value.map {
            if (it.parentId == id) it.copy(parentId = null) else it
        }
    }
    override suspend fun clear() { state.value = emptyList() }
    override suspend fun allOnce(): List<LocationEntity> = state.value
    override suspend fun deleteByIds(ids: List<Long>) {
        state.value = state.value.filterNot { it.id in ids }
    }
    override suspend fun replaceAll(items: List<LocationEntity>) { state.value = items }
}

private class FakeApi(
    var itemsPages: List<ItemListDto> = listOf(ItemListDto(emptyList(), 0)),
    var failWith: Throwable? = null,
    /** First N items() calls report a wrong total (library changing). */
    var tornCalls: Int = 0,
) : InventoryApi {
    private fun maybeFail() { failWith?.let { throw it } }
    override suspend fun health() = HealthDto("ok")
    override suspend fun items(
        q: String?, categoryId: Long?, locationId: Long?, tag: String?,
        loaned: Boolean?, sort: String?, limit: Int, offset: Int,
    ): ItemListDto {
        maybeFail()
        val all = itemsPages.flatMap { it.items }
        val filtered = if (q == null) all else all.filter {
            it.title.contains(q, true) || it.barcode == q || it.isbn == q
        }
        val total = if (tornCalls > 0) {
            tornCalls--
            filtered.size.toLong() + 5
        } else {
            filtered.size.toLong()
        }
        return ItemListDto(filtered.drop(offset).take(limit), total)
    }
    val createItemKeys = mutableListOf<String?>()
    var createItemCalls = 0
    var createCategoryCalls = 0
    var createLocationCalls = 0
    var loanCalls = 0
    var lastUpdateBody: ItemUpsertDto? = null
    var deleteItemCalls = 0
    var onUpdateItem: (() -> Unit)? = null
    var failNextCreate = false
    override suspend fun createItem(body: ItemUpsertDto, idempotencyKey: String?): ItemDto {
        createItemCalls++
        createItemKeys += idempotencyKey
        if (failNextCreate) {
            failNextCreate = false
            throw IOException("response lost")
        }
        maybeFail()
        return ItemDto(
            id = 98L + createItemCalls, title = body.title,
            categoryId = body.categoryId, barcode = body.barcode,
            isbn = body.isbn, tags = body.tags,
        )
    }
    override suspend fun item(id: Long): ItemDto {
        maybeFail()
        return itemsPages.flatMap { it.items }.first { it.id == id }
    }
    override suspend fun updateItem(id: Long, body: ItemUpsertDto): ItemDto {
        lastUpdateBody = body
        onUpdateItem?.invoke()
        return ItemDto(id = id, title = body.title)
    }
    override suspend fun deleteItem(id: Long) { deleteItemCalls++; maybeFail() }
    override suspend fun uploadPhoto(id: Long, file: MultipartBody.Part, idempotencyKey: String?) =
        PhotoDto(5, id)
    override suspend fun deletePhoto(id: Long) { maybeFail() }
    override suspend fun categories() = listOf(CategoryDto(1, "Books", null, "#175E63"))
    override suspend fun createCategory(body: CategoryUpsertDto, idempotencyKey: String?): CategoryDto {
        createCategoryCalls++
        return CategoryDto(1L + createCategoryCalls, body.name, body.icon, body.color)
    }
    override suspend fun updateCategory(id: Long, body: CategoryUpsertDto) =
        CategoryDto(id, body.name)
    override suspend fun deleteCategory(id: Long, force: Boolean?) { maybeFail() }
    override suspend fun locations() = listOf(LocationDto(1, "Shelf"))
    override suspend fun createLocation(body: LocationUpsertDto, idempotencyKey: String?): LocationDto {
        createLocationCalls++
        return LocationDto(1L + createLocationCalls, body.name, body.parentId, body.notes)
    }
    override suspend fun updateLocation(id: Long, body: LocationUpsertDto) =
        LocationDto(id, body.name)
    override suspend fun deleteLocation(id: Long, force: Boolean?) { maybeFail() }
    override suspend fun tags() = listOf(TagDto(1, "sci-fi", 2))
    override suspend fun createTag(body: TagCreateDto, idempotencyKey: String?) =
        TagDto(2, body.name, 0)
    override suspend fun deleteTag(id: Long) { maybeFail() }
    override suspend fun loanItem(id: Long, body: LoanCreateDto, idempotencyKey: String?): LoanDto {
        loanCalls++
        return LoanDto(loanCalls.toLong(), id, body.borrower, dueAt = body.dueAt, notes = body.notes)
    }
    override suspend fun returnLoan(id: Long) = LoanDto(id, 7, "Alex", returnedAt = "2026-12-15")
    override suspend fun loans(active: Boolean?, limit: Int?, offset: Int?) =
        emptyList<LoanDto>()
    override suspend fun stats(): StatsDto { maybeFail(); return StatsDto(totalItems = 3) }
    /** Delta pages to serve; empty = older server (404, full sync). */
    var syncPages: List<SyncResponseDto> = emptyList()
    var syncCalls = 0
    override suspend fun sync(since: String?, limit: Int): SyncResponseDto {
        maybeFail()
        if (syncPages.isEmpty()) {
            throw retrofit2.HttpException(
                retrofit2.Response.error<SyncResponseDto>(
                    404, "".toResponseBody(null),
                )
            )
        }
        return syncPages[minOf(syncCalls++, syncPages.lastIndex)]
    }
    override suspend fun export(format: String): ResponseBody =
        "export-body".toResponseBody(null)
}

private fun repoWith(api: FakeApi): Triple<InventoryRepository, FakeItemDao, FakeCategoryDao> {
    val items = FakeItemDao()
    val cats = FakeCategoryDao()
    val locs = FakeLocationDao()
    val repo = InventoryRepository(
        itemDao = items,
        categoryDao = cats,
        locationDao = locs,
        apiProvider = ApiProvider { ServerSettings("http://localhost:8471", "t") },
        apiOverride = api,
    )
    return Triple(repo, items, cats)
}

private fun sampleItem(id: Long, title: String) = ItemDto(
    id = id, title = title, creator = "Creator $id",
    categoryId = 1, categoryName = "Books", barcode = "978000000000$id",
    purchasePriceCents = id * 100, rating = id.toInt(), tags = listOf("tag$id"),
)

class RepositoryTest {

    @Test
    fun `sync pages through items and fills cache`() = runTest {
        val many = (1L..3L).map { sampleItem(it, "Book $it") }
        val api = FakeApi(itemsPages = listOf(ItemListDto(many, 3)))
        val (repo, itemDao, catDao) = repoWith(api)

        val result = repo.sync()

        assertTrue(result is Outcome.Ok)
        assertEquals(3, itemDao.state.value.size)
        assertEquals(listOf("Books"), catDao.state.value.map { it.name })
        assertEquals(3, repo.items.first().size)
    }

    @Test
    fun `sync failure keeps cache and flags offline`() = runTest {
        val api = FakeApi(failWith = IOException("connection refused"))
        val (repo, itemDao, _) = repoWith(api)
        itemDao.state.value = listOf(ItemEntity.fromDto(sampleItem(1, "Cached")))

        val result = repo.sync()

        assertTrue(result is Outcome.Err)
        assertTrue((result as Outcome.Err).offline)
        assertTrue(repo.offline.value)
        // Cache untouched: offline browsing still works.
        assertEquals(listOf("Cached"), repo.items.first().map { it.title })
    }

    @Test
    fun `create writes through to cache`() = runTest {
        val (repo, itemDao, _) = repoWith(FakeApi())
        val result = repo.createItem(ItemUpsertDto(title = "New Book"))
        assertTrue(result is Outcome.Ok)
        assertEquals("New Book", itemDao.state.value.single().title)
    }

    @Test
    fun `findByCode hits cache then server`() = runTest {
        val api = FakeApi(
            itemsPages = listOf(ItemListDto(listOf(sampleItem(7, "Server Book")), 1))
        )
        val (repo, _, _) = repoWith(api)
        val found = repo.findByCode("9780000000007")
        assertTrue(found is Outcome.Ok)
        assertEquals("Server Book", (found as Outcome.Ok).value?.title)
        val missing = repo.findByCode("0000000000000")
        assertTrue(missing is Outcome.Ok)
        assertEquals(null, (missing as Outcome.Ok).value)
    }

    @Test
    fun `findByCode offline is Err not not-found`() = runTest {
        val api = FakeApi(failWith = IOException("connection refused"))
        val (repo, _, _) = repoWith(api)
        val result = repo.findByCode("9780000000007")
        assertTrue(result is Outcome.Err)
        assertTrue((result as Outcome.Err).offline)
    }

    @Test
    fun `testConnection fails when authenticated call fails`() = runTest {
        // Health is unauthenticated and succeeds in the fake; stats fails,
        // simulating a wrong token. Test must not report success.
        val api = FakeApi(failWith = IOException("401"))
        val (repo, _, _) = repoWith(api)
        val result = repo.testConnection(ServerSettings("http://localhost:8471", "wrong"))
        assertTrue(result is Outcome.Err)
    }

    @Test
    fun `uploadPhoto rejects oversize and wrong type before network`() = runTest {
        val (repo, _, _) = repoWith(FakeApi())
        val big = repo.uploadPhoto(1, ByteArray(11 * 1024 * 1024), "x.jpg", "image/jpeg")
        assertTrue(big is Outcome.Err)
        val heic = repo.uploadPhoto(1, ByteArray(10), "x.heic", "image/heic")
        assertTrue(heic is Outcome.Err)
    }

    @Test
    fun `sync restarts when library changes mid-paging`() = runTest {
        val many = (1L..3L).map { sampleItem(it, "Book $it") }
        val api = FakeApi(itemsPages = listOf(ItemListDto(many, 3)), tornCalls = 1)
        val (repo, itemDao, _) = repoWith(api)
        val result = repo.sync()
        assertTrue(result is Outcome.Ok)
        assertEquals(3, itemDao.state.value.size)
    }

    @Test
    fun `findByCode searches beyond first page and isbn forms`() = runTest {
        // 600 fillers whose titles match the query, target after them:
        // a limit=20 search would never see the target.
        val code = "9780441172719"
        val fillers = (1L..600L).map {
            sampleItem(it, "Filler $code $it").copy(barcode = "111111111111$it")
        }
        val target = sampleItem(999, "Dune").copy(barcode = null, isbn = "0441172717")
        val api = FakeApi(itemsPages = listOf(ItemListDto(fillers + target, 601)))
        val (repo, _, _) = repoWith(api)
        // Scanned as ISBN-13, stored as ISBN-10: still found.
        val found = repo.findByCode(code)
        assertTrue(found is Outcome.Ok)
        assertEquals("Dune", (found as Outcome.Ok).value?.title)
    }

    @Test
    fun `export is unique complete and only the latest is kept`() = runTest {
        val (repo, _, _) = repoWith(FakeApi())
        val dir = java.nio.file.Files.createTempDirectory("export-test").toFile()
        try {
            val first = repo.export("json", dir)
            val second = repo.export("json", dir)
            assertTrue(first is Outcome.Ok && second is Outcome.Ok)
            val f1 = (first as Outcome.Ok).value
            val f2 = (second as Outcome.Ok).value
            assertTrue(f1.name != f2.name)
            assertEquals("export-body", f2.readText())
            // Plaintext exports must not accumulate: the previous
            // export is deleted when a new one is written.
            assertFalse(f1.exists())
            assertEquals(
                listOf(f2.name),
                dir.listFiles()!!.map { it.name },
            )
        } finally {
            dir.deleteRecursively()
        }
    }

    @Test
    fun `cache is cleared when server identity changes`() = runTest {
        val items = FakeItemDao()
        val cats = FakeCategoryDao()
        val locs = FakeLocationDao()
        var identity: String? = "server-a"
        var stored: String? = "server-a"
        var externalClears = 0
        val api = FakeApi(
            itemsPages = listOf(ItemListDto(listOf(sampleItem(1, "A Book")), 1))
        )
        val repo = InventoryRepository(
            itemDao = items,
            categoryDao = cats,
            locationDao = locs,
            apiProvider = ApiProvider { ServerSettings("http://localhost:8471", "t") },
            apiOverride = api,
            cacheIdentity = { identity },
            storedCacheIdentity = { stored },
            storeCacheIdentity = { stored = it },
            clearExternalCaches = { externalClears++ },
        )
        assertTrue(repo.sync() is Outcome.Ok)
        assertEquals(1, items.state.value.size)
        assertEquals(0, externalClears)

        // Same identity: no clear on the next sync.
        assertTrue(repo.sync() is Outcome.Ok)
        assertEquals(0, externalClears)

        // Identity changes: cache + external caches cleared, then the
        // new server's data syncs in under the new identity.
        identity = "server-b"
        items.state.value = listOf(ItemEntity.fromDto(sampleItem(77, "Old Server Book")))
        assertTrue(repo.sync() is Outcome.Ok)
        assertEquals(1, externalClears)
        assertEquals("server-b", stored)
        assertEquals(listOf("A Book"), items.state.value.map { it.title })

        // Explicit server-change clear empties everything immediately.
        repo.onServerChanged()
        assertTrue(items.state.value.isEmpty())
        assertEquals(2, externalClears)
    }

    @Test
    fun `idempotency key is reused on retry and rotated after success`() = runTest {
        val api = FakeApi()
        val (repo, _, _) = repoWith(api)
        val body = ItemUpsertDto(title = "Retry Book")
        api.failNextCreate = true
        assertTrue(repo.createItem(body) is Outcome.Err)
        assertTrue(repo.createItem(body) is Outcome.Ok)
        // Same logical create, retried: same key, so the server replays.
        assertEquals(2, api.createItemKeys.size)
        assertEquals(api.createItemKeys[0], api.createItemKeys[1])
        assertTrue(!api.createItemKeys[0].isNullOrBlank())
        // A later identical create is a new logical operation: fresh key.
        assertTrue(repo.createItem(body) is Outcome.Ok)
        assertEquals(3, api.createItemKeys.size)
        assertTrue(api.createItemKeys[2] != api.createItemKeys[0])
    }

    @Test
    fun `statsFromCache aggregates honestly`() {
        val items = listOf(
            sampleItem(1, "A").copy(activeLoan = LoanDto(1, 1, "Alex")),
            sampleItem(2, "B").copy(categoryName = "Games", locationName = "Shelf"),
            sampleItem(3, "C"),
        )
        val stats = InventoryRepository.statsFromCache(items)
        assertEquals(3L, stats.totalItems)
        assertEquals(600L, stats.totalValueCents)
        assertEquals(1L, stats.activeLoans)
        assertEquals("Books", stats.byCategory.first().name)
        assertEquals(2L, stats.byCategory.first().count)
    }
}

class LibraryFilterTest {

    private val items = listOf(
        sampleItem(1, "Dune").copy(creator = "Frank Herbert", tags = listOf("sci-fi")),
        sampleItem(2, "Alien").copy(categoryId = 2, categoryName = "DVDs", rating = 5),
        sampleItem(3, "Zelda").copy(
            categoryId = 3, categoryName = "Games",
            activeLoan = LoanDto(1, 3, "Alex"),
        ),
    )

    @Test
    fun `search matches title creator and tag`() {
        assertEquals(
            listOf("Dune"),
            LibraryViewModel.filterAndSort(items, LibraryFilter(query = "herbert"))
                .map { it.title },
        )
        assertEquals(
            listOf("Dune"),
            LibraryViewModel.filterAndSort(items, LibraryFilter(query = "sci-fi"))
                .map { it.title },
        )
    }

    @Test
    fun `multi-word search ANDs terms`() {
        assertEquals(
            listOf("Dune"),
            LibraryViewModel.filterAndSort(items, LibraryFilter(query = "frank dune"))
                .map { it.title },
        )
        assertEquals(
            emptyList<String>(),
            LibraryViewModel.filterAndSort(items, LibraryFilter(query = "frank zelda"))
                .map { it.title },
        )
    }

    @Test
    fun `category and loaned filters`() {
        assertEquals(
            listOf("Alien"),
            LibraryViewModel.filterAndSort(items, LibraryFilter(categoryId = 2))
                .map { it.title },
        )
        assertEquals(
            listOf("Zelda"),
            LibraryViewModel.filterAndSort(items, LibraryFilter(loanedOnly = true))
                .map { it.title },
        )
    }

    @Test
    fun `sorting`() {
        assertEquals(
            listOf("Alien", "Dune", "Zelda"),
            LibraryViewModel.filterAndSort(items, LibraryFilter()).map { it.title },
        )
        assertEquals(
            "Alien",
            LibraryViewModel.filterAndSort(items, LibraryFilter(sort = SortOrder.RATING))
                .first().title,
        )
    }
}

class DedupAndScopeTest {

    @Test
    fun `deliberate second copy with same barcode and title is created`() = runTest {
        val existing = sampleItem(1, "Dune")
        val api = FakeApi(itemsPages = listOf(ItemListDto(listOf(existing), 1)))
        val (repo, _, _) = repoWith(api)
        val body = ItemUpsertDto(title = "Dune", barcode = existing.barcode)
        val first = repo.createItem(body)
        val second = repo.createItem(body)
        assertTrue(first is Outcome.Ok && second is Outcome.Ok)
        assertEquals(2, api.createItemCalls)
        assertTrue(
            (first as Outcome.Ok).value.id != (second as Outcome.Ok).value.id
        )
        // Fresh idempotency key per deliberate create.
        assertTrue(api.createItemKeys[0] != api.createItemKeys[1])
    }

    @Test
    fun `same-name category and location creates are not folded`() = runTest {
        val api = FakeApi()
        val (repo, _, _) = repoWith(api)
        // "Books" already exists in the fake's categories().
        assertTrue(
            repo.createCategory(CategoryUpsertDto("Books", color = "#ff0000"))
                is Outcome.Ok
        )
        assertEquals(1, api.createCategoryCalls)
        assertTrue(
            repo.createLocation(LocationUpsertDto("Shelf", null, "new notes"))
                is Outcome.Ok
        )
        assertEquals(1, api.createLocationCalls)
    }

    @Test
    fun `re-lending with changed details reaches the server`() = runTest {
        val loaned = sampleItem(7, "Dune").copy(
            activeLoan = LoanDto(1, 7, "Alex", dueAt = "2027-01-01")
        )
        val api = FakeApi(itemsPages = listOf(ItemListDto(listOf(loaned), 1)))
        val (repo, _, _) = repoWith(api)
        val result = repo.loanItem(7, "Alex", "2027-02-01", "changed")
        assertTrue(result is Outcome.Ok)
        assertEquals(1, api.loanCalls)
        assertEquals("2027-02-01", (result as Outcome.Ok).value.dueAt)
    }

    @Test
    fun `update sends expected updated_at for optimistic concurrency`() = runTest {
        val api = FakeApi()
        val (repo, _, _) = repoWith(api)
        repo.updateItem(5, ItemUpsertDto(title = "New"), "2026-12-28T00:00:00Z")
        assertEquals("2026-12-28T00:00:00Z", api.lastUpdateBody?.expectedUpdatedAt)
    }

    @Test
    fun `cache reads are empty until scope matches configured server`() = runTest {
        val items = FakeItemDao()
        items.state.value = listOf(
            ItemEntity.fromDto(sampleItem(1, "Previous Server Book"))
        )
        var stored: String? = null // identity dropped by saveServer
        val repo = InventoryRepository(
            itemDao = items,
            categoryDao = FakeCategoryDao(),
            locationDao = FakeLocationDao(),
            apiProvider = ApiProvider {
                ServerSettings("http://localhost:8471", "t")
            },
            apiOverride = FakeApi(),
            cacheIdentity = { "server-b" },
            storedCacheIdentity = { stored },
            storeCacheIdentity = { stored = it },
        )
        // First emission must not be the previous server's library;
        // the mismatched cache is cleared and identity stored.
        val firstTwo = repo.items.take(2).toList()
        assertEquals(emptyList<String>(), firstTwo.first().map { it.title })
        assertEquals("server-b", stored)
        assertTrue(items.state.value.isEmpty())
        // Barcode lookup must not answer from a mismatched cache.
        items.state.value = listOf(
            ItemEntity.fromDto(sampleItem(2, "Stale"))
        )
        stored = "server-a"
        val found = repo.findByCode("9780000000002")
        assertTrue(found is Outcome.Ok)
        assertEquals(null, (found as Outcome.Ok).value)
    }

    @Test
    fun `delta sync applies snapshot then changes and stores cursor`() = runTest {
        val api = FakeApi()
        var cursor: String? = null
        val items = FakeItemDao()
        val repo = InventoryRepository(
            itemDao = items,
            categoryDao = FakeCategoryDao(),
            locationDao = FakeLocationDao(),
            apiProvider = ApiProvider {
                ServerSettings("http://localhost:8471", "t")
            },
            apiOverride = api,
            cacheIdentity = { "server-a" },
            storedCacheIdentity = { "server-a" },
            storedSyncCursor = { cursor },
            storeSyncCursor = { _, c -> cursor = c },
        )
        api.syncPages = listOf(
            SyncResponseDto(
                mode = "snapshot", nextCursor = "c1",
                snapshot = SyncSnapshotDto(
                    items = listOf(sampleItem(1, "One"), sampleItem(2, "Two")),
                    categories = listOf(CategoryDto(1, "Books")),
                    locations = listOf(LocationDto(1, "Shelf")),
                ),
            )
        )
        assertTrue(repo.sync() is Outcome.Ok)
        assertEquals(2, items.state.value.size)
        assertEquals("c1", cursor)

        // Delta: rename item 1, delete item 2, loan item 1.
        api.syncCalls = 0
        api.syncPages = listOf(
            SyncResponseDto(
                mode = "delta", nextCursor = "c2",
                changes = listOf(
                    SyncChangeDto(
                        seq = 3, entity = "item", id = 1, action = "upsert",
                        data = Json.encodeToJsonElement(sampleItem(1, "One (renamed)")),
                    ),
                    SyncChangeDto(
                        seq = 4, entity = "item", id = 2, action = "delete",
                    ),
                    SyncChangeDto(
                        seq = 6, entity = "category", id = 1, action = "upsert",
                        data = Json.encodeToJsonElement(CategoryDto(1, "Novels")),
                    ),
                    SyncChangeDto(
                        seq = 5, entity = "loan", id = 9, action = "upsert",
                        data = Json.encodeToJsonElement(
                            LoanDto(9, 1, "Alex", dueAt = "2027-01-05")
                        ),
                    ),
                ),
            )
        )
        assertTrue(repo.sync() is Outcome.Ok)
        assertEquals("c2", cursor)
        val remaining = items.state.value.single()
        assertEquals("One (renamed)", remaining.title)
        assertEquals("Alex", remaining.loanBorrower)
        assertEquals("Novels", remaining.categoryName)
    }

    @Test
    fun `delta sync malformed change does not advance cursor`() = runTest {
        val api = FakeApi(); var cursor: String? = "c1"
        val repo = InventoryRepository(
            itemDao = FakeItemDao(), categoryDao = FakeCategoryDao(),
            locationDao = FakeLocationDao(),
            apiProvider = ApiProvider { ServerSettings("http://localhost:8471", "t") },
            apiOverride = api, cacheIdentity = { "server-a" },
            storedCacheIdentity = { "server-a" },
            storedSyncCursor = { cursor }, storeSyncCursor = { _, c -> cursor = c },
        )
        api.syncPages = listOf(SyncResponseDto(mode = "delta", nextCursor = "c2",
            changes = listOf(SyncChangeDto(seq = 1, entity = "item", id = 1,
                action = "upsert", data = Json.encodeToJsonElement(mapOf("bad" to 1))))))
        assertTrue(repo.sync() is Outcome.Err)
        assertEquals("c1", cursor)
        // reset_required without snapshot is an error, not a delta.
        api.syncPages = listOf(SyncResponseDto(mode = "delta",
            resetRequired = true, nextCursor = "c2"))
        assertTrue(repo.sync() is Outcome.Err)
        assertEquals("c1", cursor)
    }

    @Test
    fun `merge duplicates updates keeper and deletes duplicate`() = runTest {
        val keeper = sampleItem(1, "Dune")
        val dupe = sampleItem(2, "Dune").copy(format = "Paperback")
        val api = FakeApi(itemsPages = listOf(ItemListDto(listOf(keeper, dupe), 2)))
        val (repo, itemDao, _) = repoWith(api)
        itemDao.state.value = listOf(
            ItemEntity.fromDto(keeper),
            ItemEntity.fromDto(dupe),
        )
        val result = repo.mergeDuplicates(1, listOf(2))
        assertTrue(result is Outcome.Ok)
        assertEquals("Paperback", api.lastUpdateBody?.format)
        assertEquals(listOf(1L), itemDao.state.value.map { it.id })
    }
    @Test
    fun `merge aborts before delete if server identity changes mid-merge`() = runTest {
        // Chunk G critical: switching server between the merged
        // update and the duplicate deletes must not send the old
        // server's numeric IDs to the new server.
        val keeper = sampleItem(1, "Dune")
        val dupe = sampleItem(2, "Dune")
        val api = FakeApi(itemsPages = listOf(ItemListDto(listOf(keeper, dupe), 2)))
        var identity: String? = "server-a"
        api.onUpdateItem = { identity = "server-b" }
        val repo = InventoryRepository(
            itemDao = FakeItemDao(),
            categoryDao = FakeCategoryDao(),
            locationDao = FakeLocationDao(),
            apiProvider = ApiProvider { ServerSettings("http://localhost:8471", "t") },
            apiOverride = api,
            cacheIdentity = { identity },
            storedCacheIdentity = { "server-a" },
            storeCacheIdentity = { },
        )
        val result = repo.mergeDuplicates(1, listOf(2))
        assertTrue(result is Outcome.Err)
        assertEquals(0, api.deleteItemCalls)
    }

    @Test
    fun `merge is blocked by a photo only the server knows about`() = runTest {
        // Cache copy has no photo; the server copy gained one since
        // the last sync. Merging from the cache would cascade-delete
        // it, so the merge must re-read from the server and refuse.
        val keeper = sampleItem(1, "Dune")
        val serverDupe = sampleItem(2, "Dune").copy(photoIds = listOf(9L))
        val api = FakeApi(
            itemsPages = listOf(ItemListDto(listOf(keeper, serverDupe), 2))
        )
        val (repo, itemDao, _) = repoWith(api)
        itemDao.state.value = listOf(
            ItemEntity.fromDto(keeper),
            ItemEntity.fromDto(sampleItem(2, "Dune")),
        )
        val result = repo.mergeDuplicates(1, listOf(2))
        assertTrue(result is Outcome.Err)
        assertTrue((result as Outcome.Err).message.contains("photos"))
        // Nothing merged or deleted.
        assertEquals(null, api.lastUpdateBody)
        assertEquals(2, itemDao.state.value.size)
    }

    @Test
    fun `import dedupes against the server not an empty scoped cache`() = runTest {
        // Cache belongs to a previous server (stored identity
        // dropped): the scoped flow would emit empty first. The
        // import must sync and dedupe against the real library.
        val existing = sampleItem(1, "Dune").copy(tags = listOf("steam:730"))
        val api = FakeApi(itemsPages = listOf(ItemListDto(listOf(existing), 1)))
        var stored: String? = null
        val repo = InventoryRepository(
            itemDao = FakeItemDao(),
            categoryDao = FakeCategoryDao(),
            locationDao = FakeLocationDao(),
            apiProvider = ApiProvider {
                ServerSettings("http://localhost:8471", "t")
            },
            apiOverride = api,
            cacheIdentity = { "server-b" },
            storedCacheIdentity = { stored },
            storeCacheIdentity = { stored = it },
        )
        val result = repo.importCandidates(
            listOf(
                ImportCandidate(
                    source = "steam", externalId = "730",
                    title = "Dune", category = "Games",
                ),
                ImportCandidate(
                    source = "steam", externalId = "440",
                    title = "Team Fortress 2", category = "Games",
                ),
            )
        )
        assertTrue(result is Outcome.Ok)
        val counts = (result as Outcome.Ok).value
        assertEquals(1, counts.skipped)
        assertEquals(1, counts.created)
        assertEquals(1, api.createItemCalls)
    }

    @Test
    fun `import aborts when the pre-import sync fails`() = runTest {
        val api = FakeApi(failWith = IOException("connection refused"))
        val (repo, _, _) = repoWith(api)
        val result = repo.importCandidates(
            listOf(
                ImportCandidate(
                    source = "csv", externalId = "1",
                    title = "Dune", category = "Books",
                )
            )
        )
        assertTrue(result is Outcome.Err)
        assertEquals(0, api.createItemCalls)
    }

    @Test
    fun `cached loan check does not read scope mismatch as returned`() = runTest {
        val items = FakeItemDao()
        items.state.value = listOf(
            ItemEntity.fromDto(
                sampleItem(1, "Dune").copy(
                    activeLoan = LoanDto(5, 1, "Alex")
                )
            )
        )
        var stored: String? = "server-a"
        val repo = InventoryRepository(
            itemDao = items,
            categoryDao = FakeCategoryDao(),
            locationDao = FakeLocationDao(),
            apiProvider = ApiProvider {
                ServerSettings("http://localhost:8471", "t")
            },
            apiOverride = FakeApi(),
            cacheIdentity = { "server-b" },
            storedCacheIdentity = { stored },
            storeCacheIdentity = { stored = it },
        )
        // Unknown, not false: a reminder must not be suppressed.
        assertNull(repo.cachedLoanStillOut(5, 1))
        assertNull(repo.cachedActiveLoans())
        stored = "server-b"
        assertEquals(true, repo.cachedLoanStillOut(5, 1))
        assertEquals(false, repo.cachedLoanStillOut(6, 1))
        assertEquals(1, repo.cachedActiveLoans()?.size)
    }
}

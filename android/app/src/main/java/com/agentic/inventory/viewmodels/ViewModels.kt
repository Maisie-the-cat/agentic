package com.agentic.inventory.viewmodels

import androidx.lifecycle.ViewModel
import androidx.lifecycle.ViewModelProvider
import androidx.lifecycle.viewModelScope
import com.agentic.inventory.data.api.ServerSettings
import com.agentic.inventory.data.dto.CategoryDto
import com.agentic.inventory.data.dto.CategoryUpsertDto
import com.agentic.inventory.data.dto.ItemDto
import com.agentic.inventory.data.dto.ItemUpsertDto
import com.agentic.inventory.data.dto.LoanDto
import com.agentic.inventory.data.dto.LocationDto
import com.agentic.inventory.data.dto.LocationUpsertDto
import com.agentic.inventory.data.dto.StatsDto
import com.agentic.inventory.data.importers.ImportCandidate
import com.agentic.inventory.data.importers.ImportParsers
import com.agentic.inventory.data.importers.ImporterHttp
import com.agentic.inventory.data.repository.ImporterSettings
import com.agentic.inventory.data.repository.InventoryRepository
import com.agentic.inventory.data.repository.Outcome
import com.agentic.inventory.data.repository.SettingsRepository
import com.agentic.inventory.crash.CrashReporter
import com.agentic.inventory.security.AppLockSession
import com.agentic.inventory.security.AppLockSettings
import com.agentic.inventory.security.AppLockTimeout
import java.io.File
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharingStarted
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.stateIn
import java.util.Locale
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.FlowPreview
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.debounce
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.flowOn
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

/** Manual DI container (no Hilt — keeps the build simple and fast). */
class AppContainer(
    val settingsRepository: SettingsRepository,
    val repository: InventoryRepository,
    val exportDir: File,
    /** Process-scoped app-lock state (starts locked; see AppLock.kt). */
    val appLockSession: AppLockSession = AppLockSession(),
    /** Opt-in local crash reporting (queue + server section). */
    val crashReporter: CrashReporter,
) {
    fun <T : ViewModel> factory(create: (AppContainer) -> T): ViewModelProvider.Factory =
        object : ViewModelProvider.Factory {
            @Suppress("UNCHECKED_CAST")
            override fun <VM : ViewModel> create(modelClass: Class<VM>): VM =
                create(this@AppContainer) as VM
        }
}

/**
 * Serial action queue: actions submitted while one is running are
 * queued in order, never silently dropped (the old busy-guard dropped
 * the action *and* its callback, e.g. a save tapped during an upload
 * simply never happened). [busy] is true while anything is queued or
 * running.
 */
class ActionQueue(
    private val scope: CoroutineScope,
    /** Receives any failure escaping [enqueue]'s block, so a broken
     *  Outcome contract surfaces as a message instead of crashing
     *  the app from a viewModelScope launch. */
    private val onError: (Throwable) -> Unit = {},
) {
    private val mutex = Mutex()
    private val pending = AtomicInteger(0)
    private val _busy = MutableStateFlow(false)
    val busy: StateFlow<Boolean> = _busy.asStateFlow()

    fun enqueue(block: suspend () -> Unit) {
        pending.incrementAndGet()
        _busy.value = true
        scope.launch {
            mutex.withLock {
                try {
                    block()
                } catch (t: kotlinx.coroutines.CancellationException) {
                    throw t
                } catch (t: Throwable) {
                    onError(t)
                } finally {
                    if (pending.decrementAndGet() == 0) _busy.value = false
                }
            }
        }
    }
}

enum class SortOrder(val label: String) {
    TITLE("Title A–Z"),
    TITLE_DESC("Title Z–A"),
    RECENT("Recently added"),
    CREATOR("Creator"),
    RATING("Highest rated"),
    VALUE("Most valuable"),
}

data class LibraryFilter(
    val query: String = "",
    val categoryId: Long? = null,
    val sort: SortOrder = SortOrder.TITLE,
    val grid: Boolean = true,
    val loanedOnly: Boolean = false,
)

class LibraryViewModel(private val repo: InventoryRepository) : ViewModel() {
    private val _filter = MutableStateFlow(LibraryFilter())
    val filter: StateFlow<LibraryFilter> = _filter.asStateFlow()

    private val _refreshing = MutableStateFlow(false)
    val refreshing: StateFlow<Boolean> = _refreshing.asStateFlow()

    val offline: StateFlow<Boolean> = repo.offline
    val categories: StateFlow<List<CategoryDto>> =
        repo.categories.stateIn(viewModelScope, SharingStarted.WhileSubscribed(5_000), emptyList())
    val locations: StateFlow<List<LocationDto>> =
        repo.locations.stateIn(viewModelScope, SharingStarted.WhileSubscribed(5_000), emptyList())

    // Search text is debounced (typing shouldn't refilter the whole
    // library per keystroke) and filtering runs off the main thread.
    private val _query = MutableStateFlow("")
    @OptIn(FlowPreview::class)
    private val debouncedQuery = _query.debounce(250).distinctUntilChanged()

    // Haystacks are built once per items emission, not rebuilt for
    // every item on every keystroke/filter change.
    private val itemsWithHaystacks = repo.items.map { items ->
        items.map { it to haystackOf(it) }
    }

    val visibleItems: StateFlow<List<ItemDto>> =
        combine(itemsWithHaystacks, _filter, debouncedQuery) { items, f, q ->
            filterAndSortWithHaystacks(items, f.copy(query = q))
        }.flowOn(Dispatchers.Default)
            .stateIn(viewModelScope, SharingStarted.WhileSubscribed(5_000), emptyList())

    val totalCount: StateFlow<Int> =
        repo.items.map { it.size }
            .stateIn(viewModelScope, SharingStarted.WhileSubscribed(5_000), 0)

    fun setQuery(q: String) {
        _filter.update { it.copy(query = q) }
        _query.value = q
    }
    fun setCategory(id: Long?) { _filter.update { it.copy(categoryId = id) } }
    fun setSort(s: SortOrder) { _filter.update { it.copy(sort = s) } }
    fun toggleGrid() { _filter.update { it.copy(grid = !it.grid) } }
    fun setLoanedOnly(v: Boolean) { _filter.update { it.copy(loanedOnly = v) } }

    private var refreshQueued = false

    fun refresh() {
        // A refresh requested mid-sync queues one follow-up instead of
        // being dropped (e.g. server settings changed during a sync).
        if (!_refreshing.compareAndSet(false, true)) {
            synchronized(this) { refreshQueued = true }
            return
        }
        viewModelScope.launch {
            try {
                do {
                    synchronized(this@LibraryViewModel) { refreshQueued = false }
                    repo.sync()
                } while (synchronized(this@LibraryViewModel) { refreshQueued })
            } finally {
                _refreshing.value = false
            }
        }
    }

    companion object {
        /**
         * Pure filter/sort over the cache — works identically offline.
         * Multi-word queries AND their terms (matching the server's FTS),
         * and search covers notes/location/category as well as title etc.
         */
        fun haystackOf(item: ItemDto): String =
            listOfNotNull(
                item.title, item.creator, item.barcode, item.isbn,
                item.platform, item.format, item.categoryName,
                item.locationName, item.notes,
            ).joinToString(" ").lowercase(Locale.ROOT) +
                " " + item.tags.joinToString(" ").lowercase(Locale.ROOT)

        fun filterAndSort(items: List<ItemDto>, f: LibraryFilter): List<ItemDto> =
            filterAndSortWithHaystacks(items.map { it to haystackOf(it) }, f)

        // Not an overload of filterAndSort: List<ItemDto> and
        // List<Pair<ItemDto, String>> erase to the same JVM
        // signature, which is a platform declaration clash.
        fun filterAndSortWithHaystacks(
            items: List<Pair<ItemDto, String>>,
            f: LibraryFilter,
        ): List<ItemDto> {
            val terms = f.query.trim().lowercase(Locale.ROOT)
                .split(Regex("\\s+")).filter { it.isNotEmpty() }
            val filtered = items.filter { (item, haystack) ->
                if (f.categoryId != null && item.categoryId != f.categoryId) {
                    return@filter false
                }
                if (f.loanedOnly && item.activeLoan == null) return@filter false
                terms.isEmpty() || terms.all { haystack.contains(it) }
            }.map { it.first }
            // Lowercase titles once, not per comparison; title/id
            // tie-breakers keep ordering stable between syncs.
            val titled = filtered.map { it to it.title.lowercase(Locale.ROOT) }
            val sorted = when (f.sort) {
                SortOrder.TITLE -> titled.sortedWith(
                    compareBy({ it.second }, { it.first.id })
                )
                SortOrder.TITLE_DESC -> titled.sortedWith(
                    compareByDescending<Pair<ItemDto, String>> { it.second }
                        .thenBy { it.first.id }
                )
                SortOrder.RECENT -> titled.sortedWith(
                    compareByDescending<Pair<ItemDto, String>> {
                        it.first.createdAt ?: ""
                    }.thenBy { it.first.id }
                )
                SortOrder.CREATOR -> titled.sortedWith(
                    compareBy(
                        { (it.first.creator ?: "").lowercase(Locale.ROOT) },
                        { it.second },
                        { it.first.id },
                    )
                )
                SortOrder.RATING -> titled.sortedWith(
                    compareByDescending<Pair<ItemDto, String>> {
                        it.first.rating ?: 0
                    }.thenBy { it.second }.thenBy { it.first.id }
                )
                SortOrder.VALUE -> titled.sortedWith(
                    compareByDescending<Pair<ItemDto, String>> {
                        it.first.purchasePriceCents ?: 0
                    }.thenBy { it.second }.thenBy { it.first.id }
                )
            }
            return sorted.map { it.first }
        }
    }
}

class ItemViewModel(private val repo: InventoryRepository) : ViewModel() {
    private val _message = MutableStateFlow<String?>(null)
    val message: StateFlow<String?> = _message.asStateFlow()
    private val queue = ActionQueue(viewModelScope) { t ->
        _message.value = t.message ?: "Something went wrong."
    }
    val busy: StateFlow<Boolean> = queue.busy

    val categories: StateFlow<List<CategoryDto>> =
        repo.categories.stateIn(viewModelScope, SharingStarted.WhileSubscribed(5_000), emptyList())
    val locations: StateFlow<List<LocationDto>> =
        repo.locations.stateIn(viewModelScope, SharingStarted.WhileSubscribed(5_000), emptyList())

    // One StateFlow per item id: creating a fresh stateIn on every
    // recomposition (the old behaviour) leaked collectors.
    private val itemFlows = mutableMapOf<Long, StateFlow<ItemDto?>>()

    fun item(id: Long): StateFlow<ItemDto?> = synchronized(itemFlows) {
        itemFlows.getOrPut(id) {
            repo.item(id).stateIn(
                viewModelScope, SharingStarted.WhileSubscribed(5_000), null,
            )
        }
    }

    fun refreshItem(id: Long, onResult: (Outcome<ItemDto>) -> Unit = {}) {
        viewModelScope.launch {
            try {
                onResult(repo.refreshItem(id))
            } catch (t: kotlinx.coroutines.CancellationException) {
                throw t
            } catch (t: Throwable) {
                onResult(Outcome.Err(t.message ?: "Something went wrong."))
            }
        }
    }
    fun clearMessage() { _message.value = null }

    private fun <T> run(
        onOk: (T) -> Unit = {},
        onErr: (Outcome.Err) -> Unit = {},
        block: suspend () -> Outcome<T>,
    ) {
        // Queued, not dropped, if another write is in flight; the
        // callback always runs.
        queue.enqueue {
            when (val r = block()) {
                is Outcome.Ok -> onOk(r.value)
                is Outcome.Err -> {
                    _message.value = r.message
                    onErr(r)
                }
            }
        }
    }

    fun save(
        id: Long?,
        body: ItemUpsertDto,
        expectedUpdatedAt: String? = null,
        onConflict: () -> Unit = {},
        onSaved: (ItemDto) -> Unit,
    ) = run(onSaved, { err -> if (err.httpCode == 409) onConflict() }) {
        if (id == null) repo.createItem(body)
        else repo.updateItem(id, body, expectedUpdatedAt)
    }

    fun delete(id: Long, onDeleted: () -> Unit) =
        run({ onDeleted() }) { repo.deleteItem(id) }

    fun uploadPhoto(
        itemId: Long,
        bytes: ByteArray,
        name: String,
        mime: String,
        onDone: () -> Unit = {},
        onFailed: () -> Unit = {},
    ) = run({ onDone() }, { onFailed() }) {
        repo.uploadPhoto(itemId, bytes, name, mime)
    }

    /** Surface a client-side error (e.g. unreadable photo) in the UI. */
    fun reportError(message: String) { _message.value = message }

    fun deletePhoto(photoId: Long, itemId: Long) =
        run { repo.deletePhoto(photoId, itemId) }

    fun lend(itemId: Long, borrower: String, dueAt: String?, notes: String?) =
        run { repo.loanItem(itemId, borrower, dueAt, notes) }

    fun returnLoan(loanId: Long, itemId: Long) =
        run { repo.returnLoan(loanId, itemId) }
}

class LoansViewModel(private val repo: InventoryRepository) : ViewModel() {
    private val _loans = MutableStateFlow<List<LoanDto>>(emptyList())
    val loans: StateFlow<List<LoanDto>> = _loans.asStateFlow()
    private val _loading = MutableStateFlow(false)
    val loading: StateFlow<Boolean> = _loading.asStateFlow()
    private val _error = MutableStateFlow<String?>(null)
    val error: StateFlow<String?> = _error.asStateFlow()
    private val _loaded = MutableStateFlow(false)
    /** True only after a successful load; initial empty list is not truth. */
    val loaded: StateFlow<Boolean> = _loaded.asStateFlow()

    /** Item titles from cache, for loans whose payload lacks item_title. */
    val items: StateFlow<List<ItemDto>> =
        repo.items.stateIn(viewModelScope, SharingStarted.WhileSubscribed(5_000), emptyList())

    private var refreshJob: Job? = null
    private val _returning = MutableStateFlow<Set<Long>>(emptySet())
    val returning: StateFlow<Set<Long>> = _returning.asStateFlow()

    fun refresh() {
        refreshJob?.cancel()
        refreshJob = viewModelScope.launch {
            _loading.value = true
            try {
                when (val r = repo.activeLoans()) {
                    is Outcome.Ok -> { _loans.value = r.value; _error.value = null; _loaded.value = true }
                    is Outcome.Err -> _error.value = r.message
                }
            } catch (t: kotlinx.coroutines.CancellationException) {
                throw t
            } catch (t: Throwable) {
                _error.value = t.message ?: "Something went wrong."
            } finally {
                _loading.value = false
            }
        }
    }

    suspend fun currentIdentity(): String? =
        repo.currentCacheIdentity()

    fun returnLoan(loan: LoanDto) {
        if (loan.id in _returning.value) return
        _returning.update { it + loan.id }
        viewModelScope.launch {
            try {
                when (val r = repo.returnLoan(loan.id, loan.itemId)) {
                    is Outcome.Ok -> refresh()
                    is Outcome.Err -> _error.value = r.message
                }
            } catch (t: kotlinx.coroutines.CancellationException) {
                throw t
            } catch (t: Throwable) {
                _error.value = t.message ?: "Something went wrong."
            } finally {
                _returning.update { it - loan.id }
            }
        }
    }
}

class StatsViewModel(private val repo: InventoryRepository) : ViewModel() {
    private val _stats = MutableStateFlow<StatsDto?>(null)
    val stats: StateFlow<StatsDto?> = _stats.asStateFlow()
    private val _fromCache = MutableStateFlow(false)
    val fromCache: StateFlow<Boolean> = _fromCache.asStateFlow()
    private val _error = MutableStateFlow<String?>(null)
    val error: StateFlow<String?> = _error.asStateFlow()

    private val _loading = MutableStateFlow(false)
    val loading: StateFlow<Boolean> = _loading.asStateFlow()
    private var refreshJob: Job? = null

    fun refresh() {
        refreshJob?.cancel()
        refreshJob = viewModelScope.launch {
            _loading.value = true
            try {
            when (val r = repo.stats()) {
                is Outcome.Ok -> { _stats.value = r.value; _fromCache.value = false; _error.value = null }
                is Outcome.Err -> {
                    // Honest fallback: compute from the offline cache, labelled.
                    val items = repo.items.first()
                    _stats.value = InventoryRepository.statsFromCache(items)
                    _fromCache.value = true
                    _error.value = r.message
                }
            }
            } catch (t: kotlinx.coroutines.CancellationException) {
                throw t
            } catch (t: Throwable) {
                _error.value = t.message ?: "Something went wrong."
            } finally {
                _loading.value = false
            }
        }
    }
}

class SettingsViewModel(
    private val settingsRepo: SettingsRepository,
    private val repo: InventoryRepository,
    private val exportDir: File,
) : ViewModel() {
    val settings: StateFlow<ServerSettings> =
        settingsRepo.settings.stateIn(viewModelScope, SharingStarted.WhileSubscribed(5_000), ServerSettings())

    /** Null until DataStore first emits, so the toggle never flashes
     *  a wrong (off) state before the persisted choice loads. */
    val appLockSettings: StateFlow<AppLockSettings?> =
        settingsRepo.appLockSettings.stateIn(
            viewModelScope, SharingStarted.WhileSubscribed(5_000), null,
        )

    private val _message = MutableStateFlow<String?>(null)
    val message: StateFlow<String?> = _message.asStateFlow()
    private val queue = ActionQueue(viewModelScope) { t ->
        _message.value = t.message ?: "Something went wrong."
    }
    val busy: StateFlow<Boolean> = queue.busy

    fun clearMessage() { _message.value = null }

    fun reportError(message: String) { _message.value = message }

    fun beginSteamAuth(onUrl: (String) -> Unit) {
        viewModelScope.launch {
            val nonce = settingsRepo.beginSteamAuth()
            onUrl(com.agentic.inventory.data.importers.ImportParsers.steamOpenIdUrl(nonce))
        }
    }

    fun test(baseUrl: String, token: String, onResult: (Boolean) -> Unit = {}) {
        queue.enqueue {
            when (val r = repo.testConnection(ServerSettings(baseUrl, token))) {
                is Outcome.Ok -> {
                    _message.value = "Connected — server says \"${r.value}\"."
                    onResult(true)
                }
                is Outcome.Err -> { _message.value = r.message; onResult(false) }
            }
        }
    }

    /** onSaved receives whether the sync succeeded (setup stays put if not). */
    fun saveAndSync(
        baseUrl: String,
        token: String,
        onSaved: (Boolean) -> Unit = {},
    ) {
        queue.enqueue {
            var synced = false
            try {
                val changed = settingsRepo.saveServer(baseUrl, token)
                if (changed) {
                    // Different server/account: the old library, cover
                    // choices and image caches must not show under it.
                    repo.onServerChanged()
                }
                when (val r = repo.sync()) {
                    is Outcome.Ok -> {
                        _message.value = "Saved and synced."
                        synced = true
                    }
                    is Outcome.Err ->
                        _message.value = "Saved, but sync failed: ${r.message}"
                }
            } catch (t: kotlinx.coroutines.CancellationException) {
                throw t
            } catch (t: Throwable) {
                _message.value =
                    "Couldn't save: ${t.message ?: "something went wrong"}"
            }
            onSaved(synced)
        }
    }

    fun setDarkTheme(dark: Boolean?) {
        viewModelScope.launch { settingsRepo.saveDarkTheme(dark) }
    }

    fun setIsbnLookupEnabled(enabled: Boolean) {
        viewModelScope.launch { settingsRepo.saveIsbnLookupEnabled(enabled) }
    }

    /**
     * Persist the app-lock toggle. Turning it on is only called after
     * a successful authentication in Settings (so the user has proved
     * they can get back in); this just stores the choice.
     */
    fun setAppLockEnabled(enabled: Boolean) {
        viewModelScope.launch { settingsRepo.saveAppLockEnabled(enabled) }
    }

    fun setAppLockTimeout(timeout: AppLockTimeout) {
        viewModelScope.launch { settingsRepo.saveAppLockTimeout(timeout) }
    }

    val importerSettings: StateFlow<ImporterSettings> =
        settingsRepo.importerSettings.stateIn(
            viewModelScope, SharingStarted.WhileSubscribed(5_000), ImporterSettings(),
        )

    private suspend fun runImport(
        label: String,
        fetch: suspend (ImporterSettings) -> List<ImportCandidate>,
    ) {
        try {
            val saved = settingsRepo.importerSettingsNow()
            // Fetch + parse off the UI thread: a large CSV/JSON
            // parse on Main froze the screen (and risked an ANR).
            // The HTTP clients switch to IO themselves.
            val candidates = kotlinx.coroutines.withContext(
                Dispatchers.Default
            ) { fetch(saved) }
            if (candidates.isEmpty()) {
                _message.value = "$label returned no items to import."
                return
            }
            // importCandidates syncs first itself and aborts if
            // that fails, so de-duplication always sees the
            // server's library, never a stale/empty scoped cache.
            when (val r = repo.importCandidates(candidates)) {
                is Outcome.Ok -> _message.value =
                    "$label import: ${r.value.created} added, " +
                        "${r.value.skipped} already present, " +
                        "${r.value.failed} failed, ${r.value.covers} covers."
                is Outcome.Err -> _message.value = r.message
            }
        } catch (t: kotlinx.coroutines.CancellationException) {
            throw t
        } catch (t: Throwable) {
            _message.value = t.message ?: "$label import failed."
        }
    }

    fun saveImporterSettings(settings: ImporterSettings) {
        queue.enqueue {
            settingsRepo.saveImporterSettings(settings)
            _message.value = "Importer settings saved on this device."
        }
    }

    fun importSteam(settings: ImporterSettings) {
        queue.enqueue {
            settingsRepo.saveImporterSettings(settings)
            runImport("Steam") { saved ->
                require(saved.steamApiKey.isNotBlank()) {
                    "Enter your Steam Web API key first."
                }
                require(saved.steamId.isNotBlank()) {
                    "Sign in with Steam first (or enter your SteamID64)."
                }
                ImporterHttp().steamOwnedGames(saved.steamApiKey, saved.steamId)
            }
        }
    }

    fun importDiscogs(settings: ImporterSettings) {
        queue.enqueue {
            settingsRepo.saveImporterSettings(settings)
            runImport("Discogs") { saved ->
                require(saved.discogsUsername.isNotBlank() && saved.discogsToken.isNotBlank()) {
                    "Enter your Discogs username and personal access token first."
                }
                ImporterHttp().discogsCollection(saved.discogsToken, saved.discogsUsername)
            }
        }
    }

    fun importTrakt(settings: ImporterSettings) {
        queue.enqueue {
            settingsRepo.saveImporterSettings(settings)
            runImport("Trakt") { saved ->
                require(saved.traktUsername.isNotBlank() && saved.traktClientId.isNotBlank()) {
                    "Enter your Trakt username and API client ID first."
                }
                ImporterHttp().traktCollection(saved.traktClientId, saved.traktUsername)
            }
        }
    }

    /** CSV file contents read by the screen (Goodreads or generic). */
    fun importCsv(text: String, goodreads: Boolean) {
        queue.enqueue {
            runImport(if (goodreads) "Goodreads" else "CSV") {
                if (goodreads) ImportParsers.parseGoodreadsCsv(text)
                else ImportParsers.parseGenericCsv(text)
            }
        }
    }

    fun export(format: String, onFile: (File) -> Unit) {
        queue.enqueue {
            when (val r = repo.export(format, exportDir)) {
                is Outcome.Ok -> onFile(r.value)
                is Outcome.Err -> _message.value = r.message
            }
        }
    }
}

class ManageViewModel(private val repo: InventoryRepository) : ViewModel() {
    val categories: StateFlow<List<CategoryDto>> =
        repo.categories.stateIn(viewModelScope, SharingStarted.WhileSubscribed(5_000), emptyList())
    val locations: StateFlow<List<LocationDto>> =
        repo.locations.stateIn(viewModelScope, SharingStarted.WhileSubscribed(5_000), emptyList())

    private val _message = MutableStateFlow<String?>(null)
    val message: StateFlow<String?> = _message.asStateFlow()
    private val queue = ActionQueue(viewModelScope) { t ->
        _message.value = t.message ?: "Something went wrong."
    }
    val busy: StateFlow<Boolean> = queue.busy

    fun clearMessage() { _message.value = null }

    private fun <T> run(onOk: (T) -> Unit = {}, block: suspend () -> Outcome<T>) {
        queue.enqueue {
            when (val r = block()) {
                is Outcome.Ok -> onOk(r.value)
                is Outcome.Err -> _message.value = r.message
            }
        }
    } // ActionQueue.onError covers contract-breaking throws

    fun addCategory(name: String, color: String?, onAdded: () -> Unit = {}) =
        run({ onAdded() }) {
            repo.createCategory(
                CategoryUpsertDto(name.trim(), color = hexColorOrNull(color))
            )
        }

    /** Rename preserves the existing icon (and colour): the upsert
     *  replaces the whole row, so omitting icon would clear it. */
    fun renameCategory(id: Long, name: String, color: String?, icon: String? = null) =
        run {
            repo.updateCategory(
                id,
                CategoryUpsertDto(
                    name.trim(), icon = icon, color = hexColorOrNull(color),
                ),
            )
        }

    /** Server validates colour as hex-or-empty; never send anything else
     *  (e.g. a legacy non-hex value read back from an old database). */
    private fun hexColorOrNull(color: String?): String? =
        color?.trim()?.takeIf {
            Regex("^#([0-9A-Fa-f]{3}|[0-9A-Fa-f]{6}|[0-9A-Fa-f]{8})$").matches(it)
        }

    fun deleteCategory(id: Long, force: Boolean = false) =
        run { repo.deleteCategory(id, force) }

    fun addLocation(
        name: String,
        parentId: Long?,
        notes: String?,
        onAdded: () -> Unit = {},
    ) = run({ onAdded() }) {
        repo.createLocation(
            LocationUpsertDto(name.trim(), parentId, notes?.trim()?.ifBlank { null })
        )
    }

    fun updateLocation(id: Long, name: String, parentId: Long?, notes: String?) =
        run {
            repo.updateLocation(
                id,
                LocationUpsertDto(name.trim(), parentId, notes?.trim()?.ifBlank { null }),
            )
        }

    fun deleteLocation(id: Long, force: Boolean = false) =
        run { repo.deleteLocation(id, force) }

    companion object {
        /** All descendant ids of [id] (children, grandchildren, ...).
         *  Children map built once: O(n), not a full scan per node. */
        fun descendantIds(id: Long, locations: List<LocationDto>): Set<Long> {
            val children = locations.groupBy { it.parentId }
            val result = mutableSetOf<Long>()
            val queue = ArrayDeque(listOf(id))
            while (queue.isNotEmpty()) {
                val current = queue.removeFirst()
                children[current].orEmpty().forEach { child ->
                    if (result.add(child.id)) queue.add(child.id)
                }
            }
            return result
        }

        /** Parents that may be chosen for [id] without creating a cycle:
         *  everything except itself and its descendants. */
        fun allowedParents(
            id: Long?,
            locations: List<LocationDto>,
        ): List<LocationDto> {
            if (id == null) return locations
            val banned = descendantIds(id, locations) + id
            return locations.filter { it.id !in banned }
        }

        /** "House / Living room / Shelf A" path for display. */
        fun locationPath(location: LocationDto, locations: List<LocationDto>): String =
            locationPaths(locations)[location.id] ?: location.name

        /**
         * Paths for every location in one memoised pass, instead of
         * rebuilding the id map per row (O(n^2) in the list UI).
         * Cycles in server data terminate via the visiting set.
         */
        fun locationPaths(locations: List<LocationDto>): Map<Long, String> {
            val byId = locations.associateBy { it.id }
            val memo = mutableMapOf<Long, String>()
            fun path(id: Long, visiting: MutableSet<Long>): String {
                memo[id]?.let { return it }
                val loc = byId[id] ?: return ""
                if (!visiting.add(id)) return loc.name // cycle: stop
                val parent = loc.parentId?.takeIf { it in byId }
                val result = if (parent == null) {
                    loc.name
                } else {
                    path(parent, visiting) + " / " + loc.name
                }
                visiting.remove(id)
                memo[id] = result
                return result
            }
            locations.forEach { path(it.id, mutableSetOf()) }
            return memo
        }
    }
}

class ScanViewModel(private val repo: InventoryRepository) : ViewModel() {
    private val queue = ActionQueue(viewModelScope)
    val busy: StateFlow<Boolean> = queue.busy
    val batch = BatchScanState()

    /** Add a code to the batch and look it up in the background. */
    fun lookupBatch(code: String, format: String? = null) {
        val normalised = com.agentic.inventory.util.Barcode
            .normaliseForFormat(code, format)
        if (!batch.add(code, format)) return
        queue.enqueue {
            val result = try {
                repo.findByCode(normalised, format)
            } catch (t: kotlinx.coroutines.CancellationException) {
                throw t
            } catch (t: Throwable) {
                Outcome.Err(t.message ?: "Something went wrong.")
            }
            batch.resolve(normalised, result)
        }
    }
    private val inFlight = mutableSetOf<String>()

    /**
     * Look a scanned/typed code up. Err means "couldn't check" (offline /
     * server error) and must not be treated as "not in library".
     * A repeat scan of a code already being checked is de-duplicated;
     * a different code is queued, not dropped.
     */
    fun lookup(
        code: String,
        format: String? = null,
        onResult: (Outcome<ItemDto?>) -> Unit,
    ) {
        synchronized(inFlight) {
            if (!inFlight.add(code)) return
        }
        queue.enqueue {
            try {
                onResult(repo.findByCode(code, format))
            } catch (t: kotlinx.coroutines.CancellationException) {
                throw t
            } catch (t: Throwable) {
                // Never leave the scan screen waiting on a callback
                // that will not come.
                onResult(Outcome.Err(t.message ?: "Something went wrong."))
            } finally {
                synchronized(inFlight) { inFlight.remove(code) }
            }
        }
    }
}

/** One code in a batch scan session. */
data class BatchEntry(
    val code: String,
    val format: String? = null,
    /** Null while checking; then the matching item, if any. */
    val existing: ItemDto? = null,
    val checked: Boolean = false,
    val error: String? = null,
)

/**
 * Batch scanning: codes accumulate instead of navigating away on
 * the first hit, so a shelf can be checked in one pass. Each code
 * is looked up once (equivalence-aware, so ISBN-10 then ISBN-13 of
 * the same book is one entry); a failed check is shown as an error
 * entry, never as "new item".
 */
class BatchScanState {
    private val _entries = MutableStateFlow<List<BatchEntry>>(emptyList())
    val entries: StateFlow<List<BatchEntry>> = _entries.asStateFlow()

    // Every equivalent form of every batched code, for O(1)
    // duplicate checks: scanning all entries with Barcode.matches
    // per scan was O(batch^2) equivalence computations.
    private val knownCodes = mutableSetOf<String>()

    /** True if [code] is new to the batch and should be looked up. */
    @Synchronized
    fun add(code: String, format: String?): Boolean {
        val normalised = com.agentic.inventory.util.Barcode
            .normaliseForFormat(code, format)
        if (normalised.isEmpty()) return false
        if (_entries.value.size >= MAX_BATCH_ENTRIES) return false
        val equivalents = com.agentic.inventory.util.Barcode
            .equivalentCodes(normalised, format)
        if (equivalents.any { it in knownCodes }) return false
        knownCodes += equivalents
        _entries.update { it + BatchEntry(normalised, format) }
        return true
    }

    fun resolve(code: String, result: Outcome<ItemDto?>) {
        _entries.update { list ->
            list.map { entry ->
                if (entry.code != code) entry else when (result) {
                    is Outcome.Ok -> entry.copy(
                        existing = result.value, checked = true, error = null,
                    )
                    is Outcome.Err -> entry.copy(
                        checked = true, error = result.message,
                    )
                }
            }
        }
    }

    @Synchronized
    fun remove(code: String) {
        _entries.update { list -> list.filterNot { it.code == code } }
        knownCodes.clear()
        _entries.value.forEach {
            knownCodes += com.agentic.inventory.util.Barcode
                .equivalentCodes(it.code, it.format)
        }
    }

    @Synchronized
    fun clear() {
        _entries.value = emptyList()
        knownCodes.clear()
    }

    companion object {
        /** A shelf-check session, not a census; bounds UI/memory. */
        const val MAX_BATCH_ENTRIES = 1_000
    }
}

class ToolsViewModel(private val repo: InventoryRepository) : ViewModel() {
    private val _message = MutableStateFlow<String?>(null)
    val message: StateFlow<String?> = _message.asStateFlow()
    private val queue = ActionQueue(viewModelScope) { t ->
        _message.value = t.message ?: "Something went wrong."
    }
    val busy: StateFlow<Boolean> = queue.busy

    val items: StateFlow<List<ItemDto>> =
        repo.items.stateIn(viewModelScope, SharingStarted.WhileSubscribed(5_000), emptyList())
    val wishlist: StateFlow<List<com.agentic.inventory.data.db.WishlistEntity>> =
        repo.wishlist.stateIn(viewModelScope, SharingStarted.WhileSubscribed(5_000), emptyList())

    fun clearMessage() { _message.value = null }

    fun merge(keeperId: Long, duplicateIds: List<Long>, onDone: () -> Unit = {}) {
        queue.enqueue {
            when (val r = repo.mergeDuplicates(keeperId, duplicateIds)) {
                is Outcome.Ok -> {
                    _message.value = "Merged into “${r.value.title}”."
                    onDone()
                }
                is Outcome.Err -> _message.value = r.message
            }
        }
    }

    fun saveWishlist(
        item: com.agentic.inventory.data.db.WishlistEntity,
        onDone: () -> Unit = {},
    ) {
        queue.enqueue {
            when (val r = repo.saveWishlistItem(item)) {
                is Outcome.Ok -> onDone()
                is Outcome.Err -> _message.value = r.message
            }
        }
    }

    fun deleteWishlist(id: Long) {
        queue.enqueue {
            when (val r = repo.deleteWishlistItem(id)) {
                is Outcome.Ok -> Unit
                is Outcome.Err -> _message.value = r.message
            }
        }
    }

    fun refresh() {
        viewModelScope.launch { repo.sync() }
    }
}

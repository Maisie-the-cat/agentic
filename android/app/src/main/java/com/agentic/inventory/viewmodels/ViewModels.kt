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
import com.agentic.inventory.data.repository.InventoryRepository
import com.agentic.inventory.data.repository.Outcome
import com.agentic.inventory.data.repository.SettingsRepository
import java.io.File
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharingStarted
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.stateIn
import kotlinx.coroutines.launch

/** Manual DI container (no Hilt — keeps the build simple and fast). */
class AppContainer(
    val settingsRepository: SettingsRepository,
    val repository: InventoryRepository,
    val exportDir: File,
) {
    fun <T : ViewModel> factory(create: (AppContainer) -> T): ViewModelProvider.Factory =
        object : ViewModelProvider.Factory {
            @Suppress("UNCHECKED_CAST")
            override fun <VM : ViewModel> create(modelClass: Class<VM>): VM =
                create(this@AppContainer) as VM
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

    val visibleItems: StateFlow<List<ItemDto>> =
        combine(repo.items, _filter) { items, f -> filterAndSort(items, f) }
            .stateIn(viewModelScope, SharingStarted.WhileSubscribed(5_000), emptyList())

    val totalCount: StateFlow<Int> =
        repo.items.combine(_filter) { items, _ -> items.size }
            .stateIn(viewModelScope, SharingStarted.WhileSubscribed(5_000), 0)

    fun setQuery(q: String) { _filter.value = _filter.value.copy(query = q) }
    fun setCategory(id: Long?) { _filter.value = _filter.value.copy(categoryId = id) }
    fun setSort(s: SortOrder) { _filter.value = _filter.value.copy(sort = s) }
    fun toggleGrid() { _filter.value = _filter.value.copy(grid = !_filter.value.grid) }
    fun setLoanedOnly(v: Boolean) { _filter.value = _filter.value.copy(loanedOnly = v) }

    fun refresh() {
        if (_refreshing.value) return
        viewModelScope.launch {
            _refreshing.value = true
            repo.sync()
            _refreshing.value = false
        }
    }

    companion object {
        /** Pure filter/sort over the cache — works identically offline. */
        fun filterAndSort(items: List<ItemDto>, f: LibraryFilter): List<ItemDto> {
            val q = f.query.trim().lowercase()
            val filtered = items.filter { item ->
                (f.categoryId == null || item.categoryId == f.categoryId) &&
                    (!f.loanedOnly || item.activeLoan != null) &&
                    (q.isEmpty() ||
                        item.title.lowercase().contains(q) ||
                        (item.creator?.lowercase()?.contains(q) == true) ||
                        (item.barcode?.contains(q) == true) ||
                        (item.isbn?.lowercase()?.contains(q) == true) ||
                        item.tags.any { it.lowercase().contains(q) } ||
                        (item.platform?.lowercase()?.contains(q) == true) ||
                        (item.format?.lowercase()?.contains(q) == true))
            }
            return when (f.sort) {
                SortOrder.TITLE -> filtered.sortedBy { it.title.lowercase() }
                SortOrder.TITLE_DESC -> filtered.sortedByDescending { it.title.lowercase() }
                SortOrder.RECENT -> filtered.sortedByDescending { it.createdAt ?: "" }
                SortOrder.CREATOR -> filtered.sortedBy { (it.creator ?: "").lowercase() }
                SortOrder.RATING -> filtered.sortedByDescending { it.rating ?: 0 }
                SortOrder.VALUE -> filtered.sortedByDescending { it.purchasePriceCents ?: 0 }
            }
        }
    }
}

class ItemViewModel(private val repo: InventoryRepository) : ViewModel() {
    private val _message = MutableStateFlow<String?>(null)
    val message: StateFlow<String?> = _message.asStateFlow()
    private val _busy = MutableStateFlow(false)
    val busy: StateFlow<Boolean> = _busy.asStateFlow()

    val categories: StateFlow<List<CategoryDto>> =
        repo.categories.stateIn(viewModelScope, SharingStarted.WhileSubscribed(5_000), emptyList())
    val locations: StateFlow<List<LocationDto>> =
        repo.locations.stateIn(viewModelScope, SharingStarted.WhileSubscribed(5_000), emptyList())

    fun item(id: Long): StateFlow<ItemDto?> =
        repo.item(id).stateIn(viewModelScope, SharingStarted.WhileSubscribed(5_000), null)

    fun refreshItem(id: Long) { viewModelScope.launch { repo.refreshItem(id) } }
    fun clearMessage() { _message.value = null }

    private fun <T> run(onOk: (T) -> Unit = {}, block: suspend () -> Outcome<T>) {
        viewModelScope.launch {
            _busy.value = true
            when (val r = block()) {
                is Outcome.Ok -> onOk(r.value)
                is Outcome.Err -> _message.value = r.message
            }
            _busy.value = false
        }
    }

    fun save(id: Long?, body: ItemUpsertDto, onSaved: (ItemDto) -> Unit) =
        run(onSaved) { if (id == null) repo.createItem(body) else repo.updateItem(id, body) }

    fun delete(id: Long, onDeleted: () -> Unit) =
        run({ onDeleted() }) { repo.deleteItem(id) }

    fun uploadPhoto(itemId: Long, bytes: ByteArray, name: String, mime: String) =
        run { repo.uploadPhoto(itemId, bytes, name, mime) }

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

    /** Item titles from cache, for loans whose payload lacks item_title. */
    val items: StateFlow<List<ItemDto>> =
        repo.items.stateIn(viewModelScope, SharingStarted.WhileSubscribed(5_000), emptyList())

    fun refresh() {
        viewModelScope.launch {
            _loading.value = true
            when (val r = repo.activeLoans()) {
                is Outcome.Ok -> { _loans.value = r.value; _error.value = null }
                is Outcome.Err -> _error.value = r.message
            }
            _loading.value = false
        }
    }

    fun returnLoan(loan: LoanDto) {
        viewModelScope.launch {
            when (val r = repo.returnLoan(loan.id, loan.itemId)) {
                is Outcome.Ok -> refresh()
                is Outcome.Err -> _error.value = r.message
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

    fun refresh() {
        viewModelScope.launch {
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

    private val _message = MutableStateFlow<String?>(null)
    val message: StateFlow<String?> = _message.asStateFlow()
    private val _busy = MutableStateFlow(false)
    val busy: StateFlow<Boolean> = _busy.asStateFlow()

    fun clearMessage() { _message.value = null }

    fun test(baseUrl: String, token: String, onResult: (Boolean) -> Unit = {}) {
        viewModelScope.launch {
            _busy.value = true
            when (val r = repo.testConnection(ServerSettings(baseUrl, token))) {
                is Outcome.Ok -> { _message.value = "Connected — server says \"${r.value}\"."; onResult(true) }
                is Outcome.Err -> { _message.value = r.message; onResult(false) }
            }
            _busy.value = false
        }
    }

    fun saveAndSync(baseUrl: String, token: String, onSaved: () -> Unit = {}) {
        viewModelScope.launch {
            _busy.value = true
            settingsRepo.saveServer(baseUrl, token)
            when (val r = repo.sync()) {
                is Outcome.Ok -> _message.value = "Saved and synced."
                is Outcome.Err -> _message.value = "Saved, but sync failed: ${r.message}"
            }
            _busy.value = false
            onSaved()
        }
    }

    fun setDarkTheme(dark: Boolean?) {
        viewModelScope.launch { settingsRepo.saveDarkTheme(dark) }
    }

    fun export(format: String, onFile: (File) -> Unit) {
        viewModelScope.launch {
            _busy.value = true
            when (val r = repo.export(format, exportDir)) {
                is Outcome.Ok -> onFile(r.value)
                is Outcome.Err -> _message.value = r.message
            }
            _busy.value = false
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

    fun clearMessage() { _message.value = null }

    fun addCategory(name: String, color: String?) {
        viewModelScope.launch {
            when (val r = repo.createCategory(CategoryUpsertDto(name.trim(), color = color))) {
                is Outcome.Ok -> Unit
                is Outcome.Err -> _message.value = r.message
            }
        }
    }

    fun deleteCategory(id: Long) {
        viewModelScope.launch {
            when (val r = repo.deleteCategory(id)) {
                is Outcome.Ok -> Unit
                is Outcome.Err -> _message.value = r.message
            }
        }
    }

    fun addLocation(name: String, parentId: Long?, notes: String?) {
        viewModelScope.launch {
            when (val r = repo.createLocation(
                LocationUpsertDto(name.trim(), parentId, notes?.ifBlank { null })
            )) {
                is Outcome.Ok -> Unit
                is Outcome.Err -> _message.value = r.message
            }
        }
    }

    fun deleteLocation(id: Long) {
        viewModelScope.launch {
            when (val r = repo.deleteLocation(id)) {
                is Outcome.Ok -> Unit
                is Outcome.Err -> _message.value = r.message
            }
        }
    }
}

class ScanViewModel(private val repo: InventoryRepository) : ViewModel() {
    private val _busy = MutableStateFlow(false)
    val busy: StateFlow<Boolean> = _busy.asStateFlow()

    /** Look a scanned/typed code up; callback gets the item or null. */
    fun lookup(code: String, onResult: (ItemDto?) -> Unit) {
        viewModelScope.launch {
            _busy.value = true
            onResult(repo.findByCode(code))
            _busy.value = false
        }
    }
}

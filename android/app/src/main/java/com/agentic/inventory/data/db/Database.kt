package com.agentic.inventory.data.db

import androidx.room.Dao
import androidx.room.Database
import androidx.room.Entity
import androidx.room.Index
import androidx.room.Insert
import androidx.room.OnConflictStrategy
import androidx.room.PrimaryKey
import androidx.room.Query
import androidx.room.RoomDatabase
import androidx.room.migration.Migration
import androidx.sqlite.db.SupportSQLiteDatabase
import androidx.room.Transaction
import androidx.room.TypeConverter
import androidx.room.TypeConverters
import com.agentic.inventory.data.dto.CategoryDto
import com.agentic.inventory.data.dto.ItemDto
import com.agentic.inventory.data.dto.LoanDto
import com.agentic.inventory.data.dto.LocationDto
import kotlinx.coroutines.flow.Flow
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json

/**
 * Room offline cache. The server is the source of truth; this cache exists so
 * the library is browsable/searchable offline. Writes are NOT queued (see
 * README) — they require a connection.
 */

@Entity(
    tableName = "items",
    indices = [
        Index("categoryId"), Index("locationId"),
        Index("barcode"), Index("isbn"),
    ],
)
data class ItemEntity(
    @PrimaryKey val id: Long,
    val title: String,
    val creator: String?,
    val categoryId: Long?,
    val categoryName: String?,
    val format: String?,
    val platform: String?,
    val condition: String?,
    val locationId: Long?,
    val locationName: String?,
    val barcode: String?,
    val isbn: String?,
    val purchasePriceCents: Long?,
    val purchaseDate: String?,
    val purchaseSource: String?,
    val notes: String?,
    val rating: Int?,
    val tags: List<String>,
    val photoIds: List<Long>,
    val loanId: Long?,
    val loanBorrower: String?,
    val loanedAt: String?,
    val loanDueAt: String?,
    val createdAt: String?,
    val updatedAt: String?,
) {
    val isLoaned: Boolean get() = loanId != null

    fun toDto(): ItemDto = ItemDto(
        id = id, title = title, creator = creator,
        categoryId = categoryId, categoryName = categoryName ?: "",
        format = format, platform = platform, condition = condition,
        locationId = locationId, locationName = locationName ?: "",
        barcode = barcode, isbn = isbn,
        purchasePriceCents = purchasePriceCents, purchaseDate = purchaseDate,
        purchaseSource = purchaseSource, notes = notes, rating = rating,
        tags = tags, photoIds = photoIds,
        activeLoan = loanId?.let {
            LoanDto(
                id = it, itemId = id, borrower = loanBorrower ?: "",
                loanedAt = loanedAt, dueAt = loanDueAt,
            )
        },
        createdAt = createdAt, updatedAt = updatedAt,
    )

    companion object {
        fun fromDto(d: ItemDto): ItemEntity = ItemEntity(
            id = d.id, title = d.title, creator = d.creator,
            categoryId = d.categoryId, categoryName = d.categoryName,
            format = d.format, platform = d.platform, condition = d.condition,
            locationId = d.locationId, locationName = d.locationName,
            barcode = d.barcode, isbn = d.isbn,
            purchasePriceCents = d.purchasePriceCents, purchaseDate = d.purchaseDate,
            purchaseSource = d.purchaseSource, notes = d.notes, rating = d.rating,
            tags = d.tags, photoIds = d.photoIds,
            loanId = d.activeLoan?.id, loanBorrower = d.activeLoan?.borrower,
            loanedAt = d.activeLoan?.loanedAt, loanDueAt = d.activeLoan?.dueAt,
            createdAt = d.createdAt, updatedAt = d.updatedAt,
        )
    }
}

@Entity(tableName = "categories")
data class CategoryEntity(
    @PrimaryKey val id: Long,
    val name: String,
    val icon: String?,
    val color: String?,
) {
    fun toDto() = CategoryDto(id, name, icon, color)
    companion object {
        fun fromDto(d: CategoryDto) = CategoryEntity(d.id, d.name, d.icon, d.color)
    }
}

@Entity(tableName = "locations")
data class LocationEntity(
    @PrimaryKey val id: Long,
    val name: String,
    val parentId: Long?,
    val notes: String?,
) {
    fun toDto() = LocationDto(id, name, parentId, notes)
    companion object {
        fun fromDto(d: LocationDto) = LocationEntity(d.id, d.name, d.parentId, d.notes)
    }
}

class Converters {
    @TypeConverter fun stringsToJson(v: List<String>): String = Json.encodeToString(v)
    @TypeConverter fun jsonToStrings(v: String): List<String> =
        runCatching { Json.decodeFromString<List<String>>(v) }.getOrDefault(emptyList())
    @TypeConverter fun longsToJson(v: List<Long>): String = Json.encodeToString(v)
    @TypeConverter fun jsonToLongs(v: String): List<Long> =
        runCatching { Json.decodeFromString<List<Long>>(v) }.getOrDefault(emptyList())
}

data class ItemCodeRow(val id: Long, val barcode: String?, val isbn: String?)

@Dao
interface ItemDao {
    @Query("SELECT * FROM items ORDER BY title COLLATE NOCASE ASC")
    fun observeAll(): Flow<List<ItemEntity>>

    @Query("SELECT * FROM items WHERE id = :id")
    fun observeById(id: Long): Flow<ItemEntity?>

    @Query("SELECT * FROM items WHERE barcode = :code COLLATE NOCASE OR isbn = :code COLLATE NOCASE LIMIT 1")
    suspend fun findByCode(code: String): ItemEntity?

    @Query("SELECT * FROM items")
    suspend fun allOnce(): List<ItemEntity>

    /** Id + codes only, for equivalence scans (no notes/tags load). */
    @Query(
        "SELECT id, barcode, isbn FROM items " +
            "WHERE barcode IS NOT NULL OR isbn IS NOT NULL"
    )
    suspend fun allCodes(): List<ItemCodeRow>

    @Query("SELECT * FROM items WHERE id = :id")
    suspend fun byId(id: Long): ItemEntity?

    @Query("DELETE FROM items WHERE id IN (:ids)")
    suspend fun deleteByIds(ids: List<Long>)

    @Insert(onConflict = OnConflictStrategy.REPLACE)
    suspend fun upsertAll(items: List<ItemEntity>)

    @Insert(onConflict = OnConflictStrategy.REPLACE)
    suspend fun upsert(item: ItemEntity)

    @Query("DELETE FROM items WHERE id = :id")
    suspend fun delete(id: Long)

    /** After a force category delete: mirror the server clearing the ref. */
    @Query("UPDATE items SET categoryId = NULL, categoryName = NULL WHERE categoryId = :id")
    suspend fun clearCategory(id: Long)

    @Query("UPDATE items SET locationId = NULL, locationName = NULL WHERE locationId = :id")
    suspend fun clearLocation(id: Long)

    /** After a category rename: mirror the new name on cached items. */
    @Query("UPDATE items SET categoryName = :name WHERE categoryId = :id")
    suspend fun renameCategory(id: Long, name: String)

    @Query("UPDATE items SET locationName = :name WHERE locationId = :id")
    suspend fun renameLocation(id: Long, name: String)

    @Query("DELETE FROM items")
    suspend fun clear()

    /**
     * Replace the cache contents with [items] in one transaction,
     * writing only rows that actually changed (no clear+reinsert of an
     * unchanged library on every sync: fewer writes, no UI flicker from
     * rows briefly disappearing).
     */
    @Transaction
    suspend fun replaceAll(items: List<ItemEntity>) {
        val existing = allOnce().associateBy { it.id }
        val incomingIds = items.mapTo(HashSet()) { it.id }
        val removed = existing.keys.filter { it !in incomingIds }
        // Chunk IN (...) lists well under SQLite's variable limit.
        removed.chunked(400).forEach { deleteByIds(it) }
        val changed = items.filter { existing[it.id] != it }
        if (changed.isNotEmpty()) upsertAll(changed)
    }
}

@Dao
interface CategoryDao {
    @Query("SELECT * FROM categories ORDER BY name COLLATE NOCASE ASC")
    fun observeAll(): Flow<List<CategoryEntity>>

    @Query("SELECT * FROM categories")
    suspend fun allOnce(): List<CategoryEntity>

    @Query("DELETE FROM categories WHERE id IN (:ids)")
    suspend fun deleteByIds(ids: List<Long>)

    @Insert(onConflict = OnConflictStrategy.REPLACE)
    suspend fun upsertAll(items: List<CategoryEntity>)

    @Insert(onConflict = OnConflictStrategy.REPLACE)
    suspend fun upsert(item: CategoryEntity)

    @Query("DELETE FROM categories WHERE id = :id")
    suspend fun delete(id: Long)

    @Query("DELETE FROM categories")
    suspend fun clear()

    /**
     * Replace the cache contents with [items] in one transaction,
     * writing only rows that actually changed (no clear+reinsert of an
     * unchanged library on every sync: fewer writes, no UI flicker from
     * rows briefly disappearing).
     */
    @Transaction
    suspend fun replaceAll(items: List<CategoryEntity>) {
        val existing = allOnce().associateBy { it.id }
        val incomingIds = items.mapTo(HashSet()) { it.id }
        val removed = existing.keys.filter { it !in incomingIds }
        // Chunk IN (...) lists well under SQLite's variable limit.
        removed.chunked(400).forEach { deleteByIds(it) }
        val changed = items.filter { existing[it.id] != it }
        if (changed.isNotEmpty()) upsertAll(changed)
    }
}

@Dao
interface LocationDao {
    @Query("SELECT * FROM locations ORDER BY name COLLATE NOCASE ASC")
    fun observeAll(): Flow<List<LocationEntity>>

    @Query("SELECT * FROM locations")
    suspend fun allOnce(): List<LocationEntity>

    @Query("DELETE FROM locations WHERE id IN (:ids)")
    suspend fun deleteByIds(ids: List<Long>)

    @Insert(onConflict = OnConflictStrategy.REPLACE)
    suspend fun upsertAll(items: List<LocationEntity>)

    @Insert(onConflict = OnConflictStrategy.REPLACE)
    suspend fun upsert(item: LocationEntity)

    @Query("DELETE FROM locations WHERE id = :id")
    suspend fun delete(id: Long)

    /** After a force location delete: children become top-level. */
    @Query("UPDATE locations SET parentId = NULL WHERE parentId = :id")
    suspend fun clearParent(id: Long)

    @Query("DELETE FROM locations")
    suspend fun clear()

    /**
     * Replace the cache contents with [items] in one transaction,
     * writing only rows that actually changed (no clear+reinsert of an
     * unchanged library on every sync: fewer writes, no UI flicker from
     * rows briefly disappearing).
     */
    @Transaction
    suspend fun replaceAll(items: List<LocationEntity>) {
        val existing = allOnce().associateBy { it.id }
        val incomingIds = items.mapTo(HashSet()) { it.id }
        val removed = existing.keys.filter { it !in incomingIds }
        // Chunk IN (...) lists well under SQLite's variable limit.
        removed.chunked(400).forEach { deleteByIds(it) }
        val changed = items.filter { existing[it.id] != it }
        if (changed.isNotEmpty()) upsertAll(changed)
    }
}

/**
 * A wishlist entry. Device-local by design: the server has no
 * wishlist table, so this lives only on this phone and is labelled
 * as such in the UI. Prices are entered by hand — the app does not
 * scrape shops — and "price watch" means flagging when the entered
 * current price reaches the target.
 */
@Entity(tableName = "wishlist")
data class WishlistEntity(
    @PrimaryKey(autoGenerate = true) val id: Long = 0,
    val title: String,
    val creator: String? = null,
    val barcode: String? = null,
    val targetPriceCents: Long? = null,
    val currentPriceCents: Long? = null,
    val shop: String? = null,
    val notes: String? = null,
    val createdAt: String? = null,
) {
    /** True when a known current price is at or below the target. */
    val atTarget: Boolean
        get() = targetPriceCents != null && currentPriceCents != null &&
            currentPriceCents <= targetPriceCents
}

@Dao
interface WishlistDao {
    @Query("SELECT * FROM wishlist ORDER BY title COLLATE NOCASE ASC")
    fun observeAll(): Flow<List<WishlistEntity>>

    @Insert(onConflict = OnConflictStrategy.REPLACE)
    suspend fun upsert(item: WishlistEntity): Long

    @Query("DELETE FROM wishlist WHERE id = :id")
    suspend fun delete(id: Long)

    @Query("DELETE FROM wishlist")
    suspend fun clear()
}

/** v2 -> v3 adds the wishlist table; the cache tables are untouched. */
val MIGRATION_2_3 = object : Migration(2, 3) {
    override fun migrate(db: SupportSQLiteDatabase) {
        db.execSQL(
            "CREATE TABLE IF NOT EXISTS wishlist (" +
                "id INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL, " +
                "title TEXT NOT NULL, creator TEXT, barcode TEXT, " +
                "targetPriceCents INTEGER, currentPriceCents INTEGER, " +
                "shop TEXT, notes TEXT, createdAt TEXT)"
        )
    }
}

@Database(
    entities = [
        ItemEntity::class, CategoryEntity::class, LocationEntity::class,
        WishlistEntity::class,
    ],
    version = 3,
    exportSchema = false,
)
@TypeConverters(Converters::class)
abstract class InventoryDatabase : RoomDatabase() {
    abstract fun items(): ItemDao
    abstract fun categories(): CategoryDao
    abstract fun locations(): LocationDao
    abstract fun wishlist(): WishlistDao
}

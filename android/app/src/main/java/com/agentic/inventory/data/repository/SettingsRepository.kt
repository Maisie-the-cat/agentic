package com.agentic.inventory.data.repository

import android.content.Context
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Base64
import androidx.datastore.core.handlers.ReplaceFileCorruptionHandler
import androidx.datastore.preferences.core.booleanPreferencesKey
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.emptyPreferences
import androidx.datastore.preferences.core.intPreferencesKey
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.datastore.preferences.preferencesDataStore
import com.agentic.inventory.data.api.ServerSettings
import com.agentic.inventory.data.api.normaliseBaseUrl
import com.agentic.inventory.security.AppLockSettings
import com.agentic.inventory.security.AppLockTimeout
import java.security.MessageDigest
import java.security.KeyStore
import android.security.keystore.KeyPermanentlyInvalidatedException
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock

private val Context.dataStore by preferencesDataStore(
    name = "settings",
    // A corrupted settings file must not crash-loop the app: start clean
    // (the user re-pairs) instead of throwing on every read.
    corruptionHandler = ReplaceFileCorruptionHandler { emptyPreferences() },
)

/**
 * AES-256-GCM token encryption. The key lives in the Android Keystore
 * (hardware-backed where available) and never leaves it; DataStore only
 * holds Base64(iv || ciphertext). Pure cipher helpers are split out so the
 * round-trip is unit-testable on the JVM with a generated key.
 */
object TokenCrypto {
    private const val TRANSFORMATION = "AES/GCM/NoPadding"
    private const val IV_BYTES = 12
    private const val TAG_BITS = 128

    fun encrypt(key: SecretKey, plaintext: String): ByteArray {
        val cipher = Cipher.getInstance(TRANSFORMATION)
        cipher.init(Cipher.ENCRYPT_MODE, key)
        return cipher.iv + cipher.doFinal(plaintext.toByteArray(Charsets.UTF_8))
    }

    fun decrypt(key: SecretKey, payload: ByteArray): String {
        require(payload.size > IV_BYTES) { "ciphertext too short" }
        val cipher = Cipher.getInstance(TRANSFORMATION)
        cipher.init(
            Cipher.DECRYPT_MODE, key,
            GCMParameterSpec(TAG_BITS, payload.copyOfRange(0, IV_BYTES)),
        )
        return String(
            cipher.doFinal(payload.copyOfRange(IV_BYTES, payload.size)),
            Charsets.UTF_8,
        )
    }
}

/** User-supplied importer credentials (see SettingsRepository). */
data class ImporterSettings(
    val steamApiKey: String = "",
    val steamId: String = "",
    val discogsToken: String = "",
    val discogsUsername: String = "",
    val traktClientId: String = "",
    val traktUsername: String = "",
) {
    // Credentials must never reach a log/crash report via toString().
    override fun toString(): String =
        "ImporterSettings(steamApiKey=<redacted>, steamId=$steamId, " +
            "discogsToken=<redacted>, discogsUsername=$discogsUsername, " +
            "traktClientId=<redacted>, traktUsername=$traktUsername)"
}

private object KeystoreKey {
    private const val ALIAS = "agentic_inventory_token_key"

    @Synchronized
    fun get(): SecretKey {
        val keyStore = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
        (keyStore.getEntry(ALIAS, null) as? KeyStore.SecretKeyEntry)?.let {
            return it.secretKey
        }
        val generator = KeyGenerator.getInstance(
            KeyProperties.KEY_ALGORITHM_AES, "AndroidKeyStore",
        )
        generator.init(
            KeyGenParameterSpec.Builder(
                ALIAS,
                KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT,
            )
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                .setKeySize(256)
                .build()
        )
        return generator.generateKey()
    }

    /** Drop the key (e.g. after invalidation) so [get] mints a fresh one. */
    @Synchronized
    fun delete() {
        runCatching {
            KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
                .deleteEntry(ALIAS)
        }
    }
}

/**
 * Server URL, Bearer token and theme choice in DataStore Preferences.
 * The token is encrypted with a Keystore key (see [TokenCrypto]); a legacy
 * plaintext token from earlier versions is migrated on first read and the
 * plaintext copy removed.
 */
class SettingsRepository(private val context: Context) {

    private object Keys {
        val BASE_URL = stringPreferencesKey("server_base_url")
        val TOKEN_ENCRYPTED = stringPreferencesKey("server_token_encrypted")
        /** Legacy plaintext key (pre-encryption); migrated then removed. */
        val TOKEN_PLAINTEXT = stringPreferencesKey("server_token")
        val DARK_THEME = booleanPreferencesKey("dark_theme")
        val ISBN_LOOKUP = booleanPreferencesKey("isbn_lookup_enabled")
        val COVER_PHOTOS = stringPreferencesKey("cover_photos")
        /** Identity hash of the server+token the local cache belongs to. */
        val CACHE_OWNER = stringPreferencesKey("cache_owner")
        val HAS_DARK_THEME = booleanPreferencesKey("has_dark_theme")
        /** Opt-in biometric app lock; absent = off (the default). */
        val APP_LOCK_ENABLED = booleanPreferencesKey("app_lock_enabled")
        val APP_LOCK_TIMEOUT_SECONDS =
            intPreferencesKey("app_lock_timeout_seconds")
        /** Opt-in crash reporting; absent = off (the default). */
        val CRASH_REPORTING_ENABLED =
            booleanPreferencesKey("crash_reporting_enabled")
        // Importer credentials, each Keystore-encrypted like the
        // server token and never sent to the agentic server.
        val STEAM_API_KEY_ENCRYPTED = stringPreferencesKey("steam_api_key_encrypted")
        val STEAM_ID = stringPreferencesKey("steam_id")
        val STEAM_AUTH_NONCE = stringPreferencesKey("steam_auth_nonce")
        val DISCOGS_TOKEN_ENCRYPTED = stringPreferencesKey("discogs_token_encrypted")
        val DISCOGS_USERNAME = stringPreferencesKey("discogs_username")
        val TRAKT_CLIENT_ID_ENCRYPTED = stringPreferencesKey("trakt_client_id_encrypted")
        val TRAKT_USERNAME = stringPreferencesKey("trakt_username")
        /** Delta-sync cursor, stored as "<cacheOwner>|<cursor>". */
        val SYNC_CURSOR = stringPreferencesKey("sync_cursor")
        /** Opt-in loan reminder notifications; absent = off. */
        val LOAN_REMINDERS = booleanPreferencesKey("loan_reminders_enabled")
    }

    /** Serialises read-modify-write sequences (migration, saveServer)
     *  against each other; DataStore edits alone don't cover those. */
    private val mutex = Mutex()

    // Decrypting via the Keystore on every DataStore emission (theme
    // change, cover-photo pick, ...) is wasted work; cache by ciphertext.
    @Volatile private var decryptCache: Pair<String, String>? = null

    private fun decryptToken(stored: String?): String {
        if (stored.isNullOrEmpty()) return ""
        decryptCache?.let { if (it.first == stored) return it.second }
        // If the Keystore key is gone (e.g. restored backup on a new phone)
        // decryption fails: report "no token" so the user re-pairs, rather
        // than crashing or sending garbage to the server.
        val decrypted = runCatching {
            TokenCrypto.decrypt(KeystoreKey.get(), Base64.decode(stored, Base64.NO_WRAP))
        }.getOrDefault("")
        if (decrypted.isNotEmpty()) decryptCache = stored to decrypted
        return decrypted
    }

    private fun encryptToken(token: String): String {
        // Only a *permanently* invalidated key (lock-screen change
        // etc.) is dropped and replaced: any token under it was
        // already unreadable, and re-pairing must work. A transient
        // Keystore failure must never destroy the key — and with it
        // the still-valid stored token — so it propagates and the
        // save fails with the old credential intact.
        val payload = try {
            TokenCrypto.encrypt(KeystoreKey.get(), token)
        } catch (e: Exception) {
            if (!isPermanentlyInvalidated(e)) throw e
            KeystoreKey.delete()
            TokenCrypto.encrypt(KeystoreKey.get(), token)
        }
        return Base64.encodeToString(payload, Base64.NO_WRAP)
    }

    private fun isPermanentlyInvalidated(e: Throwable): Boolean {
        var cause: Throwable? = e
        while (cause != null) {
            if (cause is KeyPermanentlyInvalidatedException) {
                return true
            }
            cause = cause.cause
        }
        return false
    }

    val settings: Flow<ServerSettings> = context.dataStore.data.map { prefs ->
        ServerSettings(
            baseUrl = prefs[Keys.BASE_URL] ?: "",
            // Plaintext is read only for one-time migration when no
            // encrypted token exists yet. If an encrypted token exists
            // but cannot be decrypted (key invalidated/lost), the token
            // is empty and the user must re-pair — never a plaintext
            // fallback.
            token = if (prefs[Keys.TOKEN_ENCRYPTED] != null) {
                decryptToken(prefs[Keys.TOKEN_ENCRYPTED])
            } else {
                prefs[Keys.TOKEN_PLAINTEXT] ?: ""
            },
            // Dark is the default: only an explicit choice overrides
            // it. HAS_DARK_THEME absent = never chosen (dark);
            // false = legacy explicit "follow system"; true with no
            // DARK_THEME value = explicit "follow system" (current).
            darkTheme = when (prefs[Keys.HAS_DARK_THEME]) {
                null -> true
                false -> null
                true -> prefs[Keys.DARK_THEME]
            },
            isbnLookupEnabled = prefs[Keys.ISBN_LOOKUP] ?: false,
        )
    }.distinctUntilChanged()

    suspend fun current(): ServerSettings = mutex.withLock { currentLocked() }

    private suspend fun currentLocked(): ServerSettings {
        val current = settings.first()
        // One-time migration of a legacy plaintext token.
        val prefs = context.dataStore.data.first()
        if (prefs[Keys.TOKEN_PLAINTEXT] != null) {
            if (prefs[Keys.TOKEN_ENCRYPTED] == null) {
                // Migrate: encrypt the plaintext token, remove plaintext.
                saveServerLocked(current.baseUrl, current.token)
            } else {
                // Encrypted token already exists; just scrub plaintext
                // without touching it (even if it no longer decrypts,
                // the user re-pairs rather than reviving an old token).
                context.dataStore.edit { it.remove(Keys.TOKEN_PLAINTEXT) }
            }
        }
        mirrorServerBaseUrl(current.baseUrl)
        return current
    }

    companion object {
        private const val MAX_COVER_PHOTOS = 5_000

        /** "1:7,2:9" -> {1=7, 2=9}; malformed entries ignored. Pure. */
        fun parseCoverPhotos(raw: String?): Map<Long, Long> =
            raw?.split(",")?.mapNotNull { entry ->
                val parts = entry.split(":")
                val item = parts.getOrNull(0)?.toLongOrNull()
                val photo = parts.getOrNull(1)?.toLongOrNull()
                if (item != null && photo != null) item to photo else null
            }?.toMap() ?: emptyMap()
    }

    /**
     * Identity of a server+token pair, for cache scoping. A hash, so the
     * stored value is not itself a credential. Null when unconfigured.
     */
    fun cacheOwnerFor(baseUrl: String, token: String): String? {
        val base = normaliseBaseUrl(baseUrl) ?: return null
        if (token.isBlank()) return null
        val digest = MessageDigest.getInstance("SHA-256")
            .digest("$base\u0000${token.trim()}".toByteArray(Charsets.UTF_8))
        return digest.joinToString("") { "%02x".format(it.toInt() and 0xFF) }
    }

    /** Owner identity the Room/cover/Coil caches currently belong to. */
    suspend fun cacheOwner(): String? =
        context.dataStore.data.first()[Keys.CACHE_OWNER]

    suspend fun setCacheOwner(owner: String?) {
        context.dataStore.edit { prefs ->
            if (owner == null) prefs.remove(Keys.CACHE_OWNER)
            else prefs[Keys.CACHE_OWNER] = owner
        }
    }

    /**
     * Save server+token. Returns true if the server identity changed
     * (different normalised URL or token, including first configure /
     * unconfigure): device-local cover-photo choices and the stored
     * cache identity are cleared in the same edit, so a process death
     * before the caller clears Room + image caches cannot resurrect
     * the old library under the new server; the caller then clears
     * Room + image caches.
     */
    suspend fun saveServer(baseUrl: String, token: String): Boolean =
        mutex.withLock { saveServerLocked(baseUrl, token) }

    private suspend fun saveServerLocked(baseUrl: String, token: String): Boolean {
        val trimmedToken = token.trim()
        val newOwner = cacheOwnerFor(baseUrl, trimmedToken)
        var changed = false
        context.dataStore.edit { prefs ->
            val oldOwner = cacheOwnerFor(
                prefs[Keys.BASE_URL] ?: "",
                decryptToken(prefs[Keys.TOKEN_ENCRYPTED]),
            )
            changed = oldOwner != newOwner
            prefs[Keys.BASE_URL] = baseUrl.trim()
            if (trimmedToken.isEmpty()) {
                prefs.remove(Keys.TOKEN_ENCRYPTED)
            } else {
                prefs[Keys.TOKEN_ENCRYPTED] = encryptToken(trimmedToken)
            }
            prefs.remove(Keys.TOKEN_PLAINTEXT)
            if (changed) {
                prefs.remove(Keys.COVER_PHOTOS)
                // Drop the cache identity in the SAME edit as the new
                // server/token: if the process dies before the caller
                // clears Room/Coil, the first cache read after restart
                // sees stored != current and shows empty, never the
                // previous server's library under the new server.
                prefs.remove(Keys.CACHE_OWNER)
                prefs.remove(Keys.SYNC_CURSOR)
            }
        }
        decryptCache = null
        mirrorServerBaseUrl(baseUrl)
        return changed
    }

    /**
     * Stored delta-sync cursor for [owner], or null if none or it
     * belongs to a different server identity (a cursor from another
     * server would silently skip changes).
     */
    suspend fun syncCursor(owner: String?): String? {
        if (owner == null) return null
        val raw = context.dataStore.data.first()[Keys.SYNC_CURSOR] ?: return null
        val sep = raw.indexOf('|')
        if (sep < 0 || raw.substring(0, sep) != owner) return null
        return raw.substring(sep + 1).ifBlank { null }
    }

    suspend fun setSyncCursor(owner: String?, cursor: String?) {
        context.dataStore.edit { prefs ->
            if (owner == null || cursor.isNullOrBlank()) {
                prefs.remove(Keys.SYNC_CURSOR)
            } else {
                prefs[Keys.SYNC_CURSOR] = "$owner|$cursor"
            }
        }
    }

    val loanRemindersEnabled: Flow<Boolean> =
        context.dataStore.data.map { it[Keys.LOAN_REMINDERS] ?: false }
            .distinctUntilChanged()

    suspend fun setLoanRemindersEnabled(enabled: Boolean) {
        context.dataStore.edit { prefs -> prefs[Keys.LOAN_REMINDERS] = enabled }
    }

    suspend fun clearCoverPhotos() {
        context.dataStore.edit { it.remove(Keys.COVER_PHOTOS) }
    }

    suspend fun saveIsbnLookupEnabled(enabled: Boolean) {
        context.dataStore.edit { prefs -> prefs[Keys.ISBN_LOOKUP] = enabled }
    }

    /**
     * Opt-in app lock, kept separate from [ServerSettings] (it is a
     * device-local UI gate, not server configuration). Defaults to
     * off with a 1-minute background timeout.
     */
    /**
     * App-lock enabled is mirrored in a separate SharedPreferences
     * file: if the DataStore file corrupts and is replaced with
     * empty preferences, the opt-in must not silently reset to off
     * (fail open). The mirror is only a fallback when the DataStore
     * key is absent; an explicit stored value always wins.
     */
    private val appLockMirror by lazy {
        context.getSharedPreferences("app_lock_mirror", Context.MODE_PRIVATE)
    }

    /**
     * Synchronous mirror of the configured server's normalised
     * base URL. The crash handler runs on the crashing thread and
     * cannot suspend on DataStore, but queued crash reports must
     * record which server they belong to so they are never
     * uploaded to a different server configured later. The base
     * URL is not a secret (it is plaintext in DataStore too); the
     * token is never mirrored. Updated on every save and every
     * settings read, so pre-existing installs populate it on
     * first launch after upgrade.
     */
    private val serverMirror by lazy {
        context.getSharedPreferences("server_mirror", Context.MODE_PRIVATE)
    }

    /** Normalised base URL of the configured server, or null. */
    fun cachedServerBaseUrl(): String? =
        serverMirror.getString("base_url", null)?.takeIf { it.isNotBlank() }

    private fun mirrorServerBaseUrl(baseUrl: String) {
        val normalised = normaliseBaseUrl(baseUrl)
        serverMirror.edit().apply {
            if (normalised == null) remove("base_url")
            else putString("base_url", normalised)
        }.apply()
    }

    /** Synchronous app-lock check (mirror), for background work
     *  that must not run while the lock is engaged. */
    fun appLockEnabledCached(): Boolean =
        appLockMirror.getBoolean("enabled", false)

    val appLockSettings: Flow<AppLockSettings> =
        context.dataStore.data.map { prefs ->
            AppLockSettings(
                enabled = prefs[Keys.APP_LOCK_ENABLED]
                    ?: appLockMirror.getBoolean("enabled", false),
                timeout = AppLockTimeout.fromSeconds(
                    prefs[Keys.APP_LOCK_TIMEOUT_SECONDS]
                ),
            )
        }.distinctUntilChanged()

    suspend fun saveAppLockEnabled(enabled: Boolean) {
        // Mirror first (synchronous commit), then DataStore: a crash
        // between them still fails closed for "enabled".
        appLockMirror.edit().putBoolean("enabled", enabled).commit()
        context.dataStore.edit { prefs ->
            prefs[Keys.APP_LOCK_ENABLED] = enabled
        }
    }

    suspend fun saveAppLockTimeout(timeout: AppLockTimeout) {
        context.dataStore.edit { prefs ->
            prefs[Keys.APP_LOCK_TIMEOUT_SECONDS] = timeout.seconds
        }
    }

    /**
     * Opt-in local crash reporting (default off), kept separate
     * from [ServerSettings]: it gates uploading queued crash
     * reports to the user's own server, nothing else. Turning it
     * off does not by itself delete already-queued reports — the
     * reports screen clears the queue when the user switches it
     * off there, and queued reports can always be deleted without
     * enabling upload.
     */
    val crashReportingEnabled: Flow<Boolean> =
        context.dataStore.data.map { prefs ->
            prefs[Keys.CRASH_REPORTING_ENABLED] ?: false
        }.distinctUntilChanged()

    suspend fun crashReportingEnabledNow(): Boolean =
        crashReportingEnabled.first()

    suspend fun saveCrashReportingEnabled(enabled: Boolean) {
        context.dataStore.edit { prefs ->
            prefs[Keys.CRASH_REPORTING_ENABLED] = enabled
        }
    }

    /**
     * Importer credentials. Keys/tokens are Keystore-encrypted at
     * rest (same mechanism as the server token); usernames and the
     * SteamID64 are identifiers, not secrets. Nothing here is ever
     * sent to the agentic server.
     */
    val importerSettings: Flow<ImporterSettings> =
        context.dataStore.data.map { prefs ->
            ImporterSettings(
                steamApiKey = decryptToken(prefs[Keys.STEAM_API_KEY_ENCRYPTED]),
                steamId = prefs[Keys.STEAM_ID] ?: "",
                discogsToken = decryptToken(prefs[Keys.DISCOGS_TOKEN_ENCRYPTED]),
                discogsUsername = prefs[Keys.DISCOGS_USERNAME] ?: "",
                traktClientId = decryptToken(prefs[Keys.TRAKT_CLIENT_ID_ENCRYPTED]),
                traktUsername = prefs[Keys.TRAKT_USERNAME] ?: "",
            )
        }.distinctUntilChanged()

    suspend fun importerSettingsNow(): ImporterSettings = importerSettings.first()

    suspend fun saveImporterSettings(settings: ImporterSettings) {
        context.dataStore.edit { prefs ->
            fun putEncrypted(key: androidx.datastore.preferences.core.Preferences.Key<String>, value: String) {
                if (value.isBlank()) prefs.remove(key)
                else prefs[key] = encryptToken(value.trim())
            }
            putEncrypted(Keys.STEAM_API_KEY_ENCRYPTED, settings.steamApiKey)
            putEncrypted(Keys.DISCOGS_TOKEN_ENCRYPTED, settings.discogsToken)
            putEncrypted(Keys.TRAKT_CLIENT_ID_ENCRYPTED, settings.traktClientId)
            prefs[Keys.STEAM_ID] = settings.steamId.trim()
            prefs[Keys.DISCOGS_USERNAME] = settings.discogsUsername.trim()
            prefs[Keys.TRAKT_USERNAME] = settings.traktUsername.trim()
        }
        decryptCache = null
    }

    /** Begin a Steam sign-in: store a one-time nonce (10 min expiry). */
    suspend fun beginSteamAuth(): String {
        val bytes = ByteArray(32).also { java.security.SecureRandom().nextBytes(it) }
        val nonce = bytes.joinToString("") { "%02x".format(it.toInt() and 0xFF) }
        val expiry = System.currentTimeMillis() + 10 * 60 * 1000L
        context.dataStore.edit { it[Keys.STEAM_AUTH_NONCE] = "$nonce|$expiry" }
        return nonce
    }

    /** Consume the pending nonce; true only for the initiated attempt. */
    suspend fun consumeSteamAuthNonce(state: String?): Boolean {
        if (state.isNullOrBlank()) return false
        var ok = false
        context.dataStore.edit { prefs ->
            val raw = prefs[Keys.STEAM_AUTH_NONCE]
            prefs.remove(Keys.STEAM_AUTH_NONCE)
            val parts = raw?.split("|")
            ok = parts?.size == 2 && parts[0] == state &&
                (parts[1].toLongOrNull() ?: 0L) >= System.currentTimeMillis()
        }
        return ok
    }

    suspend fun saveSteamId(steamId: String) {
        context.dataStore.edit { it[Keys.STEAM_ID] = steamId.trim() }
    }

    /**
     * Locally chosen cover photo per item (itemId -> photoId). The server
     * has no cover/order concept (cover = first photo), so this preference
     * is device-local and labelled as such in the UI.
     */
    val coverPhotos: Flow<Map<Long, Long>> = context.dataStore.data.map { prefs ->
        // Scope-gated like the Room cache: cover choices are only
        // readable when the cache identity matches the configured
        // server, so a previous server's item/photo ids never apply
        // after a server change (even across process death).
        val owner = cacheOwnerFor(
            prefs[Keys.BASE_URL] ?: "",
            if (prefs[Keys.TOKEN_ENCRYPTED] != null) {
                decryptToken(prefs[Keys.TOKEN_ENCRYPTED])
            } else {
                prefs[Keys.TOKEN_PLAINTEXT] ?: ""
            },
        )
        if (owner == null || prefs[Keys.CACHE_OWNER] != owner) {
            emptyMap()
        } else {
            parseCoverPhotos(prefs[Keys.COVER_PHOTOS])
        }
    }.distinctUntilChanged()

    suspend fun setCoverPhoto(itemId: Long, photoId: Long) {
        context.dataStore.edit { prefs ->
            val map = parseCoverPhotos(prefs[Keys.COVER_PHOTOS]).toMutableMap()
            map[itemId] = photoId
            // Bound the stored string: choices for long-deleted
            // items otherwise accumulate forever.
            while (map.size > MAX_COVER_PHOTOS) {
                map.remove(map.keys.first())
            }
            prefs[Keys.COVER_PHOTOS] =
                map.entries.joinToString(",") { "${it.key}:${it.value}" }
        }
    }

    suspend fun saveDarkTheme(dark: Boolean?) {
        context.dataStore.edit { prefs ->
            if (dark == null) {
                // Explicit follow-system, distinct from never chosen
                // (which defaults to dark).
                prefs[Keys.HAS_DARK_THEME] = true
                prefs.remove(Keys.DARK_THEME)
            } else {
                prefs[Keys.HAS_DARK_THEME] = true
                prefs[Keys.DARK_THEME] = dark
            }
        }
    }
}

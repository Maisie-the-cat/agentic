package com.agentic.inventory.data.repository

import android.content.Context
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Base64
import androidx.datastore.core.handlers.ReplaceFileCorruptionHandler
import androidx.datastore.preferences.core.booleanPreferencesKey
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.emptyPreferences
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.datastore.preferences.preferencesDataStore
import com.agentic.inventory.data.api.ServerSettings
import java.security.KeyStore
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.map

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
        val HAS_DARK_THEME = booleanPreferencesKey("has_dark_theme")
    }

    private fun decryptToken(stored: String?): String {
        if (stored.isNullOrEmpty()) return ""
        // If the Keystore key is gone (e.g. restored backup on a new phone)
        // decryption fails: report "no token" so the user re-pairs, rather
        // than crashing or sending garbage to the server.
        return runCatching {
            TokenCrypto.decrypt(KeystoreKey.get(), Base64.decode(stored, Base64.NO_WRAP))
        }.getOrDefault("")
    }

    private fun encryptToken(token: String): String {
        // If the existing key was invalidated (lock-screen change etc.)
        // encryption throws: drop it and retry once with a fresh key so
        // re-pairing works instead of crashing. Any token encrypted
        // under the old key was already unreadable.
        val payload = runCatching {
            TokenCrypto.encrypt(KeystoreKey.get(), token)
        }.getOrElse {
            KeystoreKey.delete()
            TokenCrypto.encrypt(KeystoreKey.get(), token)
        }
        return Base64.encodeToString(payload, Base64.NO_WRAP)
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
            darkTheme = if (prefs[Keys.HAS_DARK_THEME] == true) {
                prefs[Keys.DARK_THEME]
            } else {
                null
            },
            isbnLookupEnabled = prefs[Keys.ISBN_LOOKUP] ?: false,
        )
    }

    suspend fun current(): ServerSettings {
        val current = settings.first()
        // One-time migration of a legacy plaintext token.
        val prefs = context.dataStore.data.first()
        if (prefs[Keys.TOKEN_PLAINTEXT] != null) {
            if (prefs[Keys.TOKEN_ENCRYPTED] == null) {
                // Migrate: encrypt the plaintext token, remove plaintext.
                saveServer(current.baseUrl, current.token)
            } else {
                // Encrypted token already exists; just scrub plaintext
                // without touching it (even if it no longer decrypts,
                // the user re-pairs rather than reviving an old token).
                context.dataStore.edit { it.remove(Keys.TOKEN_PLAINTEXT) }
            }
        }
        return current
    }

    companion object {
        /** "1:7,2:9" -> {1=7, 2=9}; malformed entries ignored. Pure. */
        fun parseCoverPhotos(raw: String?): Map<Long, Long> =
            raw?.split(",")?.mapNotNull { entry ->
                val parts = entry.split(":")
                val item = parts.getOrNull(0)?.toLongOrNull()
                val photo = parts.getOrNull(1)?.toLongOrNull()
                if (item != null && photo != null) item to photo else null
            }?.toMap() ?: emptyMap()
    }

    suspend fun saveServer(baseUrl: String, token: String) {
        val trimmedToken = token.trim()
        context.dataStore.edit { prefs ->
            prefs[Keys.BASE_URL] = baseUrl.trim()
            if (trimmedToken.isEmpty()) {
                prefs.remove(Keys.TOKEN_ENCRYPTED)
            } else {
                prefs[Keys.TOKEN_ENCRYPTED] = encryptToken(trimmedToken)
            }
            prefs.remove(Keys.TOKEN_PLAINTEXT)
        }
    }

    suspend fun saveIsbnLookupEnabled(enabled: Boolean) {
        context.dataStore.edit { prefs -> prefs[Keys.ISBN_LOOKUP] = enabled }
    }

    /**
     * Locally chosen cover photo per item (itemId -> photoId). The server
     * has no cover/order concept (cover = first photo), so this preference
     * is device-local and labelled as such in the UI.
     */
    val coverPhotos: Flow<Map<Long, Long>> = context.dataStore.data.map { prefs ->
        parseCoverPhotos(prefs[Keys.COVER_PHOTOS])
    }

    suspend fun setCoverPhoto(itemId: Long, photoId: Long) {
        context.dataStore.edit { prefs ->
            val map = parseCoverPhotos(prefs[Keys.COVER_PHOTOS]).toMutableMap()
            map[itemId] = photoId
            prefs[Keys.COVER_PHOTOS] =
                map.entries.joinToString(",") { "${it.key}:${it.value}" }
        }
    }

    suspend fun saveDarkTheme(dark: Boolean?) {
        context.dataStore.edit { prefs ->
            if (dark == null) {
                prefs[Keys.HAS_DARK_THEME] = false
                prefs.remove(Keys.DARK_THEME)
            } else {
                prefs[Keys.HAS_DARK_THEME] = true
                prefs[Keys.DARK_THEME] = dark
            }
        }
    }
}

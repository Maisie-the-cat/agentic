package com.agentic.inventory.wear.data

import android.content.Context
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyPermanentlyInvalidatedException
import android.security.keystore.KeyProperties
import android.util.Base64
import androidx.datastore.core.handlers.ReplaceFileCorruptionHandler
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.emptyPreferences
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.datastore.preferences.preferencesDataStore
import com.agentic.inventory.wear.GlanceSnapshot
import com.agentic.inventory.wear.canSaveSnapshot
import com.agentic.inventory.wear.snapshotIdentityMatches
import java.security.KeyStore
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock

private val Context.wearDataStore by preferencesDataStore(
    name = "wear_settings",
    // A corrupted settings file must not crash-loop the app: start
    // clean (the user re-pairs) instead of throwing on every read.
    corruptionHandler = ReplaceFileCorruptionHandler { emptyPreferences() },
)

data class WearSettings(
    val baseUrl: String = "",
    val token: String = "",
) {
    // Never let the token reach a log/crash report via toString().
    override fun toString(): String =
        "WearSettings(baseUrl=$baseUrl, token=<redacted>)"

    val isConfigured: Boolean
        get() = normaliseWearBaseUrl(baseUrl) != null && token.isNotBlank()

    /**
     * Identity of this server+token pair (a hash, never the token
     * itself): glance data, reminder signatures and fetch results
     * are pinned to it so a previous server's numbers are never
     * shown under a new one. Null when unconfigured.
     */
    fun identityHash(): String? {
        val base = normaliseWearBaseUrl(baseUrl) ?: return null
        if (token.isBlank()) return null
        val digest = java.security.MessageDigest.getInstance("SHA-256")
            .digest("$base\u0000${token.trim()}".toByteArray(Charsets.UTF_8))
        return digest.joinToString("") { "%02x".format(it.toInt() and 0xFF) }
    }
}

/**
 * AES-256-GCM token encryption with a Keystore key, mirroring the
 * phone app (SettingsRepository.TokenCrypto): DataStore holds only
 * Base64(iv || ciphertext). Pure cipher helpers are split out so
 * the round-trip is unit-testable on the JVM.
 */
object WearTokenCrypto {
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

private object WearKeystoreKey {
    private const val ALIAS = "agentic_wear_token_key"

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

    @Synchronized
    fun delete() {
        runCatching {
            KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
                .deleteEntry(ALIAS)
        }
    }
}

/**
 * Server address + token on the watch. Written either by manual
 * entry in the watch UI or by the Data Layer listener when the
 * phone sends its saved settings (explicit button there). If the
 * Keystore key is lost the token decrypts to empty and the app
 * returns to setup instead of failing every request with 401.
 */
class WearSettingsStore(private val context: Context) {

    companion object {
        // Serialises save/clear across every store instance (UI,
        // Data Layer listener, worker): two interleaved saves must
        // not pair one save's DataStore edit with the other's
        // snapshot-identity pin.
        private val writeMutex = Mutex()
    }

    private object Keys {
        val BASE_URL = stringPreferencesKey("server_base_url")
        val TOKEN_ENCRYPTED = stringPreferencesKey("server_token_encrypted")
    }

    private fun decryptToken(stored: String?): String {
        if (stored.isNullOrEmpty()) return ""
        return runCatching {
            WearTokenCrypto.decrypt(
                WearKeystoreKey.get(), Base64.decode(stored, Base64.NO_WRAP),
            )
        }.getOrDefault("")
    }

    private fun encryptToken(token: String): String {
        // Only a permanently invalidated key is dropped and
        // replaced (its token was already unreadable); a transient
        // Keystore failure propagates so the old credential survives.
        val payload = try {
            WearTokenCrypto.encrypt(WearKeystoreKey.get(), token)
        } catch (e: Exception) {
            if (!isPermanentlyInvalidated(e)) throw e
            WearKeystoreKey.delete()
            WearTokenCrypto.encrypt(WearKeystoreKey.get(), token)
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

    val settings: Flow<WearSettings> = context.wearDataStore.data.map { prefs ->
        WearSettings(
            baseUrl = prefs[Keys.BASE_URL] ?: "",
            token = decryptToken(prefs[Keys.TOKEN_ENCRYPTED]),
        )
    }.distinctUntilChanged()

    suspend fun current(): WearSettings = settings.first()

    suspend fun save(baseUrl: String, token: String) =
        writeMutex.withLock { saveLocked(baseUrl, token) }

    private suspend fun saveLocked(baseUrl: String, token: String) {
        val trimmedToken = token.trim()
        val newIdentity = WearSettings(baseUrl, trimmedToken).identityHash()
        // Pin/clear glance data BEFORE the settings edit: a process
        // death between the two then leaves cleared glance data
        // under old settings (safe, refetched) instead of the old
        // server's numbers under the new settings.
        SnapshotStore.setIdentity(context, newIdentity)
        context.wearDataStore.edit { prefs ->
            prefs[Keys.BASE_URL] = baseUrl.trim()
            if (trimmedToken.isEmpty()) {
                prefs.remove(Keys.TOKEN_ENCRYPTED)
            } else {
                prefs[Keys.TOKEN_ENCRYPTED] = encryptToken(trimmedToken)
            }
        }
    }

    suspend fun clear() = writeMutex.withLock {
        SnapshotStore.clear(context)
        context.wearDataStore.edit { it.clear() }
    }
}

/**
 * Last-known glance numbers in SharedPreferences: the tile and
 * complication services read synchronously (no network, no
 * DataStore suspension) and show how stale the data is via
 * [GlanceSnapshot.updatedAtMillis]. Written after every successful
 * fetch in the app and by the reminder worker. Contains counts and
 * the next-due title/borrower only — never the token.
 */
object SnapshotStore {
    private const val PREFS = "glance_snapshot"

    // Check-then-write sequences (identity pin vs in-flight fetch
    // save, reminder signature) must be atomic across the UI,
    // worker and glance-service threads; SharedPreferences alone
    // only makes single calls atomic, and apply() is async.
    private val lock = Any()

    /**
     * Save a fetched snapshot, pinned to [identityHash]: a fetch
     * that started under a previous server and finishes after the
     * settings changed is discarded instead of resurrecting that
     * server's numbers. Returns whether it was saved.
     */
    fun save(
        context: Context,
        snapshot: GlanceSnapshot,
        identityHash: String? = null,
    ): Boolean = synchronized(lock) { saveLocked(context, snapshot, identityHash) }

    private fun saveLocked(
        context: Context,
        snapshot: GlanceSnapshot,
        identityHash: String?,
    ): Boolean {
        val prefs = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
        val storedIdentity = prefs.getString("identity", null)
        if (!canSaveSnapshot(storedIdentity, identityHash)) {
            // Unconfigured fetch, any fetch against the explicit
            // unconfigured pin "", or a fetch from a previous
            // server finishing after the settings changed.
            return false
        }
        // storedIdentity == null: pre-identity install; adopt this
        // fetch's identity (settings saves pin it from then on).
        prefs.edit()
            .putString("identity", identityHash)
            .putBoolean("configured", snapshot.configured)
            .putLong("total_items", snapshot.totalItems)
            .putLong("active_loans", snapshot.activeLoans)
            .putLong("total_value_cents", snapshot.totalValueCents)
            .putInt("overdue_count", snapshot.overdueCount)
            .putString("next_due_title", snapshot.nextDueTitle)
            .putString("next_due_date", snapshot.nextDueDate)
            .putString("next_due_borrower", snapshot.nextDueBorrower)
            .putLong("updated_at", snapshot.updatedAtMillis)
            .commit()
        return true
    }

    /**
     * Pin glance data to a (possibly new) server identity. On a
     * change, the previous server's snapshot and reminder
     * signature are cleared immediately.
     */
    fun setIdentity(context: Context, identityHash: String?) =
        synchronized(lock) { setIdentityLocked(context, identityHash) }

    private fun setIdentityLocked(context: Context, identityHash: String?) {
        val prefs = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
        // "" is the explicit unconfigured identity, distinct from
        // a pre-identity install with no key at all.
        val stored = identityHash ?: ""
        if (prefs.getString("identity", null) == stored) return
        // commit(), not apply(): the pin must survive process
        // death immediately after a settings change.
        prefs.edit().clear()
            .putString("identity", stored)
            .commit()
    }

    // Private on purpose: every reader must go through loadFor
    // with the current settings identity, so no surface can show
    // a snapshot without proving it belongs to that identity.
    private fun load(context: Context): GlanceSnapshot = synchronized(lock) {
        val prefs = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
        return GlanceSnapshot(
            configured = prefs.getBoolean("configured", false),
            totalItems = prefs.getLong("total_items", 0),
            activeLoans = prefs.getLong("active_loans", 0),
            totalValueCents = prefs.getLong("total_value_cents", 0),
            overdueCount = prefs.getInt("overdue_count", 0),
            nextDueTitle = prefs.getString("next_due_title", "") ?: "",
            nextDueDate = prefs.getString("next_due_date", "") ?: "",
            nextDueBorrower = prefs.getString("next_due_borrower", "") ?: "",
            updatedAtMillis = prefs.getLong("updated_at", 0),
        )
    }

    /**
     * Snapshot only if it belongs to [identityHash]; a mismatch
     * (settings changed, pin not yet applied after process death,
     * settings emptied by corruption/Keystore key loss, or a
     * pre-identity snapshot whose owner is unknown) reads as
     * unconfigured rather than showing the previous server's
     * numbers. Display-only: a mismatch never rewrites the pin,
     * because a settings save pins the new identity before its
     * DataStore edit lands and a reader racing that save must not
     * undo the pin.
     */
    fun loadFor(context: Context, identityHash: String?): GlanceSnapshot =
        synchronized(lock) {
            val stored = context
                .getSharedPreferences(PREFS, Context.MODE_PRIVATE)
                .getString("identity", null)
            if (!snapshotIdentityMatches(stored, identityHash)) {
                GlanceSnapshot()
            } else {
                load(context)
            }
        }

    fun clear(context: Context) {
        synchronized(lock) {
            context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
                .edit().clear().putString("identity", "").commit()
        }
    }

    /**
     * Atomically claim [signature] for [identityHash]: true only
     * for the first caller, so two worker runs cannot both notify
     * for the same set, and a signature is never recorded under a
     * different server's identity.
     */
    fun claimReminderSignature(
        context: Context,
        signature: String,
        identityHash: String?,
    ): Boolean = synchronized(lock) {
        val prefs = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
        val stored = prefs.getString("identity", null)
        // Strict, like loadFor: the worker saves (and so pins) its
        // snapshot before claiming, so a missing/mismatched pin
        // here means the identity moved under this run.
        if (identityHash == null ||
            !snapshotIdentityMatches(stored, identityHash)
        ) {
            return@synchronized false
        }
        if (prefs.getString("last_reminder", "") == signature) {
            return@synchronized false
        }
        prefs.edit().putString("last_reminder", signature).commit()
        true
    }

    /** Release a claim whose notification could not be posted. */
    fun releaseReminderSignature(context: Context, signature: String) {
        synchronized(lock) {
            val prefs = context
                .getSharedPreferences(PREFS, Context.MODE_PRIVATE)
            if (prefs.getString("last_reminder", "") == signature) {
                prefs.edit().remove("last_reminder").commit()
            }
        }
    }
}

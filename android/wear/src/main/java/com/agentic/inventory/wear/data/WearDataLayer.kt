package com.agentic.inventory.wear.data

import android.content.Context
import android.net.Uri
import com.agentic.inventory.wear.glance.requestGlanceUpdate
import com.agentic.inventory.wear.isFreshPhoneSettings
import com.agentic.inventory.wear.work.LoanReminderWorker
import com.google.android.gms.tasks.Tasks
import com.google.android.gms.wearable.DataEvent
import com.google.android.gms.wearable.DataEventBuffer
import com.google.android.gms.wearable.DataMapItem
import com.google.android.gms.wearable.MessageEvent
import com.google.android.gms.wearable.Wearable
import com.google.android.gms.wearable.WearableListenerService
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

/**
 * Wearable contract with the phone app. The phone sends its saved
 * server address + token only when the user taps "Send to watch"
 * in phone Settings (never automatically), as an ephemeral
 * MessageClient message at [PATH] — not a DataItem, which would
 * persist the token in the Data Layer store on both devices
 * indefinitely. Manual entry on the watch always works without
 * the phone.
 *
 * Received settings are accepted only when fresh (sent within
 * 15 minutes) and not a replay of an earlier send
 * ([isFreshPhoneSettings]): a leftover from an old send, possibly
 * with a since-rotated token or for a server the user has since
 * changed on the watch by hand, must not silently overwrite
 * current settings.
 *
 * Legacy DataItems from older versions are still read once (so an
 * in-flight send during upgrade is not lost), subject to the same
 * freshness/replay checks, and deleted immediately afterwards so
 * the token does not stay in the Data Layer store.
 *
 * Delivery requires the same applicationId and signing key on
 * phone and watch, which is why :wear shares both with :app. The
 * token travels over the paired Bluetooth/Wi-Fi link and is then
 * stored Keystore-encrypted on the watch, like manual entry.
 * Path/keys must match WearSettingsSender on the phone.
 */
object WearDataLayer {
    const val PATH = "/agentic/settings"
    const val KEY_SERVER = "server"
    const val KEY_TOKEN = "token"
    const val KEY_SENT_AT = "sent_at"

    private const val PREFS = "wear_settings_sync"
    private const val KEY_LAST_APPLIED = "last_applied_sent_at"

    // Freshness/replay check + save + record must be one atomic
    // sequence: two messages (or a message racing a manual pull)
    // could otherwise both pass the replay check and apply twice,
    // the older overwriting the newer.
    private val applyMutex = Mutex()

    @Serializable
    data class SettingsPayload(
        val server: String = "",
        val token: String = "",
        @SerialName("sent_at") val sentAt: Long = 0,
    )

    private fun lastAppliedSentAt(context: Context): Long =
        context.applicationContext
            .getSharedPreferences(PREFS, Context.MODE_PRIVATE)
            .getLong(KEY_LAST_APPLIED, 0L)

    private fun recordApplied(context: Context, sentAt: Long) {
        context.applicationContext
            .getSharedPreferences(PREFS, Context.MODE_PRIVATE)
            .edit().putLong(KEY_LAST_APPLIED, sentAt).commit()
    }

    /** Fresh + not a replay + actually configured. */
    private fun acceptable(context: Context, payload: SettingsPayload): Boolean =
        WearSettings(payload.server, payload.token).isConfigured &&
            isFreshPhoneSettings(
                payload.sentAt,
                System.currentTimeMillis(),
                lastAppliedSentAt(context),
            )

    /**
     * Pull a legacy DataItem the phone sent with an older version,
     * if any and if it is still fresh. The item is deleted either
     * way: the token must not persist in the Data Layer store.
     * New sends arrive as messages and need no pull.
     */
    suspend fun fetchFromPhone(context: Context): WearSettings? =
        fetchPayloadFromPhone(context)
            ?.let { WearSettings(it.server, it.token) }

    private suspend fun fetchPayloadFromPhone(
        context: Context,
    ): SettingsPayload? =
        withContext(Dispatchers.IO) {
            runCatching {
                val uri = Uri.parse("wear://*$PATH")
                val buffer = Tasks.await(
                    Wearable.getDataClient(context).getDataItems(uri)
                )
                val payload = try {
                    buffer.firstOrNull()?.let { item ->
                        val map = DataMapItem.fromDataItem(item).dataMap
                        SettingsPayload(
                            server = map.getString(KEY_SERVER) ?: "",
                            token = map.getString(KEY_TOKEN) ?: "",
                            sentAt = map.getLong(KEY_SENT_AT, 0L),
                        )
                    }
                } finally {
                    buffer.release()
                }
                deleteLegacyDataItems(context)
                payload?.takeIf { acceptable(context, it) }
            }.getOrNull()
        }

    /** Delete any legacy settings DataItem (token persistence). */
    suspend fun deleteLegacyDataItems(context: Context) {
        withContext(Dispatchers.IO) {
            runCatching {
                Tasks.await(
                    Wearable.getDataClient(context)
                        .deleteDataItems(Uri.parse("wear://*$PATH"))
                )
            }
        }
    }

    /**
     * Persist received settings and refresh glance surfaces, if
     * [payload] is fresh, not a replay, and configured. Returns
     * whether it was applied. Saving under a new identity clears
     * the previous server's glance data (see WearSettingsStore).
     */
    suspend fun applyReceived(
        context: Context,
        payload: SettingsPayload,
    ): Boolean = applyMutex.withLock {
        if (!acceptable(context, payload)) return@withLock false
        WearSettingsStore(context.applicationContext).save(
            payload.server, payload.token,
        )
        // Record with commit() inside the lock (see recordApplied):
        // apply()'s async write could be lost to process death and
        // the same send replayed after restart.
        recordApplied(context, payload.sentAt)
        LoanReminderWorker.schedule(context.applicationContext)
        requestGlanceUpdate(context.applicationContext)
        true
    }

    /**
     * Pull any legacy DataItem and apply it under the same lock,
     * recording its sent-at so it cannot be replayed. Prefer this
     * over fetch+apply, which loses the sent-at between the two
     * steps. Returns whether settings were applied.
     */
    suspend fun fetchAndApplyFromPhone(context: Context): Boolean {
        val payload = fetchPayloadFromPhone(context) ?: return false
        return applyReceived(context, payload)
    }
}

/**
 * Live receiver: when the phone sends settings while this app is
 * installed, save them immediately so the tile/complication and
 * next app open are already configured.
 */
class WearSettingsListenerService : WearableListenerService() {

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)

    override fun onMessageReceived(event: MessageEvent) {
        if (event.path != WearDataLayer.PATH) return
        val payload = runCatching {
            WearJson.decodeFromString<WearDataLayer.SettingsPayload>(
                String(event.data, Charsets.UTF_8)
            )
        }.getOrNull() ?: return
        scope.launch {
            WearDataLayer.applyReceived(applicationContext, payload)
            // Clean up any legacy DataItem an older phone version
            // may have left holding the token.
            WearDataLayer.deleteLegacyDataItems(applicationContext)
        }
    }

    override fun onDataChanged(events: DataEventBuffer) {
        // Legacy DataItem path (older phone versions). Copy out of
        // the buffer before it is released; freshness/replay checks
        // and deletion happen in applyReceived/deleteLegacyDataItems.
        val received = events
            .filter {
                it.type == DataEvent.TYPE_CHANGED &&
                    it.dataItem.uri.path == WearDataLayer.PATH
            }
            .map { event ->
                val map = DataMapItem.fromDataItem(event.dataItem).dataMap
                WearDataLayer.SettingsPayload(
                    server = map.getString(WearDataLayer.KEY_SERVER) ?: "",
                    token = map.getString(WearDataLayer.KEY_TOKEN) ?: "",
                    sentAt = map.getLong(WearDataLayer.KEY_SENT_AT, 0L),
                )
            }
        if (received.isEmpty()) return
        scope.launch {
            received.forEach {
                WearDataLayer.applyReceived(applicationContext, it)
            }
            WearDataLayer.deleteLegacyDataItems(applicationContext)
        }
    }
}

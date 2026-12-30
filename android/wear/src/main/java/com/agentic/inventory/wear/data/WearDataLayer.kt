package com.agentic.inventory.wear.data

import android.content.Context
import android.net.Uri
import com.agentic.inventory.wear.glance.requestGlanceUpdate
import com.agentic.inventory.wear.work.LoanReminderWorker
import com.google.android.gms.tasks.Tasks
import com.google.android.gms.wearable.DataEvent
import com.google.android.gms.wearable.DataEventBuffer
import com.google.android.gms.wearable.DataMapItem
import com.google.android.gms.wearable.Wearable
import com.google.android.gms.wearable.WearableListenerService
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/**
 * Wearable Data Layer contract with the phone app. The phone sends
 * its saved server address + token as a DataItem at [PATH] only
 * when the user taps "Send to watch" in phone Settings (never
 * automatically); this app receives it here, or pulls the last
 * sent item on demand from Settings ("Get from phone"). Manual
 * entry on the watch always works without the phone.
 *
 * Data Layer delivery requires the same applicationId and signing
 * key on phone and watch, which is why :wear shares both with :app.
 * The token travels over the paired Bluetooth/Wi-Fi Data Layer and
 * is then stored Keystore-encrypted on the watch, like manual entry.
 * Keys must match WearSettingsSender on the phone.
 */
object WearDataLayer {
    const val PATH = "/agentic/settings"
    const val KEY_SERVER = "server"
    const val KEY_TOKEN = "token"
    const val KEY_SENT_AT = "sent_at"

    /** Pull the last settings item the phone sent, if any. */
    suspend fun fetchFromPhone(context: Context): WearSettings? =
        withContext(Dispatchers.IO) {
            runCatching {
                val uri = Uri.parse("wear://*$PATH")
                val buffer = Tasks.await(
                    Wearable.getDataClient(context).getDataItems(uri)
                )
                try {
                    buffer.firstOrNull()?.let { item ->
                        val map = DataMapItem.fromDataItem(item).dataMap
                        val server = map.getString(KEY_SERVER) ?: ""
                        val token = map.getString(KEY_TOKEN) ?: ""
                        WearSettings(server, token).takeIf { it.isConfigured }
                    }
                } finally {
                    buffer.release()
                }
            }.getOrNull()
        }

    /** Persist received settings and refresh glance surfaces. */
    suspend fun applyReceived(context: Context, settings: WearSettings) {
        if (!settings.isConfigured) return
        WearSettingsStore(context.applicationContext).save(
            settings.baseUrl, settings.token,
        )
        LoanReminderWorker.schedule(context.applicationContext)
        requestGlanceUpdate(context.applicationContext)
    }
}

/**
 * Live receiver: when the phone sends settings while this app is
 * installed, save them immediately so the tile/complication and
 * next app open are already configured.
 */
class WearSettingsListenerService : WearableListenerService() {

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)

    override fun onDataChanged(events: DataEventBuffer) {
        // Copy out of the buffer before it is released.
        val received = events
            .filter {
                it.type == DataEvent.TYPE_CHANGED &&
                    it.dataItem.uri.path == WearDataLayer.PATH
            }
            .map { event ->
                val map = DataMapItem.fromDataItem(event.dataItem).dataMap
                WearSettings(
                    baseUrl = map.getString(WearDataLayer.KEY_SERVER) ?: "",
                    token = map.getString(WearDataLayer.KEY_TOKEN) ?: "",
                )
            }
        if (received.isEmpty()) return
        scope.launch {
            received.forEach { WearDataLayer.applyReceived(applicationContext, it) }
        }
    }
}

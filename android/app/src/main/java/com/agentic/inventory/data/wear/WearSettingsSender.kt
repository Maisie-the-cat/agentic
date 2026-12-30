package com.agentic.inventory.data.wear

import android.content.Context
import com.agentic.inventory.data.api.ServerSettings
import com.google.android.gms.tasks.Tasks
import com.google.android.gms.wearable.PutDataMapRequest
import com.google.android.gms.wearable.Wearable
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext

/**
 * Sends the phone's saved server address + token to the Wear OS
 * companion over the Wearable Data Layer.
 *
 * This only ever runs from the explicit "Send to watch" button in
 * Settings — settings are never synced automatically, because the
 * payload contains the Bearer token. Delivery requires the watch
 * app to share this app's applicationId and signing key (it does:
 * android/wear), and a paired watch with Play services. The watch
 * stores the token Keystore-encrypted, exactly like manual entry
 * on the watch, which remains available as a fallback.
 *
 * Path/keys must match WearDataLayer in android/wear.
 */
object WearSettingsSender {
    const val PATH = "/agentic/settings"
    const val KEY_SERVER = "server"
    const val KEY_TOKEN = "token"
    const val KEY_SENT_AT = "sent_at"

    sealed interface Result {
        data class Sent(val watchCount: Int) : Result
        data class Failed(val message: String) : Result
    }

    suspend fun send(context: Context, settings: ServerSettings): Result {
        if (!settings.isConfigured) {
            return Result.Failed(
                "Save a server and token first, then send them to the watch."
            )
        }
        return withContext(Dispatchers.IO) {
            try {
                val nodes = Tasks.await(
                    Wearable.getNodeClient(context).connectedNodes
                )
                if (nodes.isEmpty()) {
                    return@withContext Result.Failed(
                        "No paired watch found. Pair the watch, install " +
                            "the Agentic watch app, then try again — or " +
                            "enter the server and token on the watch itself."
                    )
                }
                val request = PutDataMapRequest.create(PATH).apply {
                    dataMap.putString(KEY_SERVER, settings.baseUrl.trim())
                    dataMap.putString(KEY_TOKEN, settings.token.trim())
                    // A fresh timestamp makes every send a changed
                    // DataItem, so re-sending after rotating the
                    // token actually delivers.
                    dataMap.putLong(KEY_SENT_AT, System.currentTimeMillis())
                }.asPutDataRequest().setUrgent()
                Tasks.await(Wearable.getDataClient(context).putDataItem(request))
                Result.Sent(nodes.size)
            } catch (e: Exception) {
                if (e is kotlinx.coroutines.CancellationException) throw e
                Result.Failed(
                    "Couldn't send to the watch (${e.message ?: "Play services unavailable"}). " +
                        "You can enter the server and token on the watch itself instead."
                )
            }
        }
    }
}

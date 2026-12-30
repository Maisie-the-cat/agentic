package com.agentic.inventory.data.wear

import android.content.Context
import android.net.Uri
import com.agentic.inventory.data.api.ServerSettings
import com.agentic.inventory.data.dto.ApiJson
import com.google.android.gms.tasks.Tasks
import com.google.android.gms.wearable.Wearable
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.encodeToString

/**
 * Sends the phone's saved server address + token to the Wear OS
 * companion over the Wearable Data Layer.
 *
 * This only ever runs from the explicit "Send to watch" button in
 * Settings — settings are never synced automatically, because the
 * payload contains the Bearer token. It is sent as an ephemeral
 * MessageClient message, not a DataItem: a DataItem would persist
 * the token in the Data Layer store on both devices indefinitely,
 * readable by any later pull. A message exists only in flight;
 * the watch accepts it only when fresh (sent within 15 minutes)
 * and not a replay, and stores the token Keystore-encrypted,
 * exactly like manual entry on the watch, which remains available
 * as a fallback. Any legacy DataItem left by an older version is
 * deleted on send.
 *
 * Delivery requires the watch app to share this app's
 * applicationId and signing key (it does: android/wear), and a
 * paired, connected watch with Play services; if the watch is not
 * connected the send fails plainly instead of queueing a token
 * for later delivery.
 *
 * Path/keys must match WearDataLayer in android/wear.
 */
object WearSettingsSender {
    const val PATH = "/agentic/settings"
    const val KEY_SERVER = "server"
    const val KEY_TOKEN = "token"
    const val KEY_SENT_AT = "sent_at"

    @Serializable
    private data class SettingsPayload(
        val server: String,
        val token: String,
        @SerialName("sent_at") val sentAt: Long,
    )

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
                val payload = ApiJson.encodeToString(
                    SettingsPayload(
                        server = settings.baseUrl.trim(),
                        token = settings.token.trim(),
                        sentAt = System.currentTimeMillis(),
                    )
                ).toByteArray(Charsets.UTF_8)
                val messageClient = Wearable.getMessageClient(context)
                var delivered = 0
                var lastError: Exception? = null
                for (node in nodes) {
                    try {
                        Tasks.await(
                            messageClient.sendMessage(node.id, PATH, payload)
                        )
                        delivered++
                    } catch (e: Exception) {
                        if (e is kotlinx.coroutines.CancellationException) throw e
                        lastError = e
                    }
                }
                // Remove any token an older version persisted as a
                // DataItem, on this device and (by sync) the watch.
                runCatching {
                    Tasks.await(
                        Wearable.getDataClient(context)
                            .deleteDataItems(Uri.parse("wear://*$PATH"))
                    )
                }
                if (delivered == 0) {
                    Result.Failed(
                        "Couldn't send to the watch " +
                            "(${lastError?.message ?: "Play services unavailable"}). " +
                            "You can enter the server and token on the " +
                            "watch itself instead."
                    )
                } else {
                    Result.Sent(delivered)
                }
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

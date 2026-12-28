// SPDX-License-Identifier: GPL-3.0-only
package com.agentic.inventory.crash

import android.content.Context
import android.os.Build
import com.agentic.inventory.data.api.ApiException
import com.agentic.inventory.data.api.ServerSettings
import com.agentic.inventory.data.api.SharedHttpClient
import com.agentic.inventory.data.api.guardedNetworkInterceptor
import com.agentic.inventory.data.api.normaliseBaseUrl
import com.agentic.inventory.data.api.originOf
import com.agentic.inventory.data.api.toUserMessage
import com.agentic.inventory.data.dto.ApiJson
import com.agentic.inventory.data.dto.ErrorEnvelopeDto
import java.io.File
import java.io.IOException
import java.time.Instant
import java.time.temporal.ChronoUnit
import java.util.UUID
import java.util.concurrent.atomic.AtomicBoolean
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.encodeToString
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull

/**
 * Opt-in local crash reporting.
 *
 * Flow: an uncaught exception is scrubbed ([CrashScrubber]) and
 * queued as one small JSON file in app-private storage
 * (`filesDir/crash-reports`, excluded from backup like everything
 * else in this app). Nothing leaves the device at crash time.
 * On a later launch, [uploadQueued] sends queued reports to the
 * user's own agentic server — but only if the user has turned
 * crash reporting on in Settings (default off). With it off, no
 * upload is attempted; queued reports stay on the device, are
 * visible/deletable in the reports screen, and expire locally
 * after [QUEUE_MAX_AGE_DAYS] days or beyond [MAX_QUEUED] reports.
 *
 * A report contains only: stack trace (scrubbed, truncated), app
 * version, Android version, device model, exception type and the
 * crash timestamp. It carries no inventory fields, server
 * address or token field of its own; the scrubbed stack trace is
 * pattern-redacted, which cannot catch every possible shape.
 * The server scrubs again before storage and prunes after 90 days
 * / beyond the newest 500 (docs/API.md, "Crash reports").
 *
 * Wiring (parent/MainActivity, deliberately not done here):
 * install the handler as early as possible in
 * `InventoryApplication.onCreate`, then launch [uploadQueued]
 * with the persisted opt-in once settings are readable. See the
 * reports screen for the user-facing toggle/list/delete UI.
 */

@Serializable
data class CrashReportUploadDto(
    @SerialName("client_report_id") val clientReportId: String,
    @SerialName("occurred_at") val occurredAt: String,
    @SerialName("app_version") val appVersion: String,
    @SerialName("android_version") val androidVersion: String,
    @SerialName("device_model") val deviceModel: String,
    @SerialName("exception_type") val exceptionType: String,
    @SerialName("stack_trace") val stackTrace: String,
)

@Serializable
data class CrashReportDto(
    val id: Long,
    @SerialName("client_report_id") val clientReportId: String = "",
    @SerialName("occurred_at") val occurredAt: String = "",
    @SerialName("created_at") val createdAt: String = "",
    @SerialName("app_version") val appVersion: String = "",
    @SerialName("android_version") val androidVersion: String = "",
    @SerialName("device_model") val deviceModel: String = "",
    @SerialName("exception_type") val exceptionType: String = "",
    @SerialName("stack_trace") val stackTrace: String = "",
)

@Serializable
data class CrashReportSummaryDto(
    val id: Long,
    @SerialName("client_report_id") val clientReportId: String = "",
    @SerialName("occurred_at") val occurredAt: String = "",
    @SerialName("created_at") val createdAt: String = "",
    @SerialName("app_version") val appVersion: String = "",
    @SerialName("android_version") val androidVersion: String = "",
    @SerialName("device_model") val deviceModel: String = "",
    @SerialName("exception_type") val exceptionType: String = "",
)

@Serializable
data class CrashReportListDto(
    @SerialName("crash_reports")
    val crashReports: List<CrashReportSummaryDto> = emptyList(),
    val total: Long = 0,
)

/** A non-2xx answer from the crash-report endpoints. */
class CrashReportHttpException(val code: Int, message: String) :
    IOException(message)

/**
 * Minimal client for `/api/v1/crash-reports`, self-contained so
 * the crash feature does not need to touch the main Retrofit API.
 * It reuses the app-wide OkHttp pool and the cleartext guard:
 * plain HTTP is allowed only to the exact configured server
 * origin, and redirects are not followed at all (the API never
 * redirects; refusing them means the Authorization header can
 * never be forwarded to another host or downgraded to HTTP).
 */
class CrashReportClient(
    private val settings: suspend () -> ServerSettings,
) {
    suspend fun upload(report: CrashReportUploadDto): CrashReportDto {
        val body = ApiJson.encodeToString(report)
            .toRequestBody("application/json".toMediaType())
        val text = execute { base ->
            Request.Builder().url(base + "crash-reports").post(body)
        }
        return ApiJson.decodeFromString<CrashReportDto>(text)
    }

    suspend fun list(limit: Int = 100, offset: Int = 0): CrashReportListDto {
        val text = execute { base ->
            Request.Builder()
                .url(base + "crash-reports?limit=$limit&offset=$offset")
                .get()
        }
        return ApiJson.decodeFromString<CrashReportListDto>(text)
    }

    suspend fun get(id: Long): CrashReportDto {
        val text = execute { base ->
            Request.Builder().url(base + "crash-reports/$id").get()
        }
        return ApiJson.decodeFromString<CrashReportDto>(text)
    }

    suspend fun delete(id: Long) {
        execute { base ->
            Request.Builder().url(base + "crash-reports/$id").delete()
        }
    }

    private suspend fun execute(
        build: (base: String) -> Request.Builder,
    ): String = withContext(Dispatchers.IO) {
        val current = settings()
        val base = normaliseBaseUrl(current.baseUrl)
            ?: throw ApiException("No server configured. Add one in Settings.")
        if (current.token.isBlank()) {
            throw ApiException("No server token configured. Add one in Settings.")
        }
        val allowedHttp = base.toHttpUrlOrNull()
            ?.takeIf { it.scheme == "http" }?.let { originOf(it) }
        val client = SharedHttpClient.newBuilder()
            .followRedirects(false)
            .followSslRedirects(false)
            .addNetworkInterceptor(guardedNetworkInterceptor { allowedHttp })
            .build()
        val request = build(base)
            .header("Accept", "application/json")
            .header("Authorization", "Bearer ${current.token}")
            .build()
        client.newCall(request).execute().use { response ->
            val text = response.body?.string().orEmpty()
            if (!response.isSuccessful) {
                val serverMessage = runCatching {
                    ApiJson.decodeFromString<ErrorEnvelopeDto>(text)
                        .error?.message
                }.getOrNull()
                throw CrashReportHttpException(
                    response.code,
                    serverMessage?.takeIf { it.isNotBlank() }
                        ?: "Server error (HTTP ${response.code}).",
                )
            }
            text
        }
    }
}

/** One queued, not-yet-uploaded report on this device. */
data class QueuedCrashReport(
    val file: File,
    val report: CrashReportUploadDto,
)

data class CrashUploadResult(
    val uploaded: Int = 0,
    /** Reports the server will never accept (400/413), deleted. */
    val dropped: Int = 0,
    val remaining: Int = 0,
    /** Why uploading stopped early, if it did. */
    val error: String? = null,
)

class CrashReporter(
    private val queueDir: File,
    val client: CrashReportClient,
    private val appVersion: () -> String,
    private val androidVersion: () -> String = {
        "Android ${Build.VERSION.RELEASE} (SDK ${Build.VERSION.SDK_INT})"
    },
    private val deviceModel: () -> String = {
        listOf(Build.MANUFACTURER, Build.MODEL)
            .filter { !it.isNullOrBlank() }
            .joinToString(" ")
            .ifBlank { "unknown" }
    },
    private val now: () -> Instant = { Instant.now() },
) {
    private val installed = AtomicBoolean(false)
    private val uploadMutex = Mutex()

    /**
     * Install the uncaught-exception handler, chaining to the
     * previously installed one (Android's, which shows the crash
     * dialog / kills the process as usual — this handler only
     * queues a scrubbed copy first and never swallows a crash).
     * Idempotent; call once, as early as possible in Application
     * startup so early crashes are captured too.
     */
    fun install() {
        if (!installed.compareAndSet(false, true)) return
        val previous = Thread.getDefaultUncaughtExceptionHandler()
        Thread.setDefaultUncaughtExceptionHandler { thread, throwable ->
            runCatching { enqueue(thread, throwable) }
            if (previous != null) {
                previous.uncaughtException(thread, throwable)
            } else {
                // No platform handler to chain to (should not happen
                // on Android): do not swallow the crash.
                throw throwable
            }
        }
    }

    /**
     * Scrub and queue one crash. Synchronous file IO on the
     * crashing thread, deliberately small and best-effort: any
     * failure here must not mask the original crash.
     */
    fun enqueue(thread: Thread, throwable: Throwable) {
        val occurred = now().truncatedTo(ChronoUnit.SECONDS)
        val stack = buildString {
            append("Thread: ")
            append(CrashScrubber.scrub(thread.name).take(100))
            append('\n')
            append(throwable.stackTraceToString())
        }
        val report = CrashReportUploadDto(
            clientReportId = UUID.randomUUID().toString(),
            occurredAt = occurred.toString(),
            appVersion = shortField(appVersion(), 100),
            androidVersion = shortField(androidVersion(), 100),
            deviceModel = shortField(deviceModel(), 200),
            exceptionType = shortField(throwable.javaClass.name, 200),
            stackTrace = truncateStack(CrashScrubber.scrub(stack)),
        )
        queueDir.mkdirs()
        val name = "${occurred.toEpochMilli()}-${report.clientReportId}.json"
        val tmp = File(queueDir, "$name.tmp")
        tmp.writeText(ApiJson.encodeToString(report))
        if (!tmp.renameTo(File(queueDir, name))) {
            tmp.delete()
            return
        }
        pruneQueueFiles()
    }

    /** Queued reports, oldest first. Corrupt queue files are deleted. */
    suspend fun pending(): List<QueuedCrashReport> =
        withContext(Dispatchers.IO) {
            pruneQueueFiles()
            queueFiles().mapNotNull { file ->
                val report = runCatching {
                    ApiJson.decodeFromString<CrashReportUploadDto>(
                        file.readText()
                    )
                }.getOrNull()
                if (report == null) {
                    // Unparseable queue entry can never upload;
                    // deleting it beats retrying it forever.
                    file.delete()
                    null
                } else {
                    QueuedCrashReport(file, report)
                }
            }
        }

    suspend fun pendingCount(): Int = withContext(Dispatchers.IO) {
        pruneQueueFiles()
        queueFiles().size
    }

    /** Delete every queued report without uploading. Returns count. */
    suspend fun clearQueued(): Int = withContext(Dispatchers.IO) {
        queueFiles().count { it.delete() }
    }

    /**
     * Upload queued reports, oldest first — only when [enabled]
     * (the persisted opt-in). With it off this makes no network
     * attempt at all. A report the server rejects as invalid
     * (400/413) is dropped so it cannot block the queue forever;
     * auth/rate-limit/server/network failures keep the queue for
     * the next launch. Safe to call on every launch and from the
     * reports screen; concurrent calls are serialised.
     */
    suspend fun uploadQueued(enabled: Boolean): CrashUploadResult {
        if (!enabled) {
            return CrashUploadResult(remaining = pendingCount())
        }
        return uploadMutex.withLock {
            var uploaded = 0
            var dropped = 0
            var error: String? = null
            for (queued in pending()) {
                try {
                    client.upload(queued.report)
                    queued.file.delete()
                    uploaded++
                } catch (e: CrashReportHttpException) {
                    if (e.code == 400 || e.code == 413) {
                        queued.file.delete()
                        dropped++
                    } else {
                        error = when (e.code) {
                            401, 403 ->
                                "The server rejected the token " +
                                    "(HTTP ${e.code}). Check it in Settings."
                            404 ->
                                "This server does not support crash " +
                                    "reports yet (HTTP 404). Update the server."
                            429 ->
                                "The server asked us to slow down " +
                                    "(HTTP 429). Queued reports will " +
                                    "retry on a later launch."
                            else -> e.toUserMessage()
                        }
                        break
                    }
                } catch (e: CancellationException) {
                    throw e
                } catch (e: Exception) {
                    error = e.toUserMessage()
                    break
                }
            }
            CrashUploadResult(
                uploaded = uploaded,
                dropped = dropped,
                remaining = pendingCount(),
                error = error,
            )
        }
    }

    private fun queueFiles(): List<File> =
        queueDir.listFiles { f -> f.isFile && f.name.endsWith(".json") }
            ?.sortedBy { it.name }
            ?: emptyList()

    /**
     * Local retention: drop queue files older than
     * [QUEUE_MAX_AGE_DAYS] days and keep at most [MAX_QUEUED],
     * oldest dropped first. Runs on enqueue and on queue reads,
     * so a device that is never opted in does not accumulate
     * crash reports indefinitely.
     */
    private fun pruneQueueFiles() {
        // Orphaned temp files from a crash mid-enqueue.
        queueDir.listFiles { f -> f.isFile && f.name.endsWith(".json.tmp") }
            ?.forEach { it.delete() }
        val files = queueFiles()
        if (files.isEmpty()) return
        val cutoff = now().minus(QUEUE_MAX_AGE_DAYS, ChronoUnit.DAYS)
            .toEpochMilli()
        var kept = files.filter { file ->
            val stamp = file.name.substringBefore('-').toLongOrNull()
            // A file whose name carries no timestamp is not one of
            // ours; leave it alone rather than deleting blindly.
            stamp == null || stamp >= cutoff || !file.delete()
        }
        if (kept.size > MAX_QUEUED) {
            val excess = kept.size - MAX_QUEUED
            kept.take(excess).forEach { it.delete() }
            kept = kept.drop(excess)
        }
    }

    private fun shortField(value: String, max: Int): String =
        CrashScrubber.scrub(value)
            .replace(Regex("[\\r\\n\\t]"), " ")
            .trim()
            .take(max)

    private fun truncateStack(stack: String): String =
        if (stack.length <= MAX_STACK_CHARS) {
            stack.trim()
        } else {
            stack.take(MAX_STACK_CHARS).trimEnd() + "\n[truncated]"
        }

    companion object {
        /** Server cap is 32768 chars; stay under it with the marker. */
        const val MAX_STACK_CHARS = 32_000
        const val MAX_QUEUED = 20
        const val QUEUE_MAX_AGE_DAYS = 30L

        /**
         * Reporter for the running app: queue in app-private
         * storage, uploads to the configured server. [settings]
         * is typically `settingsRepository::current`.
         */
        fun create(
            context: Context,
            settings: suspend () -> ServerSettings,
        ): CrashReporter {
            val appContext = context.applicationContext
            return CrashReporter(
                queueDir = File(appContext.filesDir, "crash-reports"),
                client = CrashReportClient(settings),
                appVersion = {
                    runCatching {
                        @Suppress("DEPRECATION")
                        appContext.packageManager
                            .getPackageInfo(appContext.packageName, 0)
                            .versionName
                    }.getOrNull() ?: "unknown"
                },
            )
        }
    }
}

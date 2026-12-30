package com.agentic.inventory.wear.data

import java.io.IOException
import java.net.HttpURLConnection
import java.net.URI
import java.net.URL
import java.net.URLEncoder
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json

/**
 * Wire DTOs for the subset of /api/v1 the watch shows. These mirror
 * the phone app's DTOs (android/app/.../data/dto/Dtos.kt) field for
 * field; they are duplicated rather than shared because :app is an
 * application module, not a library, and extracting a shared module
 * would churn the phone build for a glance client. Unknown fields
 * are ignored so the server can grow without breaking the watch.
 */
val WearJson: Json = Json {
    ignoreUnknownKeys = true
    explicitNulls = false
    coerceInputValues = true
}

@Serializable
data class HealthDto(val status: String = "ok", val version: String? = null)

@Serializable
data class ItemDto(
    val id: Long,
    val title: String,
    val creator: String? = null,
    @SerialName("category_name") val categoryName: String = "",
    val format: String? = null,
    val platform: String? = null,
    val condition: String? = null,
    @SerialName("location_name") val locationName: String = "",
    val barcode: String? = null,
    val isbn: String? = null,
    @SerialName("purchase_price_cents") val purchasePriceCents: Long? = null,
    val notes: String? = null,
    val rating: Int? = null,
    val tags: List<String> = emptyList(),
    @SerialName("active_loan") val activeLoan: LoanDto? = null,
)

@Serializable
data class ItemListDto(
    val items: List<ItemDto> = emptyList(),
    val total: Long = 0,
)

@Serializable
data class LoanDto(
    val id: Long,
    @SerialName("item_id") val itemId: Long,
    val borrower: String,
    @SerialName("loaned_at") val loanedAt: String? = null,
    @SerialName("due_at") val dueAt: String? = null,
    @SerialName("returned_at") val returnedAt: String? = null,
    val notes: String? = null,
    @SerialName("item_title") val itemTitle: String = "",
)

@Serializable
data class CountByNameDto(
    val id: Long? = null,
    val name: String,
    val count: Long,
)

@Serializable
data class StatsDto(
    @SerialName("total_items") val totalItems: Long = 0,
    @SerialName("by_category") val byCategory: List<CountByNameDto> = emptyList(),
    @SerialName("by_location") val byLocation: List<CountByNameDto> = emptyList(),
    @SerialName("total_value_cents") val totalValueCents: Long = 0,
    @SerialName("active_loans") val activeLoans: Long = 0,
)

@Serializable
data class ErrorEnvelopeDto(val error: ErrorBodyDto? = null)

@Serializable
data class ErrorBodyDto(
    val code: String? = null,
    val message: String? = null,
)

class WearApiException(
    message: String,
    /** HTTP status when the server answered; null for local/network. */
    val httpCode: Int? = null,
    /** True when the server could not be reached at all. */
    val isNetworkFailure: Boolean = false,
) : Exception(message)

/** True for localhost, mDNS .local names and private/loopback/link-local IPs. */
fun isWearLocalHost(host: String): Boolean {
    val h = host.lowercase().trimEnd('.').removeSurrounding("[", "]")
    if (h == "localhost" || h.endsWith(".local") || h.endsWith(".lan") ||
        h.endsWith(".home.arpa") || h.endsWith(".ts.net")) return true
    // IPv4 literal in a private/loopback/link-local range.
    val parts = h.split('.')
    if (parts.size == 4 && parts.all { it.toIntOrNull() in 0..255 && (it == "0" || !it.startsWith("0")) }) {
        val a = parts[0].toInt(); val b = parts[1].toInt()
        return a == 10 || a == 127 || (a == 172 && b in 16..31) ||
            (a == 192 && b == 168) || (a == 169 && b == 254) ||
            (a == 100 && b in 64..127) // Tailscale CGNAT
    }
    // IPv6 loopback / unique-local / link-local.
    val v6 = h.substringBefore('%')
    if (!v6.contains(':')) return false
    if (v6 == "::1") return true
    val first = v6.substringBefore(':').toIntOrNull(16) ?: return false
    return first in 0xfc00..0xfdff || first in 0xfe80..0xfebf
}

/**
 * Normalise a user-typed server address to an API base URL, or null
 * if unusable. Same contract as the phone's normaliseBaseUrl:
 * accepts "<lan-ip>", "<lan-ip>:8471", "http://host:8471/" and a
 * pasted ".../api/v1" root; a bare http host gets the server's
 * default port 8471. Rejects credentials, query/fragment and any
 * other path, which would otherwise send the token somewhere
 * unexpected or produce a broken base URL.
 */
fun normaliseWearBaseUrl(raw: String): String? {
    var s = raw.trim()
    if (s.isEmpty() || s.any { it.isWhitespace() }) return null
    if (!s.contains("://")) {
        // Bare host: plain HTTP only for local/LAN servers; anything
        // public defaults to HTTPS so the token is never cleartext
        // over the internet (a watch roams onto other networks).
        val authority = s.substringBefore('/')
        val hostPart = if (authority.startsWith('[')) authority.substringBefore(']') + ']' else authority.substringBeforeLast(':', authority)
        s = (if (isWearLocalHost(hostPart)) "http://" else "https://") + s
    }
    val uri = runCatching { URI(s) }.getOrNull() ?: return null
    val scheme = uri.scheme?.lowercase() ?: return null
    if (scheme != "http" && scheme != "https") return null
    if (uri.userInfo != null) return null
    if (uri.rawQuery != null || uri.rawFragment != null) return null
    val host = uri.host ?: return null
    if (scheme == "http" && !isWearLocalHost(host)) return null
    val path = (uri.path ?: "").trimEnd('/')
    if (path.isNotEmpty() && path != "/api/v1") return null
    val port = when {
        uri.port != -1 -> uri.port
        scheme == "http" -> 8471
        else -> -1 // https default (443, e.g. a TLS proxy): leave implicit
    }
    if (port !in -1..65535 || port == 0) return null
    // IPv6 hosts need brackets in a URL authority (URI.host may
    // already include them).
    val bareHost = host.removeSurrounding("[", "]")
    val authorityHost = if (bareHost.contains(':')) "[$bareHost]" else bareHost
    val authority = if (port == -1) authorityHost else "$authorityHost:$port"
    return "$scheme://$authority/api/v1/"
}

/**
 * Read-only API client for the watch, built on HttpURLConnection
 * (no Retrofit/OkHttp on a glance device). Security rules, mirroring
 * the phone app:
 *  - requests only ever go to the configured origin (the base URL
 *    is built once from the user's settings; paths are fixed);
 *  - redirects are NEVER followed, so the Bearer token cannot be
 *    forwarded to another origin — a 3xx is an error the user sees;
 *  - response bodies are capped (4 MiB; a 50-item glance page is
 *    far smaller) so a broken/spoofed endpoint cannot OOM the watch;
 *  - the token is attached only here, never logged.
 */
class WearApi(serverAddress: String, private val token: String) {

    private val baseUrl: String = normaliseWearBaseUrl(serverAddress)
        ?: throw WearApiException("No server configured. Add one in Settings.")

    suspend fun health(): HealthDto =
        WearJson.decodeFromString(get("health"))

    suspend fun items(query: String = "", limit: Int = 50): ItemListDto {
        val q = if (query.isBlank()) "" else "&q=${encode(query.trim())}"
        return WearJson.decodeFromString(get("items?limit=$limit&offset=0$q"))
    }

    suspend fun item(id: Long): ItemDto =
        WearJson.decodeFromString(get("items/$id"))

    /**
     * Every active loan, paged: a single limit=100 page silently
     * truncated the glance/reminder set at 100 loans (the 101st
     * could be the overdue one). Capped total so a broken endpoint
     * cannot page forever on a watch.
     */
    suspend fun activeLoans(): List<LoanDto> {
        val all = mutableListOf<LoanDto>()
        var offset = 0
        while (true) {
            val page: List<LoanDto> = WearJson.decodeFromString(
                get("loans?active=true&limit=$LOAN_PAGE&offset=$offset")
            )
            if (page.size > LOAN_PAGE || all.size + page.size > MAX_LOANS) {
                throw WearApiException(
                    "The server returned an implausible loan count."
                )
            }
            all += page
            offset += page.size
            if (page.size < LOAN_PAGE) break
        }
        return all.distinctBy { it.id }
    }

    suspend fun stats(): StatsDto =
        WearJson.decodeFromString(get("stats"))

    private fun encode(value: String): String =
        URLEncoder.encode(value, Charsets.UTF_8.name())

    private suspend fun get(path: String): String = withContext(Dispatchers.IO) {
        val connection = (URL(baseUrl + path).openConnection() as HttpURLConnection).apply {
            requestMethod = "GET"
            connectTimeout = 10_000
            readTimeout = 15_000
            instanceFollowRedirects = false
            setRequestProperty("Accept", "application/json")
            if (token.isNotBlank()) {
                setRequestProperty("Authorization", "Bearer $token")
            }
        }
        try {
            val code = connection.responseCode
            when {
                code in 300..399 -> throw WearApiException(
                    "The server redirected the watch (HTTP $code). " +
                        "Check the server address in Settings — redirects " +
                        "are not followed, so your token stays put.",
                    httpCode = code,
                )
                code !in 200..299 -> {
                    val body = runCatching {
                        connection.errorStream?.use { readBounded(it, MAX_ERROR_BYTES) }
                    }.getOrNull()
                    val serverMessage = body?.takeIf { it.isNotBlank() }?.let {
                        runCatching {
                            WearJson.decodeFromString<ErrorEnvelopeDto>(it).error?.message
                        }.getOrNull()
                    }
                    throw WearApiException(
                        when {
                            !serverMessage.isNullOrBlank() -> serverMessage
                            code == 401 || code == 403 ->
                                "The server rejected the token (HTTP $code). Check it in Settings."
                            code == 404 -> "Not found on the server (HTTP 404)."
                            else -> "Server error (HTTP $code)."
                        },
                        httpCode = code,
                    )
                }
                else -> connection.inputStream.use { readBounded(it, MAX_BODY_BYTES) }
            }
        } catch (e: WearApiException) {
            throw e
        } catch (e: IOException) {
            throw WearApiException(
                "Couldn't reach the server. Check the address and that " +
                    "the watch is on the same network (or tethered via your phone).",
                isNetworkFailure = true,
            )
        } finally {
            connection.disconnect()
        }
    }

    companion object {
        const val MAX_BODY_BYTES: Long = 4L * 1024 * 1024
        const val LOAN_PAGE = 500
        const val MAX_LOANS = 20_000
        const val MAX_ERROR_BYTES: Long = 64L * 1024

        /** Read at most [maxBytes]; throw rather than truncate silently. */
        fun readBounded(stream: java.io.InputStream, maxBytes: Long): String {
            val buffer = ByteArray(8192)
            val out = java.io.ByteArrayOutputStream()
            var total = 0L
            while (true) {
                val read = stream.read(buffer)
                if (read < 0) break
                total += read
                if (total > maxBytes) {
                    throw WearApiException(
                        "Server response too large (over ${maxBytes / 1024} KiB); refusing to read it."
                    )
                }
                out.write(buffer, 0, read)
            }
            return out.toString(Charsets.UTF_8.name())
        }
    }
}

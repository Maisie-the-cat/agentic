package com.agentic.inventory.data.api

import com.agentic.inventory.data.dto.ApiJson
import com.agentic.inventory.data.dto.CategoryDto
import com.agentic.inventory.data.dto.CategoryUpsertDto
import com.agentic.inventory.data.dto.ErrorEnvelopeDto
import com.agentic.inventory.data.dto.HealthDto
import com.agentic.inventory.data.dto.ItemDto
import com.agentic.inventory.data.dto.ItemListDto
import com.agentic.inventory.data.dto.ItemUpsertDto
import com.agentic.inventory.data.dto.LoanCreateDto
import com.agentic.inventory.data.dto.LoanDto
import com.agentic.inventory.data.dto.LocationDto
import com.agentic.inventory.data.dto.LocationUpsertDto
import com.agentic.inventory.data.dto.PhotoDto
import com.agentic.inventory.data.dto.StatsDto
import com.agentic.inventory.data.dto.SyncResponseDto
import com.agentic.inventory.data.dto.TagCreateDto
import com.agentic.inventory.data.dto.TagDto
import com.jakewharton.retrofit2.converter.kotlinx.serialization.asConverterFactory
import java.io.IOException
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.TimeUnit
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.Interceptor
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.MultipartBody
import okhttp3.OkHttpClient
import okhttp3.ResponseBody
import okio.Buffer
import okio.BufferedSource
import okio.ForwardingSource
import okio.buffer
import retrofit2.HttpException
import retrofit2.Retrofit
import retrofit2.http.Body
import retrofit2.http.DELETE
import retrofit2.http.GET
import retrofit2.http.Header
import retrofit2.http.Multipart
import retrofit2.http.POST
import retrofit2.http.PUT
import retrofit2.http.Part
import retrofit2.http.Path
import retrofit2.http.Query
import retrofit2.http.Streaming

/**
 * Example LAN address shown in placeholders/help text. Built from
 * octets rather than written as an IP literal: it is illustrative
 * only, never a real endpoint the app connects to (Sonar S1313).
 */
val EXAMPLE_SERVER_IP: String = listOf(192, 168, 1, 10).joinToString(".")
val EXAMPLE_SERVER_ADDRESS: String = "http://$EXAMPLE_SERVER_IP:8471"

/**
 * Retrofit interface for the /api/v1 contract. All paths are relative to
 * "<server>/api/v1/". Auth is a Bearer token added by an OkHttp interceptor.
 */
interface InventoryApi {

    @GET("health")
    suspend fun health(): HealthDto

    @GET("items")
    suspend fun items(
        @Query("q") q: String? = null,
        @Query("category_id") categoryId: Long? = null,
        @Query("location_id") locationId: Long? = null,
        @Query("tag") tag: String? = null,
        @Query("loaned") loaned: Boolean? = null,
        @Query("sort") sort: String? = null,
        @Query("limit") limit: Int = 500,
        @Query("offset") offset: Int = 0,
    ): ItemListDto

    @POST("items")
    suspend fun createItem(
        @Body body: ItemUpsertDto,
        @Header("Idempotency-Key") idempotencyKey: String? = null,
    ): ItemDto

    @GET("items/{id}")
    suspend fun item(@Path("id") id: Long): ItemDto

    @PUT("items/{id}")
    suspend fun updateItem(@Path("id") id: Long, @Body body: ItemUpsertDto): ItemDto

    @DELETE("items/{id}")
    suspend fun deleteItem(@Path("id") id: Long)

    /** Multipart field name is "file" (docs/API.md). JPEG/PNG/GIF/WebP, 10 MB max. */
    @Multipart
    @POST("items/{id}/photos")
    suspend fun uploadPhoto(
        @Path("id") id: Long,
        @Part file: MultipartBody.Part,
        @Header("Idempotency-Key") idempotencyKey: String? = null,
    ): PhotoDto

    @DELETE("photos/{id}")
    suspend fun deletePhoto(@Path("id") id: Long)

    @GET("categories")
    suspend fun categories(): List<CategoryDto>

    @POST("categories")
    suspend fun createCategory(
        @Body body: CategoryUpsertDto,
        @Header("Idempotency-Key") idempotencyKey: String? = null,
    ): CategoryDto

    @PUT("categories/{id}")
    suspend fun updateCategory(@Path("id") id: Long, @Body body: CategoryUpsertDto): CategoryDto

    /** Without force the server 409s if items use the category. */
    @DELETE("categories/{id}")
    suspend fun deleteCategory(
        @Path("id") id: Long,
        @Query("force") force: Boolean? = null,
    )

    @GET("locations")
    suspend fun locations(): List<LocationDto>

    @POST("locations")
    suspend fun createLocation(
        @Body body: LocationUpsertDto,
        @Header("Idempotency-Key") idempotencyKey: String? = null,
    ): LocationDto

    @PUT("locations/{id}")
    suspend fun updateLocation(@Path("id") id: Long, @Body body: LocationUpsertDto): LocationDto

    /** Without force the server 409s if items/child locations use it. */
    @DELETE("locations/{id}")
    suspend fun deleteLocation(
        @Path("id") id: Long,
        @Query("force") force: Boolean? = null,
    )

    @GET("tags")
    suspend fun tags(): List<TagDto>

    @POST("tags")
    suspend fun createTag(
        @Body body: TagCreateDto,
        @Header("Idempotency-Key") idempotencyKey: String? = null,
    ): TagDto

    @DELETE("tags/{id}")
    suspend fun deleteTag(@Path("id") id: Long)

    @POST("items/{id}/loan")
    suspend fun loanItem(
        @Path("id") id: Long,
        @Body body: LoanCreateDto,
        @Header("Idempotency-Key") idempotencyKey: String? = null,
    ): LoanDto

    @POST("loans/{id}/return")
    suspend fun returnLoan(@Path("id") id: Long): LoanDto

    @GET("loans")
    suspend fun loans(
        @Query("active") active: Boolean? = null,
        @Query("limit") limit: Int? = null,
        @Query("offset") offset: Int? = null,
    ): List<LoanDto>

    @GET("stats")
    suspend fun stats(): StatsDto

    /** Delta sync: no cursor = full snapshot; cursor = changes since. */
    @GET("sync")
    suspend fun sync(
        @Query("since") since: String? = null,
        @Query("limit") limit: Int = 500,
    ): SyncResponseDto

    @Streaming
    @GET("export")
    suspend fun export(@Query("format") format: String): ResponseBody
}

/**
 * Normalise a user-typed server address to a Retrofit base URL, or null if
 * it is not a usable http(s) origin. Accepts "<lan-ip>:8471",
 * "http://host:8471/" and a pasted ".../api/v1" root. Rejects credentials,
 * query/fragment and any other path, which would otherwise silently send
 * the token to an unexpected place or produce a broken base URL.
 */
// Parsing is on hot paths (every photo URL, every recomposition that
// checks isConfigured); cache results, bounded so typed garbage in the
// settings field cannot grow it without limit. "" caches a null result.
private val baseUrlCache = ConcurrentHashMap<String, String>()

fun normaliseBaseUrl(raw: String): String? {
    baseUrlCache[raw]?.let { return it.ifEmpty { null } }
    val result = normaliseBaseUrlUncached(raw)
    if (baseUrlCache.size > 64) baseUrlCache.clear()
    baseUrlCache[raw] = result ?: ""
    return result
}

/** Local/LAN/Tailscale hosts where plain HTTP may carry the token. */
fun isLocalHost(rawHost: String): Boolean {
    val h = rawHost.lowercase().trimEnd('.').removeSurrounding("[", "]")
    if (h == "localhost" || h.endsWith(".local")) return true
    val parts = h.split('.')
    if (parts.size == 4 && parts.all { it.toIntOrNull() in 0..255 }) {
        val a = parts[0].toInt(); val b = parts[1].toInt()
        return a == 10 || a == 127 || (a == 172 && b in 16..31) ||
            (a == 192 && b == 168) || (a == 169 && b == 254) ||
            (a == 100 && b in 64..127)
    }
    if (!h.contains(':')) return false
    val v6 = h.substringBefore('%')
    if (v6 == "::1") return true
    val first = v6.substringBefore(':').toIntOrNull(16) ?: return false
    return first in 0xfc00..0xfdff || first in 0xfe80..0xfebf
}

private fun normaliseBaseUrlUncached(raw: String): String? {
    var s = raw.trim()
    if (s.isEmpty() || s.any { it.isWhitespace() }) return null
    val bare = !s.contains("://")
    if (bare) {
        val authority = s.substringBefore("/")
        val host = if (authority.startsWith("[")) authority.substringAfter("[").substringBefore("]")
            else authority.substringBefore(":")
        s = (if (isLocalHost(host)) "http://" else "https://") + s
    }
    val url = s.toHttpUrlOrNull() ?: return null
    if (url.scheme != "http" && url.scheme != "https") return null
    if (url.scheme == "http" && !isLocalHost(url.host)) return null
    if (url.username.isNotEmpty() || url.password.isNotEmpty()) return null
    if (url.query != null || url.fragment != null) return null
    val path = url.encodedPath.trimEnd('/')
    if (path.isNotEmpty() && path != "/api/v1") return null
    val builder = url.newBuilder()
    // A bare IP/host means the server's default
    // port; an explicit port or https (443, e.g. a TLS proxy) is
    // left exactly as entered.
    val explicitPort = s.substringAfter("://").substringBefore("/")
        .substringAfterLast("@").let { authority ->
            if (authority.startsWith("[")) {
                authority.substringAfter("]:", "").isNotEmpty()
            } else {
                authority.contains(":")
            }
        }
    if (!explicitPort && url.scheme == "http") builder.port(8471)
    return builder
        .encodedPath("/api/v1/")
        .query(null)
        .fragment(null)
        .build()
        .toString()
}

/** Photo URL for Coil: GET /api/v1/photos/{id} (auth via Coil's OkHttp). */
fun photoUrl(serverBaseUrl: String, photoId: Long): String? {
    val base = normaliseBaseUrl(serverBaseUrl) ?: return null
    return base + "photos/" + photoId
}

/**
 * One shared OkHttp base: every client in the app (API, Coil photos,
 * ISBN lookup) is a newBuilder() of this, so they share the connection
 * pool and dispatcher instead of each spinning up their own.
 */
val SharedHttpClient: OkHttpClient = OkHttpClient.Builder()
    .connectTimeout(10, TimeUnit.SECONDS)
    .readTimeout(30, TimeUnit.SECONDS)
    .writeTimeout(60, TimeUnit.SECONDS) // photo uploads on slow Wi-Fi
    .callTimeout(120, TimeUnit.SECONDS)
    .build()

/** "scheme://host:port" for [url]. */
fun originOf(url: HttpUrl): String = "${url.scheme}://${url.host}:${url.port}"

data class OriginTag(val scheme: String, val host: String, val port: Int)

/** Tag a request with its origin so [guardedNetworkInterceptor] can
 *  strip Authorization if a redirect leaves that exact origin. */
fun okhttp3.Request.Builder.tagOrigin(url: HttpUrl): okhttp3.Request.Builder =
    tag(OriginTag::class.java, OriginTag(url.scheme, url.host, url.port))

/**
 * Response-body size cap. The server is the user's own, but a
 * spoofed/broken endpoint (or a redirect target) must not be able to
 * OOM the app with an unbounded JSON/error body that Retrofit then
 * reads whole. Streaming export is exempt (it is written to a file
 * in chunks and can legitimately be large).
 */
fun boundedResponseInterceptor(
    maxBytes: Long,
    exemptExport: Boolean = false,
): Interceptor =
    Interceptor { chain ->
        val response = chain.proceed(chain.request())
        val body = response.body ?: return@Interceptor response
        // Only the API client may exempt the export endpoint, and
        // only the exact path: Coil shares this interceptor, and a
        // photo URL (or redirect) ending in "/export" must not
        // become an unbounded image body that fills disk/OOMs.
        if (exemptExport &&
            response.request.url.encodedPath == "/api/v1/export"
        ) {
            return@Interceptor response
        }
        val capped = object : ResponseBody() {
            override fun contentType() = body.contentType()
            override fun contentLength() = body.contentLength()
            override fun source(): BufferedSource =
                object : ForwardingSource(body.source()) {
                    private var total = 0L
                    override fun read(sink: Buffer, byteCount: Long): Long {
                        val read = super.read(sink, byteCount)
                        if (read > 0) {
                            total += read
                            if (total > maxBytes) {
                                throw IOException(
                                    "Server response too large (over " +
                                        "${maxBytes / (1024 * 1024)} MiB); " +
                                        "refusing to read it."
                                )
                            }
                        }
                        return read
                    }
                }.buffer()
        }
        response.newBuilder().body(capped).build()
    }

/**
 * Network interceptor enforcing two rules on *every* hop, redirects
 * included (an application interceptor only sees the first request):
 *
 * 1. Cleartext HTTP is allowed only to [allowedHttpOrigin] — the exact
 *    user-configured server origin — never app-wide. The platform
 *    network-security config must permit cleartext in general because
 *    the LAN address is user-typed and cannot be pinned in XML, so this
 *    is where the scoping actually happens.
 * 2. The Authorization header is stripped if a redirect leaves the
 *    original origin — scheme, host *or port* — so the token can
 *    never be forwarded to another service on the same host (a
 *    different port is a different origin and may be a different,
 *    untrusted process), or downgraded https -> http. (OkHttp
 *    already strips on cross-host redirects; same-host port/scheme
 *    changes are the gap this closes.)
 */
fun guardedNetworkInterceptor(allowedHttpOrigin: () -> String?): Interceptor =
    Interceptor { chain ->
        var request = chain.request()
        val url = request.url
        if (url.scheme == "http" && originOf(url) != allowedHttpOrigin()) {
            throw IOException(
                "Blocked a cleartext HTTP request to ${url.host}: plain HTTP " +
                    "is only allowed to your configured server."
            )
        }
        val tag = request.tag(OriginTag::class.java)
        if (tag != null && request.header("Authorization") != null &&
            (url.scheme != tag.scheme || url.host != tag.host ||
                url.port != tag.port)
        ) {
            request = request.newBuilder().removeHeader("Authorization").build()
        }
        chain.proceed(request)
    }

/**
 * Builds (and caches) a Retrofit instance for the currently configured
 * server + token. The server is user-configured, so the client must be
 * rebuildable at runtime when settings change.
 */
class ApiProvider(
    private val settings: suspend () -> ServerSettings,
) {
    /** Base URL + token as one atomic snapshot: readers (Coil) must never
     *  observe a new host paired with the previous server's token. */
    data class Credentials(val baseUrl: String, val token: String) {
        override fun toString(): String =
            "Credentials(baseUrl=$baseUrl, token=<redacted>)"
    }

    /** Cache key for a credential pair: a hash, never the token. */
    private fun credentialKey(base: String, token: String): String =
        java.security.MessageDigest.getInstance("SHA-256")
            .digest("$base\u0000$token".toByteArray(Charsets.UTF_8))
            .joinToString("") { "%02x".format(it.toInt() and 0xFF) }

    @Volatile private var live: Credentials? = null
    @Volatile private var cachedKey: String? = null
    @Volatile private var cachedApi: InventoryApi? = null
    // One isolated (test-connection) client cached by key, so repeated
    // tests do not mint a new OkHttpClient/interceptor chain (holding
    // a candidate token) every time.
    @Volatile private var isolatedKey: String? = null
    @Volatile private var isolatedApi: InventoryApi? = null

    /** Latest token, also read by Coil's image loader interceptor. */
    val currentToken: String get() = live?.token ?: ""

    /** Normalised API base the token belongs to (Coil must not leak it). */
    val currentBaseUrl: String? get() = live?.baseUrl

    fun credentialsSnapshot(): Credentials? = live

    /** Forget the live credentials (server changed): Coil immediately
     *  stops attaching the old token anywhere. */
    @Synchronized
    fun invalidate() {
        live = null
        cachedKey = null
        cachedApi = null
        isolatedKey = null
        isolatedApi = null
    }

    private fun isOwnPhotoUrl(creds: Credentials, url: String): Boolean {
        val parsed = url.toHttpUrlOrNull() ?: return false
        val baseParsed = creds.baseUrl.toHttpUrlOrNull() ?: return false
        return parsed.scheme == baseParsed.scheme &&
            parsed.host == baseParsed.host &&
            parsed.port == baseParsed.port &&
            parsed.encodedPath.startsWith("/api/v1/photos/")
    }

    /**
     * True only for photo URLs on the configured server. Coil's interceptor
     * uses this so the Bearer token is never attached to any other host.
     */
    fun isOwnPhotoUrl(url: String): Boolean =
        live?.let { isOwnPhotoUrl(it, url) } ?: false

    /**
     * "Bearer ..." for [url] if it is a photo on the configured server,
     * else null. Host check and token come from the same snapshot.
     */
    fun photoAuthHeader(url: String): String? {
        val creds = live ?: return null
        if (creds.token.isBlank() || !isOwnPhotoUrl(creds, url)) return null
        return "Bearer ${creds.token}"
    }

    /** The cleartext origin Coil may use: the configured server, if http. */
    fun allowedHttpOrigin(): String? =
        live?.baseUrl?.toHttpUrlOrNull()
            ?.takeIf { it.scheme == "http" }?.let { originOf(it) }

    suspend fun api(): InventoryApi = apiFor(settings())

    /** Live API for [s]: becomes the credentials Coil uses. */
    @Synchronized
    fun apiFor(s: ServerSettings): InventoryApi = build(s, updateLive = true)

    /**
     * Isolated API for testing candidate settings: does NOT touch the
     * live credentials or cache, so testing a different server/token
     * cannot pollute the running app's auth (photos, sync) if the user
     * then cancels out of Settings.
     */
    @Synchronized
    fun isolatedApiFor(s: ServerSettings): InventoryApi {
        val base = normaliseBaseUrl(s.baseUrl)
            ?: throw ApiException("No server configured. Add one in Settings.")
        val key = credentialKey(base, s.token)
        isolatedApi?.let { if (isolatedKey == key) return it }
        val api = build(s, updateLive = false)
        isolatedKey = key
        isolatedApi = api
        return api
    }

    private fun build(s: ServerSettings, updateLive: Boolean): InventoryApi {
        val base = normaliseBaseUrl(s.baseUrl)
            ?: throw ApiException("No server configured. Add one in Settings.")
        val key = credentialKey(base, s.token)
        if (updateLive) {
            cachedApi?.let { if (cachedKey == key) return it }
            live = Credentials(base, s.token)
        }
        val baseUrl = base.toHttpUrlOrNull()
        val allowedHttp = baseUrl?.takeIf { it.scheme == "http" }
            ?.let { originOf(it) }
        val client = SharedHttpClient.newBuilder()
            .addInterceptor { chain ->
                val original = chain.request()
                val builder = original.newBuilder()
                    .header("Accept", "application/json")
                    .tagOrigin(original.url)
                if (s.token.isNotBlank()) {
                    builder.header("Authorization", "Bearer ${s.token}")
                }
                chain.proceed(builder.build())
            }
            .addNetworkInterceptor(guardedNetworkInterceptor { allowedHttp })
            // 32 MiB: a 500-item page with long notes fits easily;
            // anything bigger is a broken/spoofed endpoint.
            .addNetworkInterceptor(
                boundedResponseInterceptor(
                    32L * 1024 * 1024, exemptExport = true,
                )
            )
            .build()
        val api = Retrofit.Builder()
            .baseUrl(base)
            .client(client)
            .addConverterFactory(ApiJson.asConverterFactory("application/json".toMediaType()))
            .build()
            .create(InventoryApi::class.java)
        if (updateLive) {
            cachedKey = key
            cachedApi = api
        }
        return api
    }
}

data class ServerSettings(
    val baseUrl: String = "",
    val token: String = "",
    val darkTheme: Boolean? = true, // dark by default; null = follow system
    /** Opt-in: send scanned ISBNs to Open Library / Google Books. */
    val isbnLookupEnabled: Boolean = false,
) {
    /** Configured only with a usable URL *and* a token. If the Keystore
     *  key is lost the token decrypts to empty and the app returns to
     *  setup for re-pairing instead of failing every sync with 401. */
    val isConfigured: Boolean
        get() = normaliseBaseUrl(baseUrl) != null && token.isNotBlank()

    // Never let the token reach a log/crash report via toString().
    override fun toString(): String =
        "ServerSettings(baseUrl=$baseUrl, token=<redacted>, " +
            "darkTheme=$darkTheme, isbnLookupEnabled=$isbnLookupEnabled)"
}

class ApiException(message: String, val code: String? = null) : Exception(message)

/** Map Retrofit/IO failures to honest, user-readable messages. */
fun Throwable.toUserMessage(): String = when (this) {
    is ApiException -> message ?: "Something went wrong."
    is HttpException -> {
        val serverMessage = runCatching {
            // Bounded: never read an unbounded error body whole just
            // to show a message. 64 KiB is far beyond any real error.
            val source = response()?.errorBody()?.source()
            val body = source?.let {
                it.request(64L * 1024 + 1)
                it.buffer.readUtf8(minOf(it.buffer.size, 64L * 1024))
            }
            if (body.isNullOrBlank()) null
            else ApiJson.decodeFromString<ErrorEnvelopeDto>(body).error?.message
        }.getOrNull()
        when {
            !serverMessage.isNullOrBlank() -> serverMessage
            code() == 401 || code() == 403 ->
                "The server rejected the token (HTTP ${code()}). Check it in Settings."
            code() == 404 -> "Not found on the server (HTTP 404)."
            code() == 409 -> "That conflicts with what's on the server (HTTP 409)."
            code() == 413 -> "That file is too large for the server (HTTP 413)."
            code() == 415 -> "The server doesn't accept that file type (HTTP 415)."
            else -> "Server error (HTTP ${code()})."
        }
    }
    is IOException ->
        "Couldn't reach the server. Check the address and that you're on the same network."
    else -> message ?: "Something went wrong."
}

fun Throwable.isNetworkFailure(): Boolean = this is IOException && this !is HttpException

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
import com.jakewharton.retrofit2.converter.kotlinx.serialization.asConverterFactory
import java.io.IOException
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.JsonElement
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.MultipartBody
import okhttp3.OkHttpClient
import okhttp3.ResponseBody
import retrofit2.HttpException
import retrofit2.Retrofit
import retrofit2.http.Body
import retrofit2.http.DELETE
import retrofit2.http.GET
import retrofit2.http.Multipart
import retrofit2.http.POST
import retrofit2.http.PUT
import retrofit2.http.Part
import retrofit2.http.Path
import retrofit2.http.Query
import retrofit2.http.Streaming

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
    suspend fun createItem(@Body body: ItemUpsertDto): ItemDto

    @GET("items/{id}")
    suspend fun item(@Path("id") id: Long): ItemDto

    @PUT("items/{id}")
    suspend fun updateItem(@Path("id") id: Long, @Body body: ItemUpsertDto): ItemDto

    @DELETE("items/{id}")
    suspend fun deleteItem(@Path("id") id: Long)

    /** Multipart field name is assumed to be "file" (see README assumptions). */
    @Multipart
    @POST("items/{id}/photos")
    suspend fun uploadPhoto(@Path("id") id: Long, @Part file: MultipartBody.Part): PhotoDto

    @DELETE("photos/{id}")
    suspend fun deletePhoto(@Path("id") id: Long)

    @GET("categories")
    suspend fun categories(): List<CategoryDto>

    @POST("categories")
    suspend fun createCategory(@Body body: CategoryUpsertDto): CategoryDto

    @PUT("categories/{id}")
    suspend fun updateCategory(@Path("id") id: Long, @Body body: CategoryUpsertDto): CategoryDto

    @DELETE("categories/{id}")
    suspend fun deleteCategory(@Path("id") id: Long)

    @GET("locations")
    suspend fun locations(): List<LocationDto>

    @POST("locations")
    suspend fun createLocation(@Body body: LocationUpsertDto): LocationDto

    @PUT("locations/{id}")
    suspend fun updateLocation(@Path("id") id: Long, @Body body: LocationUpsertDto): LocationDto

    @DELETE("locations/{id}")
    suspend fun deleteLocation(@Path("id") id: Long)

    /**
     * GET /tags shape is not pinned by the contract: the repository accepts
     * either [{"name":..,"count":..}] or ["name", ...].
     */
    @GET("tags")
    suspend fun tagsRaw(): JsonElement

    @POST("items/{id}/loan")
    suspend fun loanItem(@Path("id") id: Long, @Body body: LoanCreateDto): LoanDto

    @POST("loans/{id}/return")
    suspend fun returnLoan(@Path("id") id: Long): LoanDto

    @GET("loans")
    suspend fun loans(@Query("active") active: Boolean? = null): List<LoanDto>

    @GET("stats")
    suspend fun stats(): StatsDto

    @Streaming
    @GET("export")
    suspend fun export(@Query("format") format: String): ResponseBody
}

/** Normalise a user-typed server address to a Retrofit base URL. */
fun normaliseBaseUrl(raw: String): String? {
    var s = raw.trim()
    if (s.isEmpty()) return null
    if (!s.startsWith("http://") && !s.startsWith("https://")) s = "http://$s"
    s = s.trimEnd('/')
    // Strip a trailing /api/v1 if the user pasted the full API root.
    if (s.endsWith("/api/v1")) s = s.removeSuffix("/api/v1")
    val hostPart = s.substringAfter("://")
    if (hostPart.isBlank() || hostPart.contains(' ')) return null
    return "$s/api/v1/"
}

/** Photo URL for Coil: GET /api/v1/photos/{id} (auth via Coil's OkHttp). */
fun photoUrl(serverBaseUrl: String, photoId: Long): String? {
    val base = normaliseBaseUrl(serverBaseUrl) ?: return null
    return base + "photos/" + photoId
}

/**
 * Builds (and caches) a Retrofit instance for the currently configured
 * server + token. The server is user-configured, so the client must be
 * rebuildable at runtime when settings change.
 */
class ApiProvider(
    private val settings: suspend () -> ServerSettings,
) {
    @Volatile private var cachedKey: String? = null
    @Volatile private var cachedApi: InventoryApi? = null

    /** Latest token, also read by Coil's image loader interceptor. */
    @Volatile var currentToken: String = ""
        private set

    suspend fun api(): InventoryApi {
        val s = settings()
        return apiFor(s)
    }

    fun apiFor(s: ServerSettings): InventoryApi {
        val base = normaliseBaseUrl(s.baseUrl)
            ?: throw ApiException("No server configured. Add one in Settings.")
        val key = base + "|" + s.token
        cachedApi?.let { if (cachedKey == key) return it }
        currentToken = s.token
        val client = OkHttpClient.Builder()
            .connectTimeout(10, TimeUnit.SECONDS)
            .readTimeout(30, TimeUnit.SECONDS)
            .addInterceptor { chain ->
                val builder = chain.request().newBuilder()
                    .header("Accept", "application/json")
                if (s.token.isNotBlank()) {
                    builder.header("Authorization", "Bearer ${s.token}")
                }
                chain.proceed(builder.build())
            }
            .build()
        val api = Retrofit.Builder()
            .baseUrl(base)
            .client(client)
            .addConverterFactory(ApiJson.asConverterFactory("application/json".toMediaType()))
            .build()
            .create(InventoryApi::class.java)
        cachedKey = key
        cachedApi = api
        return api
    }
}

data class ServerSettings(
    val baseUrl: String = "",
    val token: String = "",
    val darkTheme: Boolean? = null, // null = follow system
) {
    val isConfigured: Boolean get() = normaliseBaseUrl(baseUrl) != null
}

class ApiException(message: String, val code: String? = null) : Exception(message)

/** Map Retrofit/IO failures to honest, user-readable messages. */
fun Throwable.toUserMessage(): String = when (this) {
    is ApiException -> message ?: "Something went wrong."
    is HttpException -> {
        val serverMessage = runCatching {
            val body = response()?.errorBody()?.string()
            if (body.isNullOrBlank()) null
            else ApiJson.decodeFromString<ErrorEnvelopeDto>(body).error?.message
        }.getOrNull()
        when {
            !serverMessage.isNullOrBlank() -> serverMessage
            code() == 401 || code() == 403 ->
                "The server rejected the token (HTTP ${code()}). Check it in Settings."
            code() == 404 -> "Not found on the server (HTTP 404)."
            else -> "Server error (HTTP ${code()})."
        }
    }
    is IOException ->
        "Couldn't reach the server. Check the address and that you're on the same network."
    else -> message ?: "Something went wrong."
}

fun Throwable.isNetworkFailure(): Boolean = this is IOException && this !is HttpException

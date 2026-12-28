package com.agentic.inventory.data.metadata

import com.agentic.inventory.data.api.SharedHttpClient
import com.agentic.inventory.data.api.guardedNetworkInterceptor
import com.agentic.inventory.data.dto.ApiJson
import com.agentic.inventory.util.PhotoSniff
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonObject
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.OkHttpClient
import okhttp3.Request
import java.util.concurrent.TimeUnit

/** Metadata suggested by an ISBN lookup. All fields optional. */
data class BookMetadata(
    val title: String? = null,
    val author: String? = null,
    val publisher: String? = null,
    val year: String? = null,
    val coverUrl: String? = null,
    val source: String,
)

/**
 * ISBN metadata lookup: Open Library first, Google Books as fallback.
 *
 * Privacy: this sends the ISBN (only the ISBN) to a third party, so it is
 * strictly opt-in (Settings, off by default) and only ever runs for a
 * scanned/typed ISBN the user is adding. Results are suggestions the user
 * confirms; they never overwrite fields the user has typed.
 */
class IsbnLookup(
    // Shared by default: constructing a lookup per scan must not
    // mint a new OkHttpClient/interceptor chain every time.
    private val client: OkHttpClient = sharedClient,
) {
    suspend fun lookup(isbn: String): BookMetadata? = withContext(Dispatchers.IO) {
        val clean = isbn.filter { it.isDigit() || it == 'X' || it == 'x' }.uppercase()
        if (clean.length != 10 && clean.length != 13) return@withContext null
        // Failures become null (no suggestion); cancellation is
        // never swallowed as "not found".
        try {
            fetch("https://openlibrary.org/isbn/$clean.json")
                ?.let { parseOpenLibrary(it) }?.let { return@withContext it }
        } catch (e: CancellationException) {
            throw e
        } catch (_: Exception) {
            // fall through to Google Books
        }
        try {
            fetch("https://www.googleapis.com/books/v1/volumes?q=isbn:$clean")
                ?.let { parseGoogleBooks(it) }
        } catch (e: CancellationException) {
            throw e
        } catch (_: Exception) {
            null
        }
    }

    private fun fetch(url: String): String? {
        var current = url
        repeat(MAX_REDIRECTS + 1) {
            if (!isAllowedMetadataUrl(current)) return null
            val request = Request.Builder().url(current)
                .header("Accept", "application/json")
                .header("User-Agent", "AgenticInventory/0.1 (self-hosted inventory client)")
                .build()
            client.newCall(request).execute().use { response ->
                if (response.isRedirect) {
                    val location = response.header("Location") ?: return null
                    // Resolve relative redirects, then re-validate the
                    // absolute target against the allowlist next loop.
                    current = response.request.url.resolve(location)?.toString()
                        ?: return null
                    return@use
                }
                if (!response.isSuccessful) return null
                val body = response.body ?: return null
                if (body.contentLength() > MAX_JSON_BYTES) return null
                val bytes = body.byteStream().use { it.readNBytesCompat(MAX_JSON_BYTES + 1) }
                if (bytes.size > MAX_JSON_BYTES) return null
                return String(bytes, Charsets.UTF_8)
            }
        }
        return null
    }

    /**
     * Download a cover image suggested by a lookup. The URL comes from a
     * third-party response, so it is treated as untrusted: https only,
     * host allowlist (no file://, no LAN/metadata addresses), redirects
     * re-validated per hop, timeouts, a hard size cap, and the bytes
     * must actually sniff as an image type the server accepts.
     * Returns (bytes, mime) or null.
     */
    suspend fun downloadCover(url: String): Pair<ByteArray, String>? =
        withContext(Dispatchers.IO) {
            var current = url
            var result: Pair<ByteArray, String>? = null
            var hops = 0
            while (result == null && hops <= MAX_REDIRECTS) {
                hops++
                if (!isAllowedCoverUrl(current)) return@withContext null
                val request = Request.Builder().url(current)
                    .header("Accept", "image/jpeg,image/png,image/webp,image/gif")
                    .header(
                        "User-Agent",
                        "AgenticInventory/0.1 (self-hosted inventory client)",
                    )
                    .build()
                val next = try {
                    client.newCall(request).execute().use { response ->
                        when {
                            response.isRedirect ->
                                response.header("Location")?.let { location ->
                                    response.request.url.resolve(location)?.toString()
                                }
                            !response.isSuccessful -> null
                            else -> {
                                val body = response.body ?: return@use null
                                val declared = body.contentType()?.let {
                                    "${it.type}/${it.subtype}"
                                }
                                if (declared != null && declared !in ALLOWED_COVER_MIMES) {
                                    return@use null
                                }
                                if (body.contentLength() > MAX_COVER_BYTES) {
                                    return@use null
                                }
                                val bytes = body.byteStream().use {
                                    it.readNBytesCompat(MAX_COVER_BYTES + 1)
                                }
                                if (bytes.size > MAX_COVER_BYTES || bytes.isEmpty()) {
                                    return@use null
                                }
                                // Trust the bytes, not the header.
                                val sniffed = PhotoSniff.mimeOf(bytes)
                                if (sniffed == null || sniffed !in ALLOWED_COVER_MIMES) {
                                    return@use null
                                }
                                result = bytes to sniffed
                                null
                            }
                        }
                    }
                } catch (e: CancellationException) {
                    throw e
                } catch (_: Exception) {
                    null
                }
                if (result == null) {
                    current = next ?: return@withContext null
                }
            }
            result
        }

    companion object {
        private val sharedClient: OkHttpClient =
            SharedHttpClient.newBuilder()
                .connectTimeout(8, TimeUnit.SECONDS)
                .readTimeout(8, TimeUnit.SECONDS)
                .callTimeout(20, TimeUnit.SECONDS)
                // Redirects are followed manually (see fetch) so
                // every hop can be checked against the host
                // allowlist; OkHttp's automatic following would
                // happily chase a redirect to a LAN address.
                .followRedirects(false)
                .followSslRedirects(false)
                // Belt and braces: no cleartext at all here.
                .addNetworkInterceptor(guardedNetworkInterceptor { null })
                .build()

        /** Open Library /isbn/{isbn}.json shape. Pure; unit-tested. */
        fun parseOpenLibrary(json: String): BookMetadata? {
            val root = runCatching {
                ApiJson.parseToJsonElement(json).jsonObject
            }.getOrNull() ?: return null
            val title = root.str("title") ?: return null
            val subtitle = root.str("subtitle")
            val authors = (root["authors"] as? JsonArray)
                ?.mapNotNull { (it as? JsonObject)?.str("name") }
                // /isbn/ endpoint lists author keys, not names, for many
                // books; names appear when present, keys are not shown.
                ?.filter { !it.startsWith("/authors/") }
                ?.takeIf { it.isNotEmpty() }
                ?.joinToString(", ")
            val publisher = (root["publishers"] as? JsonArray)
                ?.firstNotNullOfOrNull { (it as? JsonPrimitive)?.contentOrNull }
            val year = root.str("publish_date")
                ?.let { Regex("""\d{4}""").find(it)?.value }
            val coverId = (root["covers"] as? JsonArray)
                ?.firstNotNullOfOrNull {
                    (it as? JsonPrimitive)?.contentOrNull?.toLongOrNull()
                }
            return BookMetadata(
                title = if (subtitle.isNullOrBlank()) title else "$title: $subtitle",
                author = authors,
                publisher = publisher,
                year = year,
                coverUrl = coverId?.let {
                    "https://covers.openlibrary.org/b/id/$it-L.jpg"
                },
                source = "Open Library",
            )
        }

        /** Google Books volumes shape. Pure; unit-tested. */
        fun parseGoogleBooks(json: String): BookMetadata? {
            val root = runCatching {
                ApiJson.parseToJsonElement(json).jsonObject
            }.getOrNull() ?: return null
            val info = ((root["items"] as? JsonArray)?.firstOrNull() as? JsonObject)
                ?.get("volumeInfo") as? JsonObject ?: return null
            val title = info.str("title") ?: return null
            val subtitle = info.str("subtitle")
            val authors = (info["authors"] as? JsonArray)
                ?.mapNotNull { (it as? JsonPrimitive)?.contentOrNull }
                ?.takeIf { it.isNotEmpty() }
                ?.joinToString(", ")
            // Only an allowlisted https cover is kept; anything else in
            // the third-party payload is dropped, not fetched.
            val cover = (info["imageLinks"] as? JsonObject)?.str("thumbnail")
                ?.replace("http://", "https://")
                ?.takeIf { isAllowedCoverUrl(it) }
            return BookMetadata(
                title = if (subtitle.isNullOrBlank()) title else "$title: $subtitle",
                author = authors,
                publisher = info.str("publisher"),
                year = info.str("publishedDate")
                    ?.let { Regex("""\d{4}""").find(it)?.value },
                coverUrl = cover,
                source = "Google Books",
            )
        }

        private const val MAX_REDIRECTS = 3
        private const val MAX_JSON_BYTES = 1 * 1024 * 1024
        private const val MAX_COVER_BYTES = 10 * 1024 * 1024

        private val ALLOWED_COVER_MIMES = setOf(
            "image/jpeg", "image/png", "image/gif", "image/webp",
        )

        /** Hosts whose metadata JSON we will fetch. */
        private val METADATA_HOSTS = setOf("openlibrary.org", "www.googleapis.com")

        /** Hosts whose cover images we will fetch. */
        private val COVER_HOSTS = setOf(
            "covers.openlibrary.org", "books.google.com", "books.googleapis.com",
        )

        private fun isAllowedHttps(url: String, hosts: Set<String>): Boolean {
            val parsed = url.toHttpUrlOrNull() ?: return false
            return parsed.scheme == "https" &&
                parsed.host in hosts &&
                parsed.username.isEmpty() && parsed.password.isEmpty()
        }

        fun isAllowedMetadataUrl(url: String): Boolean =
            isAllowedHttps(url, METADATA_HOSTS)

        fun isAllowedCoverUrl(url: String): Boolean =
            isAllowedHttps(url, COVER_HOSTS)

        private fun JsonObject.str(key: String): String? =
            (this[key] as? JsonPrimitive)?.contentOrNull?.takeIf { it.isNotBlank() }
    }
}

/** Read at most [limit] bytes (readNBytes needs API 33; minSdk is 26). */
private fun java.io.InputStream.readNBytesCompat(limit: Int): ByteArray {
    val out = java.io.ByteArrayOutputStream()
    val buffer = ByteArray(64 * 1024)
    var total = 0
    while (total < limit) {
        val read = read(buffer, 0, minOf(buffer.size, limit - total))
        if (read < 0) break
        out.write(buffer, 0, read)
        total += read
    }
    return out.toByteArray()
}

package com.agentic.inventory.data.metadata

import com.agentic.inventory.data.dto.ApiJson
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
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
    private val client: OkHttpClient = OkHttpClient.Builder()
        .connectTimeout(8, TimeUnit.SECONDS)
        .readTimeout(8, TimeUnit.SECONDS)
        .build(),
) {
    suspend fun lookup(isbn: String): BookMetadata? = withContext(Dispatchers.IO) {
        val clean = isbn.filter { it.isDigit() || it == 'X' || it == 'x' }.uppercase()
        if (clean.length != 10 && clean.length != 13) return@withContext null
        runCatching { fetch("https://openlibrary.org/isbn/$clean.json") }
            .getOrNull()?.let { parseOpenLibrary(it) }?.let { return@withContext it }
        runCatching {
            fetch("https://www.googleapis.com/books/v1/volumes?q=isbn:$clean")
        }.getOrNull()?.let { parseGoogleBooks(it) }
    }

    private fun fetch(url: String): String? {
        val request = Request.Builder().url(url)
            .header("Accept", "application/json")
            .header("User-Agent", "AgenticInventory/0.1 (self-hosted inventory client)")
            .build()
        client.newCall(request).execute().use { response ->
            if (!response.isSuccessful) return null
            return response.body?.string()
        }
    }

    companion object {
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
            val cover = (info["imageLinks"] as? JsonObject)?.str("thumbnail")
                ?.replace("http://", "https://")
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

        private fun JsonObject.str(key: String): String? =
            (this[key] as? JsonPrimitive)?.contentOrNull?.takeIf { it.isNotBlank() }
    }
}

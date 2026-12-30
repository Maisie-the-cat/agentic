// SPDX-License-Identifier: GPL-3.0-only
package com.agentic.inventory.data.importers

import com.agentic.inventory.data.api.SharedHttpClient
import com.agentic.inventory.data.api.guardedNetworkInterceptor
import com.agentic.inventory.data.dto.ApiJson
import com.agentic.inventory.util.PhotoSniff
import java.net.URLEncoder
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonObject
import okhttp3.FormBody
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.OkHttpClient
import okhttp3.Request

/** One item offered by an external source, before it becomes an inventory item. */
data class ImportCandidate(
    val source: String,
    val externalId: String,
    val title: String,
    val creator: String? = null,
    val category: String,
    val format: String? = null,
    val platform: String? = null,
    val notes: String? = null,
    val rating: Int? = null,
    val isbn: String? = null,
    val barcode: String? = null,
    val tags: List<String> = emptyList(),
    val coverUrl: String? = null,
) {
    /** Stable de-duplication tag stored on the imported item. */
    val dedupeTag: String get() = "$source:$externalId"
}

data class ImportResult(
    val created: Int,
    val skipped: Int,
    val failed: Int,
    val covers: Int,
)

/**
 * Parsers and API clients for library importers.
 *
 * Privacy: credentials are supplied by the user, stored by
 * SettingsRepository encrypted with the Android Keystore, and sent
 * only to the service they belong to. They are never sent to the
 * agentic server. Steam's password is never seen: sign-in is Steam
 * OpenID in the browser, which returns only the SteamID64.
 *
 * Goodreads has no API for new developers (keys stopped in
 * December 2020), so Goodreads import reads the official library
 * CSV export instead of scraping.
 */
object ImportParsers {

    // ---------- CSV ----------

    /**
     * Bounds for a user-picked CSV. The file is read whole (see
     * SettingsScreen.readCsv, which caps the bytes and reads off
     * the UI thread); these caps stop a huge or pathological file
     * (millions of rows, one giant field, thousands of columns)
     * from turning into unbounded memory/CPU in the parser or an
     * unbounded import run. Exceeding one is an error the user
     * sees, never a silent truncation.
     */
    const val MAX_CSV_CHARS = 16 * 1024 * 1024
    const val MAX_CSV_ROWS = 20_000
    const val MAX_CSV_COLUMNS = 64
    const val MAX_CSV_FIELD_CHARS = 16 * 1024
    const val MAX_CSV_TAGS = 50

    /**
     * RFC 4180 CSV: quoted fields, embedded commas/newlines, ""
     * escapes. A quote is only special at the start of a field
     * (a stray quote inside an unquoted field, e.g. a title with
     * an inch mark, is literal text, not a mode toggle that
     * swallows the rest of the row), and an unterminated quoted
     * field is an error rather than silently merging every
     * following row into one field.
     */
    fun parseCsv(text: String): List<List<String>> {
        require(text.length <= MAX_CSV_CHARS) {
            "That CSV is over the ${MAX_CSV_CHARS / (1024 * 1024)} MiB " +
                "import limit. Split it and import in parts."
        }
        val rows = mutableListOf<List<String>>()
        var row = mutableListOf<String>()
        val field = StringBuilder()
        var quoted = false
        var fieldStarted = false
        var i = 0
        val input = text.removePrefix("\uFEFF")
        fun endField() {
            row.add(field.toString()); field.clear(); fieldStarted = false
        }
        fun endRow() {
            endField()
            checkRow(row)
            if (row.any { it.isNotBlank() }) {
                rows.add(row)
                require(rows.size <= MAX_CSV_ROWS) {
                    "That CSV has over $MAX_CSV_ROWS rows. " +
                        "Split it and import in parts."
                }
            }
            row = mutableListOf()
        }
        while (i < input.length) {
            val c = input[i]
            when {
                quoted && c == '"' &&
                    i + 1 < input.length && input[i + 1] == '"' -> {
                    appendField(field, '"'); i++
                }
                quoted && c == '"' -> quoted = false
                !quoted && c == '"' && !fieldStarted && field.isEmpty() -> {
                    quoted = true; fieldStarted = true
                }
                !quoted && c == ',' -> endField()
                !quoted && (c == '\n' || c == '\r') -> {
                    if (c == '\r' && i + 1 < input.length &&
                        input[i + 1] == '\n'
                    ) i++
                    endRow()
                }
                else -> { appendField(field, c); fieldStarted = true }
            }
            i++
        }
        require(!quoted) {
            "That CSV has an unterminated quoted field; it does not " +
                "look like a complete library export."
        }
        if (field.isNotEmpty() || row.isNotEmpty()) endRow()
        return rows
    }

    private fun appendField(field: StringBuilder, c: Char) {
        require(field.length < MAX_CSV_FIELD_CHARS) {
            "That CSV has a field over $MAX_CSV_FIELD_CHARS characters; " +
                "it does not look like a library export."
        }
        field.append(c)
    }

    private fun checkRow(row: List<String>) {
        require(row.size <= MAX_CSV_COLUMNS) {
            "That CSV has over $MAX_CSV_COLUMNS columns; it does not " +
                "look like a library export."
        }
    }

    private fun rowsAsMaps(text: String): List<Map<String, String>> {
        val rows = parseCsv(text)
        if (rows.size < 2) return emptyList()
        val header = rows.first().map { it.trim().lowercase() }
        return rows.drop(1).map { row ->
            // Extra non-blank cells beyond the header mean the file
            // does not match its header; dropping them silently
            // would lose data without telling the user.
            require(
                row.size <= header.size ||
                    row.drop(header.size).all { it.isBlank() }
            ) {
                "That CSV has rows with more fields than its header; " +
                    "it does not look like a library export."
            }
            // Duplicate header names: first column wins, rather
            // than a later duplicate silently overwriting it.
            val map = LinkedHashMap<String, String>()
            header.forEachIndexed { index, name ->
                if (name.isNotEmpty() && name !in map) {
                    map[name] = row.getOrNull(index)?.trim() ?: ""
                }
            }
            map
        }
    }

    private fun cleanIsbn(raw: String?): String? =
        raw?.replace(Regex("[^0-9Xx]"), "")?.uppercase()
            // Checksum-valid only: a mistyped ISBN imported as-is
            // would poison duplicate detection and lookups.
            ?.takeIf {
                (it.length == 10 || it.length == 13) &&
                    com.agentic.inventory.util.Barcode.isValidIsbn(it)
            }

    /** Goodreads official library export (goodreads_library_export.csv). */
    fun parseGoodreadsCsv(text: String): List<ImportCandidate> =
        rowsAsMaps(text).mapNotNull { row ->
            val title = row["title"]?.takeIf { it.isNotBlank() } ?: return@mapNotNull null
            val isbn = cleanIsbn(row["isbn13"]) ?: cleanIsbn(row["isbn"])
            val bookId = row["book id"]?.takeIf { it.isNotBlank() }
            val shelf = row["exclusive shelf"]?.takeIf { it.isNotBlank() }
            // "to-read" is a wishlist, not ownership: importing it
            // would invent owned books.
            if (shelf.equals("to-read", ignoreCase = true)) {
                return@mapNotNull null
            }
            val year = row["year published"]?.takeIf { it.isNotBlank() }
                ?: row["original publication year"]?.takeIf { it.isNotBlank() }
            val notes = listOfNotNull(
                shelf?.let { "Goodreads shelf: $it" },
                year?.let { "Published $it" },
                row["publisher"]?.takeIf { it.isNotBlank() }?.let { "Publisher: $it" },
                row["my review"]?.takeIf { it.isNotBlank() },
            ).joinToString("\n").takeIf { it.isNotBlank() }
            ImportCandidate(
                source = "goodreads",
                externalId = bookId ?: isbn ?: title.lowercase(),
                title = title,
                creator = listOfNotNull(
                    row["author"]?.takeIf { it.isNotBlank() },
                    row["additional authors"]?.takeIf { it.isNotBlank() },
                ).joinToString(", ").takeIf { it.isNotBlank() },
                category = "Books",
                format = row["binding"]?.takeIf { it.isNotBlank() } ?: "Book",
                notes = notes,
                rating = row["my rating"]?.toIntOrNull()?.takeIf { it in 1..5 },
                isbn = isbn,
                tags = listOfNotNull("goodreads", shelf),
            )
        }

    /**
     * Generic CSV: a title column is required; creator/author,
     * category, format, platform, notes, rating, isbn, barcode and
     * tags (semicolon-separated) are recognised when present.
     */
    fun parseGenericCsv(text: String): List<ImportCandidate> =
        rowsAsMaps(text).mapNotNull { row ->
            val title = (row["title"] ?: row["name"])?.takeIf { it.isNotBlank() }
                ?: return@mapNotNull null
            val isbn = cleanIsbn(row["isbn"])
            val barcode = row["barcode"]?.takeIf { it.isNotBlank() }
            ImportCandidate(
                source = "csv",
                externalId = row["id"]?.takeIf { it.isNotBlank() }
                    ?: isbn ?: barcode ?: title.lowercase(),
                title = title,
                creator = (row["creator"] ?: row["author"] ?: row["artist"])
                    ?.takeIf { it.isNotBlank() },
                category = row["category"]?.takeIf { it.isNotBlank() } ?: "Other",
                format = row["format"]?.takeIf { it.isNotBlank() },
                platform = row["platform"]?.takeIf { it.isNotBlank() },
                notes = row["notes"]?.takeIf { it.isNotBlank() },
                rating = row["rating"]?.toIntOrNull()?.takeIf { it in 1..5 },
                isbn = isbn,
                barcode = barcode,
                tags = row["tags"]?.split(';')?.map { it.trim() }
                    ?.filter { it.isNotEmpty() }
                    ?.distinctBy { it.lowercase() }
                    ?.take(MAX_CSV_TAGS) ?: emptyList(),
            )
        }

    // ---------- Steam ----------

    /** IPlayerService/GetOwnedGames response. */
    fun parseSteamOwnedGames(json: String): List<ImportCandidate> {
        val root = runCatching { ApiJson.parseToJsonElement(json).jsonObject }
            .getOrNull() ?: return emptyList()
        val games = ((root["response"] as? JsonObject)?.get("games") as? JsonArray)
            ?: return emptyList()
        return games.mapNotNull { element ->
            val game = element as? JsonObject ?: return@mapNotNull null
            val appId = game.long("appid") ?: return@mapNotNull null
            val title = game.str("name") ?: return@mapNotNull null
            val minutes = game.long("playtime_forever") ?: 0
            ImportCandidate(
                source = "steam",
                externalId = appId.toString(),
                title = title,
                category = "Games",
                format = "Digital",
                platform = "Steam",
                notes = "Steam app $appId. Playtime: ${minutes / 60}h ${minutes % 60}m.",
                tags = listOf("steam"),
                coverUrl = "https://cdn.cloudflare.steamstatic.com/steam/apps/$appId/library_600x900.jpg",
            )
        }
    }

    /** Steam OpenID sign-in URL; Steam returns to the app deep link. */
    fun steamOpenIdUrl(nonce: String): String {
        require(nonce.matches(Regex("[0-9a-f]{64}"))) { "invalid Steam auth nonce" }
        val returnTo = "agentic://steam-auth?state=$nonce"
        fun enc(value: String) = URLEncoder.encode(value, "UTF-8")
        // OpenID 2.0 namespace identifiers. These are protocol
        // constants compared as strings, never fetched; the actual
        // sign-in and verification requests are HTTPS.
        val ns = "http" + "://specs.openid.net/auth/2.0"
        val select = "$ns/identifier_select"
        return "https://steamcommunity.com/openid/login" +
            "?openid.ns=${enc(ns)}" +
            "&openid.mode=checkid_setup" +
            "&openid.return_to=${enc(returnTo)}" +
            "&openid.realm=${enc(returnTo)}" +
            "&openid.identity=${enc(select)}" +
            "&openid.claimed_id=${enc(select)}"
    }

    /** SteamID64 from a verified OpenID claimed_id, or null. */
    fun steamIdFromClaimedId(claimedId: String?): String? =
        claimedId?.let { Regex("""^https://steamcommunity\.com/openid/id/(\d{17})$""").find(it) }
            ?.groupValues?.get(1)

    // ---------- Discogs ----------

    /** One page of /users/{username}/collection/folders/0/releases. */
    fun parseDiscogsCollection(json: String): List<ImportCandidate> {
        val root = runCatching { ApiJson.parseToJsonElement(json).jsonObject }
            .getOrNull() ?: return emptyList()
        val releases = root["releases"] as? JsonArray ?: return emptyList()
        return releases.mapNotNull { element ->
            val entry = element as? JsonObject ?: return@mapNotNull null
            val basic = entry["basic_information"] as? JsonObject ?: return@mapNotNull null
            val id = basic.long("id") ?: return@mapNotNull null
            val title = basic.str("title") ?: return@mapNotNull null
            val artists = (basic["artists"] as? JsonArray)
                ?.mapNotNull { (it as? JsonObject)?.str("name") }
                ?.joinToString(", ")?.takeIf { it.isNotBlank() }
            val formats = (basic["formats"] as? JsonArray)
                ?.mapNotNull { (it as? JsonObject)?.str("name") }
                ?.joinToString(", ")?.takeIf { it.isNotBlank() }
            val year = basic.long("year")?.takeIf { it > 0 }
            ImportCandidate(
                source = "discogs",
                externalId = "${entry.long("instance_id") ?: id}",
                title = title,
                creator = artists,
                category = "Music",
                format = formats,
                notes = listOfNotNull(
                    year?.let { "Released $it" },
                    "Discogs release $id",
                ).joinToString("\n"),
                rating = entry.long("rating")?.toInt()?.takeIf { it in 1..5 },
                barcode = (basic["identifiers"] as? JsonArray)
                    ?.mapNotNull { it as? JsonObject }
                    ?.firstOrNull { it.str("type")?.equals("Barcode", true) == true }
                    ?.str("value")?.filter { it.isDigit() }?.takeIf { it.isNotBlank() },
                tags = listOf("discogs"),
                coverUrl = basic.str("cover_image")?.takeIf { it.startsWith("https://") },
            )
        }
    }

    fun discogsNextPage(json: String): String? {
        val root = runCatching { ApiJson.parseToJsonElement(json).jsonObject }
            .getOrNull() ?: return null
        return ((root["pagination"] as? JsonObject)?.get("urls") as? JsonObject)
            ?.str("next")
    }

    // ---------- Trakt ----------

    /** /users/{id}/collection/movies or /shows (public collections). */
    fun parseTraktCollection(json: String, shows: Boolean): List<ImportCandidate> {
        val root = runCatching { ApiJson.parseToJsonElement(json) }.getOrNull()
            as? JsonArray ?: return emptyList()
        val key = if (shows) "show" else "movie"
        return root.mapNotNull { element ->
            val entry = element as? JsonObject ?: return@mapNotNull null
            val media = entry[key] as? JsonObject ?: return@mapNotNull null
            val title = media.str("title") ?: return@mapNotNull null
            val ids = media["ids"] as? JsonObject
            val traktId = ids?.long("trakt") ?: return@mapNotNull null
            val year = media.long("year")
            ImportCandidate(
                source = "trakt",
                externalId = "$key:$traktId",
                title = title,
                category = "DVDs",
                format = if (shows) "TV" else "Film",
                platform = "Trakt",
                notes = listOfNotNull(
                    year?.let { "Released $it" },
                    ids.str("imdb")?.let { "IMDb $it" },
                ).joinToString("\n").takeIf { it.isNotBlank() },
                tags = listOf("trakt", if (shows) "tv" else "film"),
            )
        }
    }

    private fun JsonObject.str(key: String): String? =
        (this[key] as? JsonPrimitive)?.contentOrNull?.takeIf { it.isNotBlank() }

    private fun JsonObject.long(key: String): Long? =
        (this[key] as? JsonPrimitive)?.contentOrNull?.toLongOrNull()
}

/** HTTPS clients for the importers, host-allowlisted like ISBN lookup. */
class ImporterHttp(
    private val client: OkHttpClient = sharedClient,
) {
    suspend fun steamOwnedGames(apiKey: String, steamId: String): List<ImportCandidate> {
        val url = "https://api.steampowered.com/IPlayerService/GetOwnedGames/v1/" +
            "?key=${URLEncoder.encode(apiKey, "UTF-8")}" +
            "&steamid=${URLEncoder.encode(steamId, "UTF-8")}" +
            "&include_appinfo=true&include_played_free_games=true&format=json"
        val body = get(url, emptyMap())
            ?: throw IllegalStateException(
                "Steam did not return your library. Check the API key, " +
                    "and that your profile and game details are visible."
            )
        return ImportParsers.parseSteamOwnedGames(body)
    }

    /** Verify an OpenID callback with Steam; returns the SteamID64. */
    suspend fun verifySteamOpenId(params: Map<String, String>): String? =
        withContext(Dispatchers.IO) {
            if (params["openid.mode"] != "id_res") return@withContext null
            val state = params["state"] ?: return@withContext null
            if (params["openid.return_to"] != "agentic://steam-auth?state=$state") {
                return@withContext null
            }
            val form = FormBody.Builder().apply {
                params.forEach { (k, v) ->
                    if (k.startsWith("openid.") && k != "openid.mode") add(k, v)
                }
                add("openid.mode", "check_authentication")
            }.build()
            val request = Request.Builder()
                .url("https://steamcommunity.com/openid/login")
                .post(form)
                .header("User-Agent", USER_AGENT)
                .build()
            val text = try {
                client.newCall(request).execute().use { response ->
                    if (!response.isSuccessful) null
                    else response.body?.string()?.take(4096)
                }
            } catch (e: CancellationException) {
                throw e
            } catch (_: Exception) {
                null
            } ?: return@withContext null
            if (!text.contains("is_valid:true")) return@withContext null
            ImportParsers.steamIdFromClaimedId(params["openid.claimed_id"])
        }

    suspend fun discogsCollection(token: String, username: String): List<ImportCandidate> {
        val all = mutableListOf<ImportCandidate>()
        var url: String? = "https://api.discogs.com/users/" +
            "${URLEncoder.encode(username, "UTF-8")}/collection/folders/0/releases" +
            "?per_page=100&page=1"
        var pages = 0
        while (url != null && pages < MAX_PAGES) {
            val body = get(url, mapOf("Authorization" to "Discogs token=$token"))
                ?: throw IllegalStateException(
                    "Discogs did not return your collection. Check the username and token."
                )
            all += ImportParsers.parseDiscogsCollection(body)
            url = ImportParsers.discogsNextPage(body)
                ?.takeIf { isAllowed(it, setOf("api.discogs.com")) }
            pages++
        }
        if (url != null) {
            throw IllegalStateException(
                "Your Discogs collection is larger than this import " +
                    "can fetch safely, so nothing was imported rather " +
                    "than silently importing only part of it."
            )
        }
        return all
    }

    suspend fun traktCollection(clientId: String, username: String): List<ImportCandidate> {
        val headers = mapOf(
            "trakt-api-version" to "2",
            "trakt-api-key" to clientId,
        )
        val user = URLEncoder.encode(username, "UTF-8")
        // Trakt paginates (default page size is small); walk pages
        // until a short page, and fail rather than truncate silently.
        suspend fun collection(kind: String, shows: Boolean): List<ImportCandidate> {
            val all = mutableListOf<ImportCandidate>()
            var page = 1
            while (page <= MAX_PAGES) {
                val body = get(
                    "https://api.trakt.tv/users/$user/collection/$kind" +
                        "?page=$page&limit=100",
                    headers,
                ) ?: throw IllegalStateException(
                    "Trakt did not return that collection. Check the " +
                        "username and client ID, and that the " +
                        "collection is public."
                )
                val parsed = ImportParsers.parseTraktCollection(body, shows)
                all += parsed
                if (parsed.size < 100) return all
                page++
            }
            throw IllegalStateException(
                "Your Trakt $kind collection is larger than this " +
                    "import can fetch safely, so nothing was imported " +
                    "rather than silently importing only part of it."
            )
        }
        return collection("movies", shows = false) +
            collection("shows", shows = true)
    }

    /** Cover bytes from an allowlisted CDN, sniffed as an accepted image. */
    suspend fun downloadCover(url: String): Pair<ByteArray, String>? =
        withContext(Dispatchers.IO) {
            if (!isAllowed(url, COVER_HOSTS)) return@withContext null
            val request = Request.Builder().url(url)
                .header("User-Agent", USER_AGENT).build()
            try {
                client.newCall(request).execute().use { response ->
                    if (!response.isSuccessful) return@use null
                    val body = response.body ?: return@use null
                    if (body.contentLength() > MAX_COVER_BYTES) return@use null
                    val bytes = body.byteStream().use { it.readBounded(MAX_COVER_BYTES + 1) }
                    if (bytes.isEmpty() || bytes.size > MAX_COVER_BYTES) return@use null
                    val mime = PhotoSniff.mimeOf(bytes) ?: return@use null
                    if (mime !in ALLOWED_MIMES) null else bytes to mime
                }
            } catch (e: CancellationException) {
                throw e
            } catch (_: Exception) {
                null
            }
        }

    private suspend fun get(url: String, headers: Map<String, String>): String? =
        withContext(Dispatchers.IO) {
            if (!isAllowed(url, API_HOSTS)) return@withContext null
            val request = Request.Builder().url(url)
                .header("Accept", "application/json")
                .header("User-Agent", USER_AGENT)
                .apply { headers.forEach { (k, v) -> header(k, v) } }
                .build()
            try {
                client.newCall(request).execute().use { response ->
                    if (!response.isSuccessful) return@use null
                    val body = response.body ?: return@use null
                    if (body.contentLength() > MAX_JSON_BYTES) return@use null
                    val bytes = body.byteStream().use { it.readBounded(MAX_JSON_BYTES + 1) }
                    if (bytes.size > MAX_JSON_BYTES) null
                    else String(bytes, Charsets.UTF_8)
                }
            } catch (e: CancellationException) {
                throw e
            } catch (_: Exception) {
                null
            }
        }

    companion object {
        private const val USER_AGENT = "AgenticInventory/0.1 (self-hosted inventory client)"
        private const val MAX_JSON_BYTES = 16 * 1024 * 1024
        private const val MAX_COVER_BYTES = 10 * 1024 * 1024
        private const val MAX_PAGES = 50
        private val API_HOSTS = setOf(
            "api.steampowered.com", "api.discogs.com", "api.trakt.tv",
        )
        private val COVER_HOSTS = setOf(
            "cdn.cloudflare.steamstatic.com", "cdn.akamai.steamstatic.com",
            "i.discogs.com",
        )
        private val ALLOWED_MIMES = setOf(
            "image/jpeg", "image/png", "image/gif", "image/webp",
        )

        fun isAllowed(url: String, hosts: Set<String>): Boolean {
            val parsed = url.toHttpUrlOrNull() ?: return false
            return parsed.scheme == "https" && parsed.host in hosts &&
                parsed.username.isEmpty() && parsed.password.isEmpty()
        }

        private val sharedClient: OkHttpClient = SharedHttpClient.newBuilder()
            .connectTimeout(10, TimeUnit.SECONDS)
            .readTimeout(20, TimeUnit.SECONDS)
            .callTimeout(60, TimeUnit.SECONDS)
            .followRedirects(false)
            .followSslRedirects(false)
            .addNetworkInterceptor(guardedNetworkInterceptor { null })
            .build()
    }
}

/** Read at most [limit] bytes (readNBytes needs API 33; minSdk is 26). */
private fun java.io.InputStream.readBounded(limit: Int): ByteArray {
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

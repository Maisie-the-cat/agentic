package com.agentic.inventory

import com.agentic.inventory.data.api.ApiProvider
import com.agentic.inventory.data.api.ServerSettings
import com.agentic.inventory.data.api.guardedNetworkInterceptor
import com.agentic.inventory.data.api.tagOrigin
import com.agentic.inventory.data.dto.LocationDto
import com.agentic.inventory.util.GifMetadata
import com.agentic.inventory.util.PhotoProcessing
import com.agentic.inventory.viewmodels.ActionQueue
import com.agentic.inventory.viewmodels.ManageViewModel
import java.io.IOException
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runTest
import okhttp3.Interceptor
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class RedirectOriginTest {

    /** Run one hop of the guard and return the request it proceeded with. */
    private fun hop(
        original: String,
        redirected: String,
        allowedHttp: String? = null,
    ): Request {
        val interceptor = guardedNetworkInterceptor { allowedHttp }
        val request = Request.Builder().url(redirected)
            .header("Authorization", "Bearer secret")
            .tagOrigin(Request.Builder().url(original).build().url)
            .build()
        var proceeded: Request? = null
        val chain = object : Interceptor.Chain {
            override fun request(): Request = request
            override fun proceed(request: Request): Response {
                proceeded = request
                return Response.Builder()
                    .request(request)
                    .protocol(Protocol.HTTP_1_1)
                    .code(200)
                    .message("OK")
                    .body("".toResponseBody("text/plain".toMediaType()))
                    .build()
            }
            override fun connection() = null
            override fun call(): okhttp3.Call =
                throw UnsupportedOperationException()
            override fun connectTimeoutMillis() = 0
            override fun withConnectTimeout(timeout: Int, unit: java.util.concurrent.TimeUnit) = this
            override fun readTimeoutMillis() = 0
            override fun withReadTimeout(timeout: Int, unit: java.util.concurrent.TimeUnit) = this
            override fun writeTimeoutMillis() = 0
            override fun withWriteTimeout(timeout: Int, unit: java.util.concurrent.TimeUnit) = this
        }
        interceptor.intercept(chain)
        return proceeded!!
    }

    @Test
    fun `token stripped on same-host different-port redirect`() {
        val host = testIp(192, 168, 1, 10)
        // https -> https, same host, different port: another service.
        assertNull(
            hop("https://$host:8471/api/v1/items", "https://$host:9999/x")
                .header("Authorization")
        )
        // http -> http different port (allowed origin is the target,
        // so cleartext passes; the token must still be stripped).
        assertNull(
            hop(
                "http://$host:8471/api/v1/items",
                "http://$host:9999/x",
                allowedHttp = "http://$host:9999",
            ).header("Authorization")
        )
        // Scheme change same host/port numbers differ by default.
        assertNull(
            hop("https://example.com/api/v1/items", "https://example.com:8443/x")
                .header("Authorization")
        )
    }

    @Test
    fun `token kept on same-origin redirect`() {
        val host = testIp(192, 168, 1, 10)
        assertEquals(
            "Bearer secret",
            hop(
                "http://$host:8471/api/v1/items",
                "http://$host:8471/api/v1/items/",
                allowedHttp = "http://$host:8471",
            ).header("Authorization"),
        )
    }

    @Test
    fun `photo auth never attaches to another port`() {
        val host = testIp(192, 168, 1, 10)
        val provider = ApiProvider { ServerSettings("https://$host:8471", "t") }
        provider.apiFor(ServerSettings("https://$host:8471", "t"))
        assertEquals(
            "Bearer t",
            provider.photoAuthHeader("https://$host:8471/api/v1/photos/1"),
        )
        assertNull(provider.photoAuthHeader("https://$host:9999/api/v1/photos/1"))
        assertNull(provider.photoAuthHeader("http://$host:8471/api/v1/photos/1"))
    }
}

class PhotoFixesTest {

    @Test
    fun `sample size bounds decoded dimension`() {
        assertEquals(1, PhotoProcessing.sampleSizeFor(4096, 100, 4096))
        assertEquals(2, PhotoProcessing.sampleSizeFor(8192, 100, 4096))
        // The old condition decoded this at sample 2 (~8000px).
        assertEquals(4, PhotoProcessing.sampleSizeFor(16000, 100, 4096))
        assertEquals(4, PhotoProcessing.sampleSizeFor(100, 16000, 4096))
    }

    @Test
    fun `gif metadata extensions stripped frames and loop kept`() {
        fun subBlocks(data: ByteArray): ByteArray =
            byteArrayOf(data.size.toByte()) + data + byteArrayOf(0)
        val header = "GIF89a".toByteArray() +
            byteArrayOf(1, 0, 1, 0, 0, 0, 0) // LSD, no global table
        val comment = byteArrayOf(0x21, 0xFE.toByte()) +
            subBlocks("secret location".toByteArray())
        val xmp = byteArrayOf(0x21, 0xFF.toByte(), 11) +
            "XMP DataXMP".toByteArray() + subBlocks("<x:xmpmeta/>".toByteArray())
        val loop = byteArrayOf(0x21, 0xFF.toByte(), 11) +
            "NETSCAPE2.0".toByteArray() +
            subBlocks(byteArrayOf(1, 0, 0))
        val gce = byteArrayOf(0x21, 0xF9.toByte()) +
            subBlocks(byteArrayOf(0, 10, 0, 0))
        val image = byteArrayOf(0x2C, 0, 0, 0, 0, 1, 0, 1, 0, 0, 2) +
            subBlocks(byteArrayOf(0x44, 0x01))
        val trailer = byteArrayOf(0x3B)
        val gif = header + comment + xmp + loop + gce + image + trailer

        val stripped = GifMetadata.strip(gif)!!
        val text = String(stripped, Charsets.ISO_8859_1)
        assertFalse(text.contains("secret location"))
        assertFalse(text.contains("xmpmeta"))
        assertTrue(text.contains("NETSCAPE2.0"))
        assertEquals(
            (header + loop + gce + image + trailer).toList(),
            stripped.toList(),
        )
        assertNull(GifMetadata.strip("GIF89a".toByteArray()))
        assertNull(GifMetadata.strip(gif.copyOf(gif.size - 3)))
    }
}

class MiscFixesTest {

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test
    fun `action queue reports escaping failures instead of crashing`() = runTest {
        val errors = mutableListOf<Throwable>()
        val queue = ActionQueue(this) { errors += it }
        val order = mutableListOf<Int>()
        queue.enqueue { throw IOException("boom") }
        queue.enqueue { order += 2 }
        advanceUntilIdle()
        assertEquals(1, errors.size)
        assertEquals(listOf(2), order)
        assertFalse(queue.busy.value)
    }

    @Test
    fun `location paths and descendants`() {
        val locations = listOf(
            LocationDto(1, "House"),
            LocationDto(2, "Living room", parentId = 1),
            LocationDto(3, "Shelf A", parentId = 2),
            LocationDto(4, "Garage"),
        )
        val paths = ManageViewModel.locationPaths(locations)
        assertEquals("House / Living room / Shelf A", paths[3])
        assertEquals("Garage", paths[4])
        assertEquals(setOf(2L, 3L), ManageViewModel.descendantIds(1, locations))
        // Cycle in server data terminates.
        val cyclic = listOf(
            LocationDto(1, "A", parentId = 2),
            LocationDto(2, "B", parentId = 1),
        )
        assertEquals(2, ManageViewModel.locationPaths(cyclic).size)
    }
}

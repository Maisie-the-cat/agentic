package com.agentic.inventory

import com.agentic.inventory.data.api.ApiProvider
import com.agentic.inventory.data.api.ServerSettings
import com.agentic.inventory.data.api.normaliseBaseUrl
import com.agentic.inventory.data.api.photoUrl
import com.agentic.inventory.util.PhotoProcessing
import com.agentic.inventory.util.PhotoSniff
import com.agentic.inventory.viewmodels.ActionQueue
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class PhotoSniffTest {

    private fun bytes(vararg values: Int) =
        ByteArray(values.size) { values[it].toByte() }

    @Test
    fun `sniffs image types by magic bytes`() {
        assertEquals(
            "image/jpeg",
            PhotoSniff.mimeOf(bytes(0xFF, 0xD8, 0xFF, 0xE0) + ByteArray(16)),
        )
        assertEquals(
            "image/png",
            PhotoSniff.mimeOf(bytes(0x89, 0x50, 0x4E, 0x47) + ByteArray(16)),
        )
        assertEquals(
            "image/gif",
            PhotoSniff.mimeOf("GIF89a".toByteArray() + ByteArray(16)),
        )
        assertEquals(
            "image/webp",
            PhotoSniff.mimeOf(
                "RIFF".toByteArray() + ByteArray(4) +
                    "WEBP".toByteArray() + ByteArray(8)
            ),
        )
        assertEquals(
            "image/heic",
            PhotoSniff.mimeOf(
                ByteArray(4) + "ftyp".toByteArray() +
                    "heic".toByteArray() + ByteArray(8)
            ),
        )
        assertNull(PhotoSniff.mimeOf("<html>not an image</html>".toByteArray()))
        assertNull(PhotoSniff.mimeOf(ByteArray(4)))
    }

    @Test
    fun `target dimensions downscale keeping aspect`() {
        assertEquals(2048 to 1024, PhotoProcessing.targetDimensions(4000, 2000, 2048))
        assertEquals(800 to 600, PhotoProcessing.targetDimensions(800, 600, 2048))
        assertEquals(1024 to 2048, PhotoProcessing.targetDimensions(2000, 4000, 2048))
    }
}

class ApiProviderIsolationTest {

    @Test
    fun `testing candidate settings does not pollute live credentials`() {
        val provider = ApiProvider {
            ServerSettings("http://${testIp(192,168,1,10)}:8471", "live-token")
        }
        provider.apiFor(ServerSettings("http://${testIp(192,168,1,10)}:8471", "live-token"))
        assertEquals("live-token", provider.currentToken)
        assertTrue(
            provider.isOwnPhotoUrl("http://${testIp(192,168,1,10)}:8471/api/v1/photos/3")
        )
        assertEquals(
            "Bearer live-token",
            provider.photoAuthHeader("http://${testIp(192,168,1,10)}:8471/api/v1/photos/3"),
        )
        // Token never attaches to another host or path.
        assertNull(provider.photoAuthHeader("http://${testIp(192,168,1,99)}:8471/api/v1/photos/3"))
        assertNull(provider.photoAuthHeader("https://example.com/api/v1/photos/3"))
        assertNull(provider.photoAuthHeader("http://${testIp(192,168,1,10)}:8471/api/v1/items"))

        // Isolated test of a different server/token: live state intact.
        provider.isolatedApiFor(ServerSettings("http://${testIp(10,0,0,5)}:8471", "candidate"))
        assertEquals("live-token", provider.currentToken)
        assertEquals(
            "Bearer live-token",
            provider.photoAuthHeader("http://${testIp(192,168,1,10)}:8471/api/v1/photos/3"),
        )
        assertNull(provider.photoAuthHeader("http://${testIp(10,0,0,5)}:8471/api/v1/photos/3"))

        provider.invalidate()
        assertEquals("", provider.currentToken)
        assertNull(provider.photoAuthHeader("http://${testIp(192,168,1,10)}:8471/api/v1/photos/3"))
    }

    @Test
    fun `base url normalisation and photo urls`() {
        assertEquals(
            "http://${testIp(192,168,1,10)}:8471/api/v1/",
            normaliseBaseUrl("${testIp(192,168,1,10)}:8471"),
        )
        assertEquals(
            "https://example.com/api/v1/",
            normaliseBaseUrl("https://example.com/api/v1"),
        )
        assertNull(normaliseBaseUrl("ftp://example.com"))
        assertNull(normaliseBaseUrl("http://user:pass@example.com"))
        assertNull(normaliseBaseUrl("http://example.com/other/path"))
        assertEquals(
            "http://${testIp(192,168,1,10)}:8471/api/v1/photos/7",
            photoUrl("${testIp(192,168,1,10)}:8471", 7),
        )
    }
}

class ActionQueueTest {

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test
    fun `queued actions run in order and none are dropped`() = runTest {
        // Not backgroundScope: advanceUntilIdle() deliberately does not
        // run background-scope tasks, so the queue would never drain.
        val queue = ActionQueue(this)
        val order = mutableListOf<Int>()
        queue.enqueue { order += 1 }
        queue.enqueue { order += 2 }
        queue.enqueue { order += 3 }
        assertTrue(queue.busy.value)
        advanceUntilIdle()
        assertEquals(listOf(1, 2, 3), order)
        assertFalse(queue.busy.value)
    }
}

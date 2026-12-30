// SPDX-License-Identifier: GPL-3.0-only
package com.agentic.inventory

import com.agentic.inventory.crash.CrashReportClient
import com.agentic.inventory.crash.CrashReportDto
import com.agentic.inventory.crash.CrashReportUploadDto
import com.agentic.inventory.crash.CrashReporter
import com.agentic.inventory.crash.CrashScrubber
import java.nio.file.Files
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class CrashScrubberTest {

    @Test
    fun `scrubs tokens passwords urls paths and email`() {
        val secretToken = "a1".repeat(24) // 48 hex, token-shaped
        val stack = listOf(
            "java.io.IOException: failed for Authorization: Bearer $secretToken",
            "url http://samuel:hunter2pass@${testIp(192,168,1,10)}:8471/api/v1/items?token=abc123secret&x=1",
            """body {"token": "jsonsecret", "password": "jsonpass", "title": "Dune"}""",
            "config token=kvsecret password: colonpass api_key=keysecret",
            "at /home/samuel/projects/agentic/Main.kt:10 and /Users/samuel/dev/Main.kt:11",
            """C:\Users\samuel\dev\Main.kt:12""",
            "file /storage/emulated/0/Download/private-notes.txt",
            "contact samuel.example+tag@example.co.uk about it",
            "jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.signaturepart",
            "bare $secretToken",
            "\tat com.agentic.inventory.MainActivity.onCreate(MainActivity.kt:42)",
        ).joinToString("\n")

        val scrubbed = CrashScrubber.scrub(stack)

        for (leaked in listOf(
            secretToken, "hunter2pass", "abc123secret", "jsonsecret",
            "jsonpass", "kvsecret", "colonpass", "keysecret",
            "/home/samuel", "/Users/samuel", """C:\Users\samuel""",
            "private-notes", "samuel.example+tag@example.co.uk",
            "eyJhbGciOiJIUzI1NiJ9",
        )) {
            assertFalse("scrubbed text leaks $leaked:\n$scrubbed", leaked in scrubbed)
        }
        // Diagnostics survive scrubbing.
        for (kept in listOf(
            "MainActivity.kt:42", "${testIp(192,168,1,10)}:8471", "Dune",
            "[redacted]", "[redacted-email]",
        )) {
            assertTrue("scrubbed text lost $kept:\n$scrubbed", kept in scrubbed)
        }
    }

    @Test
    fun `scrubs camelCase keys and multiword passphrases`() {
        val scrubbed = CrashScrubber.scrub(
            listOf(
                "authToken=camelone userPassword=cameltwo apiKey=camelthree",
                """{"authToken": "jsonone", "userPassword": "correct horse battery", "title": "Dune"}""",
                "password: correct horse battery staple",
                "user password: another secret phrase api_key=nextfield title=Dune",
                "auth token=spacedkey myDbPassword=dbpass clientSecret=shhh sessionId=sess1",
                "password: correct horse api-key=kebabsecret",
                "password: correct horse title=Dune",
            ).joinToString("\n"),
        )
        for (leaked in listOf(
            "camelone", "cameltwo", "camelthree", "jsonone",
            "correct", "horse", "battery", "staple", "another",
            "phrase", "nextfield", "spacedkey", "dbpass", "shhh", "sess1", "kebabsecret",
        )) {
            assertFalse("scrubbed text leaks $leaked:\n$scrubbed", leaked in scrubbed)
        }
        assertTrue("Dune" in scrubbed)
        val ordinary =
            "tokenizer=enabled passwords=3 secretary=Ada monkey=banana author=Ada"
        assertEquals(ordinary, CrashScrubber.scrub(ordinary))
    }

    @Test
    fun `scrubs steam api key in url and bare`() {
        // Steam Web API key: 32 hex, sent as ?key=...&steamid=...
        val steamKey = "0123456789abcdef".repeat(2)
        val scrubbed = CrashScrubber.scrub(
            "GET https://api.steampowered.com/IPlayerService/" +
                "GetOwnedGames/v1/?key=$steamKey" +
                "&steamid=76561198000000000&format=json failed; " +
                "bare $steamKey; \"key\": \"$steamKey\""
        )
        assertFalse("scrubbed text leaks steam key:\n$scrubbed",
            steamKey in scrubbed)
        assertFalse("76561198000000000" in scrubbed)
        assertTrue("format=json" in scrubbed)
        // Ordinary words containing "key" survive.
        assertEquals(
            "monkey=banana keyboard=us",
            CrashScrubber.scrub("monkey=banana keyboard=us"),
        )
    }

    @Test
    fun `ordinary stack trace is unchanged`() {
        val trace = "java.lang.NullPointerException: item 42 was null\n" +
            "\tat com.agentic.inventory.data.repository.InventoryRepository" +
            ".sync(InventoryRepository.kt:123)\n" +
            "Caused by: java.io.IOException: timeout after 10000ms"
        assertEquals(trace, CrashScrubber.scrub(trace))
    }

    @Test
    fun `queued crash is scrubbed and opt-out never uploads`() = runTest {
        val dir = Files.createTempDirectory("crash-queue").toFile()
        try {
            val reporter = CrashReporter(
                queueDir = dir,
                // Any upload attempt would read settings and fail
                // the test: with reporting off, none may happen.
                client = CrashReportClient {
                    throw AssertionError("upload attempted while opted out")
                },
                appVersion = { "0.1.0" },
                androidVersion = { "Android 15 (SDK 35)" },
                deviceModel = { "Pixel 8" },
            )
            reporter.enqueue(
                Thread.currentThread(),
                IllegalStateException("boom token=queuedsecret"),
            )

            val pending = reporter.pending()
            assertEquals(1, pending.size)
            assertEquals("0.1.0", pending[0].report.appVersion)
            assertEquals(
                "java.lang.IllegalStateException",
                pending[0].report.exceptionType,
            )
            assertFalse("queuedsecret" in pending[0].report.stackTrace)
            assertTrue("[redacted]" in pending[0].report.stackTrace)

            val result = reporter.uploadQueued { false }
            assertEquals(0, result.uploaded)
            assertEquals(1, result.remaining)
            assertEquals(1, reporter.pendingCount())

            assertEquals(1, reporter.clearQueued())
            assertEquals(0, reporter.pendingCount())
        } finally {
            dir.deleteRecursively()
        }
    }

    @Test
    fun `scrubs camelCase keys and multiword values`() {
        val text = listOf(
            "{\"accessToken\":\"camel secret words\"," +
                "\"clientSecret\":\"shh secret\"," +
                "\"apiKey\":\"key secret\",\"title\":\"Dune\"}",
            "password: correct horse battery staple",
            "api key = spaced key value",
            "'authToken': 'single quoted secret'",
            "refreshToken=refreshvalue&x=1",
        ).joinToString("\n")

        val scrubbed = CrashScrubber.scrub(text)

        for (leaked in listOf(
            "camel secret", "shh secret", "key secret",
            "correct horse", "battery staple", "spaced key value",
            "single quoted", "refreshvalue",
        )) {
            assertFalse("scrubbed text leaks $leaked:\n$scrubbed", leaked in scrubbed)
        }
        for (kept in listOf("Dune", "x=1", "[redacted]")) {
            assertTrue("scrubbed text lost $kept:\n$scrubbed", kept in scrubbed)
        }
    }

    /** Fake upload client: no network, identity/opt-in scriptable. */
    private class FakeCrashClient(
        var identity: String?,
        private val onUpload: () -> Unit = {},
    ) : CrashReportClient({
        throw AssertionError("settings must not be read by the fake")
    }) {
        var uploads = 0
        val expectedBases = mutableListOf<String?>()

        override suspend fun serverIdentity(): String? = identity

        override suspend fun upload(
            report: CrashReportUploadDto,
            expectedBase: String?,
        ): CrashReportDto {
            uploads++
            expectedBases.add(expectedBase)
            onUpload()
            return CrashReportDto(id = uploads.toLong())
        }
    }

    private fun reporterWith(
        client: FakeCrashClient,
        dir: java.io.File,
        identityAtCrash: () -> String? = { client.identity },
    ) = CrashReporter(
        queueDir = dir,
        client = client,
        appVersion = { "0.1.0" },
        androidVersion = { "Android 15 (SDK 35)" },
        deviceModel = { "Pixel 8" },
        serverIdentity = identityAtCrash,
    )

    @Test
    fun `upload stops when opt-in is turned off mid-run`() = runTest {
        val dir = Files.createTempDirectory("crash-queue").toFile()
        try {
            var enabled = true
            val client = FakeCrashClient(identity = "http://server/api/v1/") {
                enabled = false
            }
            val reporter = reporterWith(client, dir)
            reporter.enqueue(Thread.currentThread(), IllegalStateException("one"))
            reporter.enqueue(Thread.currentThread(), IllegalStateException("two"))

            val result = reporter.uploadQueued { enabled }

            assertEquals(1, result.uploaded)
            assertEquals(1, client.uploads)
            assertEquals(1, result.remaining)
            assertTrue(result.error!!.contains("turned off"))
        } finally {
            dir.deleteRecursively()
        }
    }

    @Test
    fun `upload stops when the server changes mid-run`() = runTest {
        val dir = Files.createTempDirectory("crash-queue").toFile()
        try {
            lateinit var client: FakeCrashClient
            client = FakeCrashClient(identity = "http://one/api/v1/") {
                client.identity = "http://two/api/v1/"
            }
            val reporter = reporterWith(client, dir)
            reporter.enqueue(Thread.currentThread(), IllegalStateException("one"))
            reporter.enqueue(Thread.currentThread(), IllegalStateException("two"))

            val result = reporter.uploadQueued { true }

            assertEquals(1, result.uploaded)
            assertEquals(1, client.uploads)
            assertEquals(listOf("http://one/api/v1/"), client.expectedBases)
            assertEquals(1, result.remaining)
            // Mid-run change message, distinct from the
            // provenance-skip ("different server") message below.
            assertTrue(result.error!!.contains("server changed"))
        } finally {
            dir.deleteRecursively()
        }
    }

    @Test
    fun `queued report is never retargeted to a different server`() = runTest {
        val dir = Files.createTempDirectory("crash-queue").toFile()
        try {
            val client = FakeCrashClient(identity = "http://two/api/v1/")
            // Crash happened while server "one" was configured.
            val reporter = reporterWith(client, dir) { "http://one/api/v1/" }
            reporter.enqueue(Thread.currentThread(), IllegalStateException("x"))

            val result = reporter.uploadQueued { true }
            assertEquals(0, result.uploaded)
            assertEquals(0, client.uploads)
            assertEquals(1, result.remaining)
            assertTrue(result.error!!.contains("different server"))

            // Switching back to that server lets it upload.
            client.identity = "http://one/api/v1/"
            val second = reporter.uploadQueued { true }
            assertEquals(1, second.uploaded)
            assertEquals(0, second.remaining)
        } finally {
            dir.deleteRecursively()
        }
    }

    @Test
    fun `report of unknown provenance never uploads`() = runTest {
        val dir = Files.createTempDirectory("crash-queue").toFile()
        try {
            val client = FakeCrashClient(identity = "http://one/api/v1/")
            val reporter = reporterWith(client, dir) { null }
            reporter.enqueue(Thread.currentThread(), IllegalStateException("x"))
            val result = reporter.uploadQueued { true }
            assertEquals(0, result.uploaded)
            assertEquals(1, result.remaining)
            // Still visible and deletable.
            assertEquals(1, reporter.pending().size)
            assertEquals(1, reporter.clearQueued())
        } finally {
            dir.deleteRecursively()
        }
    }

    @Test
    fun `fresh queue tmp is not pruned but stale tmp is`() = runTest {
        val dir = Files.createTempDirectory("crash-queue").toFile()
        try {
            val reporter = reporterWith(
                FakeCrashClient(identity = null), dir,
            )
            val fresh = java.io.File(dir, "123-fresh.json.tmp")
            fresh.writeText("{}")
            val stale = java.io.File(dir, "124-stale.json.tmp")
            stale.writeText("{}")
            stale.setLastModified(
                System.currentTimeMillis() -
                    CrashReporter.TMP_MAX_AGE_MS - 60_000,
            )

            reporter.pendingCount()

            assertTrue("in-flight tmp must survive pruning", fresh.exists())
            assertFalse("orphaned tmp must be pruned", stale.exists())
        } finally {
            dir.deleteRecursively()
        }
    }
}

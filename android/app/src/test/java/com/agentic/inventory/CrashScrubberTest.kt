// SPDX-License-Identifier: GPL-3.0-only
package com.agentic.inventory

import com.agentic.inventory.crash.CrashReportClient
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
            "url http://samuel:hunter2pass@192.168.1.10:8471/api/v1/items?token=abc123secret&x=1",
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
            "MainActivity.kt:42", "192.168.1.10:8471", "Dune",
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

            val result = reporter.uploadQueued(enabled = false)
            assertEquals(0, result.uploaded)
            assertEquals(1, result.remaining)
            assertEquals(1, reporter.pendingCount())

            assertEquals(1, reporter.clearQueued())
            assertEquals(0, reporter.pendingCount())
        } finally {
            dir.deleteRecursively()
        }
    }
}

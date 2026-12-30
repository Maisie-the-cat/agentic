// SPDX-License-Identifier: GPL-3.0-only
package com.agentic.inventory

import com.agentic.inventory.security.AppLockSession
import com.agentic.inventory.security.AppLockSettings
import com.agentic.inventory.security.AppLockTimeout
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * App-lock timeout decisions, including the split-screen
 * visible-but-unfocused clock. Pure JVM: the session state machine
 * touches no Android APIs (only the prompt/availability helpers in
 * AppLock.kt do, and they are not exercised here).
 */
class AppLockTest {

    private fun settings(timeout: AppLockTimeout) =
        AppLockSettings(enabled = true, timeout = timeout)

    @Test
    fun `background timeout locks at the chosen boundary`() {
        val oneMinute = settings(AppLockTimeout.ONE_MINUTE)
        assertFalse(
            AppLockSession.shouldLockOnForeground(
                oneMinute, unlocked = true,
                backgroundedAtElapsedMs = 1_000, nowElapsedMs = 60_999,
            )
        )
        assertTrue(
            AppLockSession.shouldLockOnForeground(
                oneMinute, unlocked = true,
                backgroundedAtElapsedMs = 1_000, nowElapsedMs = 61_000,
            )
        )
        // Immediately locks on any return, however brief.
        assertTrue(
            AppLockSession.shouldLockOnForeground(
                settings(AppLockTimeout.IMMEDIATE), unlocked = true,
                backgroundedAtElapsedMs = 1_000, nowElapsedMs = 1_000,
            )
        )
    }

    @Test
    fun `no lock when disabled already locked or never backgrounded`() {
        assertFalse(
            AppLockSession.shouldLockOnForeground(
                AppLockSettings(enabled = false), unlocked = true,
                backgroundedAtElapsedMs = 0, nowElapsedMs = Long.MAX_VALUE / 2,
            )
        )
        assertFalse(
            AppLockSession.shouldLockOnForeground(
                settings(AppLockTimeout.IMMEDIATE), unlocked = false,
                backgroundedAtElapsedMs = 0, nowElapsedMs = 1_000,
            )
        )
        assertFalse(
            AppLockSession.shouldLockOnForeground(
                settings(AppLockTimeout.IMMEDIATE), unlocked = true,
                backgroundedAtElapsedMs = null, nowElapsedMs = 1_000,
            )
        )
        // Untrustworthy (negative) gap fails closed.
        assertTrue(
            AppLockSession.shouldLockOnForeground(
                settings(AppLockTimeout.FIVE_MINUTES), unlocked = true,
                backgroundedAtElapsedMs = 2_000, nowElapsedMs = 1_000,
            )
        )
    }

    @Test
    fun `split-screen unfocused time counts against the same timeout`() {
        val five = settings(AppLockTimeout.FIVE_MINUTES)
        assertFalse(
            AppLockSession.shouldLockAfterVisibleUnfocused(
                five, unlocked = true,
                visibleUnfocusedSinceElapsedMs = 10_000,
                nowElapsedMs = 10_000 + 299_999,
            )
        )
        assertTrue(
            AppLockSession.shouldLockAfterVisibleUnfocused(
                five, unlocked = true,
                visibleUnfocusedSinceElapsedMs = 10_000,
                nowElapsedMs = 10_000 + 300_000,
            )
        )
        assertTrue(
            AppLockSession.shouldLockAfterVisibleUnfocused(
                settings(AppLockTimeout.IMMEDIATE), unlocked = true,
                visibleUnfocusedSinceElapsedMs = 10_000,
                nowElapsedMs = 10_000,
            )
        )
        assertFalse(
            AppLockSession.shouldLockAfterVisibleUnfocused(
                five, unlocked = true,
                visibleUnfocusedSinceElapsedMs = null,
                nowElapsedMs = Long.MAX_VALUE / 2,
            )
        )
    }

    @Test
    fun `unfocused clock starts only in multi-window and clears on focus`() {
        val session = AppLockSession()
        // Full-screen focus loss (shade/dialog) starts no clock.
        session.onWindowFocusChanged(
            hasFocus = false, inMultiWindow = false, nowElapsedMs = 100,
        )
        assertNull(session.visibleUnfocusedSinceElapsedMs.value)
        // Split-screen focus loss starts it; earliest moment wins.
        session.onWindowFocusChanged(
            hasFocus = false, inMultiWindow = true, nowElapsedMs = 200,
        )
        session.onWindowFocusChanged(
            hasFocus = false, inMultiWindow = true, nowElapsedMs = 300,
        )
        assertEquals(200L, session.visibleUnfocusedSinceElapsedMs.value)
        // Regaining focus clears it.
        session.onWindowFocusChanged(
            hasFocus = true, inMultiWindow = true, nowElapsedMs = 400,
        )
        assertNull(session.visibleUnfocusedSinceElapsedMs.value)
        // Leaving multi-window clears it too.
        session.onWindowFocusChanged(
            hasFocus = false, inMultiWindow = true, nowElapsedMs = 500,
        )
        session.onWindowFocusChanged(
            hasFocus = false, inMultiWindow = false, nowElapsedMs = 600,
        )
        assertNull(session.visibleUnfocusedSinceElapsedMs.value)
    }

    @Test
    fun `lockNow locks and unlock restarts the unfocused clock`() {
        val session = AppLockSession()
        session.markUnlocked(nowElapsedMs = 1_000)
        assertTrue(session.unlocked.value)
        session.onWindowFocusChanged(
            hasFocus = false, inMultiWindow = true, nowElapsedMs = 2_000,
        )
        // Authenticating (e.g. timeout change over the pane)
        // restarts the clock instead of counting prompt time.
        session.markUnlocked(nowElapsedMs = 9_000)
        assertEquals(9_000L, session.visibleUnfocusedSinceElapsedMs.value)
        session.lockNow()
        assertFalse(session.unlocked.value)
        // Locking an already-locked session is a no-op.
        session.lockNow()
        assertFalse(session.unlocked.value)
    }

    @Test
    fun `unknown stored timeout falls back to one minute`() {
        assertEquals(
            AppLockTimeout.ONE_MINUTE, AppLockTimeout.fromSeconds(null),
        )
        assertEquals(
            AppLockTimeout.ONE_MINUTE, AppLockTimeout.fromSeconds(42),
        )
        assertEquals(
            AppLockTimeout.IMMEDIATE, AppLockTimeout.fromSeconds(0),
        )
    }
}

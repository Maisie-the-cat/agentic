// SPDX-License-Identifier: GPL-3.0-only
package com.agentic.inventory.security

import android.content.Context
import android.os.Build
import androidx.biometric.BiometricManager
import androidx.biometric.BiometricPrompt
import androidx.core.content.ContextCompat
import androidx.fragment.app.FragmentActivity
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

/**
 * Opt-in biometric app lock.
 *
 * This is a UI gate only: it stops someone who picks up the unlocked
 * phone from opening the inventory. It does not encrypt anything new —
 * the server token is already Keystore-encrypted (see
 * SettingsRepository) and the Room cache relies on Android's app
 * sandbox / file-based encryption, exactly as before. No
 * CryptoObject is used, so BIOMETRIC_WEAK (Class 2, e.g. face unlock
 * on many phones) is acceptable here; a success only dismisses the
 * lock screen, it never releases a secret.
 *
 * Split-screen / recents decision (deliberate, see android/README):
 * while the lock is enabled the window is FLAG_SECURE, so
 * screenshots and the recents thumbnail never show the inventory.
 * Split-screen itself is not disabled (that would break foldable/
 * tablet use, and large-screen Android may ignore it anyway) and
 * entering split-screen while actively using the app does not lock:
 * the user has just unlocked and the pane is visible by their
 * choice, exactly as full-screen. What must not happen is the
 * inventory sitting visible-but-unfocused in one pane indefinitely
 * while the other pane is used — the background timeout never
 * fired there, because a split-screen pane is paused (or, with
 * multi-resume, not even paused), never stopped. So time spent
 * visible but unfocused in multi-window counts against the same
 * chosen timeout, and the lock engages proactively when it
 * elapses, not only when the pane is tapped again. "Immediately"
 * therefore locks as soon as the pane loses focus in split-screen;
 * pick 1 or 5 minutes if that annoys.
 */

/** How long the app may stay in the background before re-locking. */
enum class AppLockTimeout(val seconds: Int, val label: String) {
    IMMEDIATE(0, "Immediately"),
    ONE_MINUTE(60, "After 1 minute"),
    FIVE_MINUTES(300, "After 5 minutes");

    companion object {
        /** Unknown stored values fall back to the default, never crash. */
        fun fromSeconds(seconds: Int?): AppLockTimeout =
            entries.firstOrNull { it.seconds == seconds } ?: ONE_MINUTE
    }
}

/** Persisted app-lock choice. Off unless the user turns it on. */
data class AppLockSettings(
    val enabled: Boolean = false,
    val timeout: AppLockTimeout = AppLockTimeout.ONE_MINUTE,
)

/** Whether this device can currently satisfy the app lock at all. */
enum class AppLockAvailability {
    AVAILABLE,
    NO_HARDWARE,
    NONE_ENROLLED,
    TEMPORARILY_UNAVAILABLE,
    SECURITY_UPDATE_REQUIRED,
    UNSUPPORTED;

    /**
     * Plain explanation for Settings / the lock screen. When this is
     * not [AVAILABLE] the lock stays closed (fail closed): temporary
     * unavailability, a removed enrolment or a prompt that cannot be
     * shown must never become a "Continue" bypass, or anyone holding
     * the phone could trigger/wait for that state and walk in.
     * Recovery is enrolling a screen lock/biometric in Android
     * Settings and unlocking with it; if the device genuinely cannot
     * authenticate any more, clearing the app's data (and re-pairing
     * with the server token) is the documented last resort. That
     * trade-off is deliberate: an app lock that opens when its check
     * cannot run is not a lock.
     */
    fun explanation(): String = when (this) {
        AVAILABLE ->
            "Unlock with your fingerprint, face, or your screen-lock " +
                "PIN, pattern or password."
        NO_HARDWARE ->
            "This device reports no biometric hardware and no usable " +
                "screen lock, so app lock cannot work here."
        NONE_ENROLLED ->
            "No fingerprint/face and no screen-lock PIN, pattern or " +
                "password is set up on this device yet. Set one up in " +
                "Android Settings first."
        TEMPORARILY_UNAVAILABLE ->
            "Biometric authentication is temporarily unavailable on " +
                "this device."
        SECURITY_UPDATE_REQUIRED ->
            "A security update is required before biometric " +
                "authentication can be used on this device."
        UNSUPPORTED ->
            "Biometric authentication is not supported on this device."
    }
}

object AppLockAuth {

    /**
     * Authenticators the lock accepts: a Class 2-or-better biometric,
     * or the device credential (PIN/pattern/password) as fallback.
     *
     * API 26–27 exception: the platform BiometricPrompt (and its
     * device-credential fallback) arrived in API 28; on 26–27
     * androidx.biometric can only show its fingerprint dialog, which
     * requires a negative button and cannot fall back to the PIN. So
     * there the lock is fingerprint-only, and [availability] says so
     * by checking biometrics alone.
     */
    fun authenticators(): Int =
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
            BiometricManager.Authenticators.BIOMETRIC_WEAK or
                BiometricManager.Authenticators.DEVICE_CREDENTIAL
        } else {
            BiometricManager.Authenticators.BIOMETRIC_WEAK
        }

    fun availability(context: Context): AppLockAvailability =
        when (BiometricManager.from(context).canAuthenticate(authenticators())) {
            BiometricManager.BIOMETRIC_SUCCESS ->
                AppLockAvailability.AVAILABLE
            BiometricManager.BIOMETRIC_ERROR_NO_HARDWARE ->
                AppLockAvailability.NO_HARDWARE
            BiometricManager.BIOMETRIC_ERROR_NONE_ENROLLED ->
                AppLockAvailability.NONE_ENROLLED
            BiometricManager.BIOMETRIC_ERROR_HW_UNAVAILABLE ->
                AppLockAvailability.TEMPORARILY_UNAVAILABLE
            BiometricManager.BIOMETRIC_ERROR_SECURITY_UPDATE_REQUIRED ->
                AppLockAvailability.SECURITY_UPDATE_REQUIRED
            else -> AppLockAvailability.UNSUPPORTED
        }

    /**
     * Show the system prompt. Returns false if the prompt could not
     * even be shown (broken biometric stack on some devices): the
     * caller must then explain and stay locked (with retry / Android
     * Settings recovery), never let the user in unchecked. When
     * *enabling* the lock, a prompt that cannot be shown keeps the
     * lock off. Otherwise exactly one of [onSuccess] / [onError]
     * runs, on the main thread. A single failed finger/face attempt
     * is not terminal (the system prompt stays up and shows its own
     * feedback), so onAuthenticationFailed is deliberately ignored.
     */
    fun authenticate(
        activity: FragmentActivity,
        title: String,
        subtitle: String,
        onSuccess: () -> Unit,
        onError: (String) -> Unit,
    ): Boolean {
        // PromptInfo.build()/authenticate() can throw on devices with
        // broken biometric stacks; report that synchronously (false)
        // instead of crashing on the lock screen.
        return runCatching {
            val builder = BiometricPrompt.PromptInfo.Builder()
                .setTitle(title)
                .setSubtitle(subtitle)
                // Face/iris unlock should not need a second tap to confirm.
                .setConfirmationRequired(false)
                .setAllowedAuthenticators(authenticators())
            if (Build.VERSION.SDK_INT < Build.VERSION_CODES.P) {
                // Required when no device-credential fallback is
                // offered; forbidden (the system provides its own)
                // when it is.
                builder.setNegativeButtonText("Cancel")
            }
            BiometricPrompt(
                activity,
                ContextCompat.getMainExecutor(activity),
                object : BiometricPrompt.AuthenticationCallback() {
                    override fun onAuthenticationSucceeded(
                        result: BiometricPrompt.AuthenticationResult,
                    ) {
                        onSuccess()
                    }

                    override fun onAuthenticationError(
                        errorCode: Int,
                        errString: CharSequence,
                    ) {
                        onError(errorMessage(errorCode, errString))
                    }
                },
            ).authenticate(builder.build())
        }.isSuccess
    }

    private fun errorMessage(errorCode: Int, errString: CharSequence): String =
        when (errorCode) {
            BiometricPrompt.ERROR_USER_CANCELED,
            BiometricPrompt.ERROR_NEGATIVE_BUTTON,
            BiometricPrompt.ERROR_CANCELED,
            -> "Unlock cancelled."
            BiometricPrompt.ERROR_NO_BIOMETRICS,
            BiometricPrompt.ERROR_NO_DEVICE_CREDENTIAL,
            -> AppLockAvailability.NONE_ENROLLED.explanation()
            BiometricPrompt.ERROR_HW_NOT_PRESENT ->
                AppLockAvailability.NO_HARDWARE.explanation()
            BiometricPrompt.ERROR_HW_UNAVAILABLE ->
                AppLockAvailability.TEMPORARILY_UNAVAILABLE.explanation()
            BiometricPrompt.ERROR_SECURITY_UPDATE_REQUIRED ->
                AppLockAvailability.SECURITY_UPDATE_REQUIRED.explanation()
            BiometricPrompt.ERROR_LOCKOUT ->
                "Too many failed attempts. Wait a moment, then try " +
                    "again, or use your PIN, pattern or password."
            BiometricPrompt.ERROR_LOCKOUT_PERMANENT ->
                "Biometric unlock is locked after too many failed " +
                    "attempts. Use your PIN, pattern or password."
            else -> errString.toString().ifBlank {
                "Authentication failed. Try again."
            }
        }
}

/**
 * Process-scoped lock state. A fresh process starts locked (if the
 * setting is on); unlocking, backgrounding and the timeout then move
 * it between states. Survives activity recreation (rotation must not
 * re-lock), dies with the process (a cold start must lock).
 *
 * All calls happen on the main thread (lifecycle + prompt callbacks).
 */
class AppLockSession {
    private val _unlocked = MutableStateFlow(false)
    val unlocked: StateFlow<Boolean> = _unlocked.asStateFlow()

    private val _error = MutableStateFlow<String?>(null)
    val error: StateFlow<String?> = _error.asStateFlow()

    /**
     * A system prompt is on screen; don't stack a second one.
     * Timestamped: if its callback is ever lost (activity torn
     * down under the prompt), the flag must not wedge the Unlock
     * button forever — after [PROMPT_STALE_MS] a new prompt may
     * be shown.
     */
    private var promptStartedAtElapsedMs: Long? = null

    fun promptInFlight(nowElapsedMs: Long): Boolean {
        val started = promptStartedAtElapsedMs ?: return false
        return nowElapsedMs - started in 0 until PROMPT_STALE_MS
    }

    fun setPromptInFlight(inFlight: Boolean, nowElapsedMs: Long) {
        promptStartedAtElapsedMs = if (inFlight) nowElapsedMs else null
    }

    /** elapsedRealtime when the app last went to the background. */
    private var backgroundedAtElapsedMs: Long? = null

    /** Whether the activity is currently in the foreground. */
    private var foreground: Boolean = true

    /**
     * elapsedRealtime when the window became visible-but-unfocused
     * in multi-window (split-screen pane the user is not touching),
     * or null when focused / not in multi-window. A StateFlow so
     * the gate can run the timeout timer against it.
     */
    private val _visibleUnfocusedSinceElapsedMs =
        MutableStateFlow<Long?>(null)
    val visibleUnfocusedSinceElapsedMs: StateFlow<Long?> =
        _visibleUnfocusedSinceElapsedMs.asStateFlow()

    /**
     * Window-focus / multi-window transitions from the activity.
     * Focus loss only starts the clock in multi-window: full-screen
     * focus loss (notification shade, system dialog) is covered by
     * the background (ON_STOP) timeout, and locking for every shade
     * pull would break usability. The earliest unfocused moment
     * wins; regaining focus, or leaving multi-window, clears it.
     */
    fun onWindowFocusChanged(
        hasFocus: Boolean,
        inMultiWindow: Boolean,
        nowElapsedMs: Long,
    ) {
        _visibleUnfocusedSinceElapsedMs.value = when {
            hasFocus || !inMultiWindow -> null
            _visibleUnfocusedSinceElapsedMs.value != null ->
                _visibleUnfocusedSinceElapsedMs.value
            else -> nowElapsedMs
        }
    }

    /** Lock now (visible-unfocused timeout elapsed in split-screen). */
    fun lockNow() {
        if (_unlocked.value) {
            _unlocked.value = false
            _error.value = null
        }
        backgroundedAtElapsedMs = null
    }

    fun markUnlocked(nowElapsedMs: Long) {
        _unlocked.value = true
        _error.value = null
        // An unlock callback delivered while backgrounded must not
        // clear the background timestamp: the timeout then runs
        // from the unlock, so returning much later re-locks
        // instead of walking into an unlocked session.
        backgroundedAtElapsedMs = if (foreground) null else nowElapsedMs
        // An authentication just proved presence: restart the
        // visible-unfocused clock from now, so a prompt shown over
        // a split-screen pane (enabling the lock, changing its
        // timeout) does not count its own time on screen against
        // the timeout and re-lock the moment it succeeds.
        if (_visibleUnfocusedSinceElapsedMs.value != null) {
            _visibleUnfocusedSinceElapsedMs.value = nowElapsedMs
        }
    }

    fun setError(message: String?) {
        _error.value = message
    }

    fun onBackground(nowElapsedMs: Long) {
        foreground = false
        // Only an unlocked session can time out; if already locked,
        // returning must stay locked however long it was away.
        if (_unlocked.value) backgroundedAtElapsedMs = nowElapsedMs
    }

    /** Re-lock if the background stay reached the chosen timeout. */
    fun onForeground(settings: AppLockSettings, nowElapsedMs: Long) {
        foreground = true
        val backgroundedAt = backgroundedAtElapsedMs
        backgroundedAtElapsedMs = null
        if (shouldLockOnForeground(
                settings = settings,
                unlocked = _unlocked.value,
                backgroundedAtElapsedMs = backgroundedAt,
                nowElapsedMs = nowElapsedMs,
            )
        ) {
            _unlocked.value = false
            _error.value = null
        }
    }

    companion object {
        /** A prompt older than this is assumed callback-lost. */
        const val PROMPT_STALE_MS = 120_000L

        /** Pure timeout decision, kept separate so it is easy to reason about. */
        fun shouldLockOnForeground(
            settings: AppLockSettings,
            unlocked: Boolean,
            backgroundedAtElapsedMs: Long?,
            nowElapsedMs: Long,
        ): Boolean = shouldLockAfterAway(
            settings, unlocked, backgroundedAtElapsedMs, nowElapsedMs,
        )

        /**
         * Same timeout, applied to time spent visible but
         * unfocused in split-screen (see the decision note at the
         * top of this file). The gate calls this when its timer
         * elapses and locks proactively; the pane does not stay
         * readable until someone taps it.
         */
        fun shouldLockAfterVisibleUnfocused(
            settings: AppLockSettings,
            unlocked: Boolean,
            visibleUnfocusedSinceElapsedMs: Long?,
            nowElapsedMs: Long,
        ): Boolean = shouldLockAfterAway(
            settings, unlocked, visibleUnfocusedSinceElapsedMs,
            nowElapsedMs,
        )

        private fun shouldLockAfterAway(
            settings: AppLockSettings,
            unlocked: Boolean,
            awaySinceElapsedMs: Long?,
            nowElapsedMs: Long,
        ): Boolean {
            if (!settings.enabled || !unlocked) return false
            val awaySince = awaySinceElapsedMs ?: return false
            val awayMs = nowElapsedMs - awaySince
            // elapsedRealtime is monotonic within a boot; a negative
            // gap means the timestamps cannot be trusted, so lock.
            if (awayMs < 0) return true
            return awayMs >= settings.timeout.seconds * 1_000L
        }
    }
}

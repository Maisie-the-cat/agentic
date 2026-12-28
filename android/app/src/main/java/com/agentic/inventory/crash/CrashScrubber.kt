// SPDX-License-Identifier: GPL-3.0-only
package com.agentic.inventory.crash

/**
 * Redacts credential-shaped and personal substrings from crash
 * report text before it is queued on disk — so a token that ended
 * up in an exception message is not sitting in a queue file, let
 * alone uploaded. The server scrubs again with the same rules
 * before storage (server/internal/api/crash_reports.go); keep the
 * two in step.
 *
 * This is pattern-based and cannot be perfect: an exception
 * message embedding personal data in some other shape can still
 * get through. That residual risk is why crash reporting is
 * opt-in (default off), reports only ever go to the user's own
 * server, and queued/uploaded reports are deletable.
 *
 * Pure and Android-free so it is unit-testable on the JVM.
 */
object CrashScrubber {

    // Order matters: credentialed URLs and Authorization headers
    // first, then quoted JSON-style secrets, then key=value
    // secrets, then paths, emails and bare token-shaped strings.

    // scheme://user:pass@host -> scheme://[redacted]@host
    private val urlCreds = Regex(
        """(?i)\b([a-z][a-z0-9+.\-]*://)[^/\s@:?#]+(?::[^/\s@?#]*)?@"""
    )

    // Authorization: Bearer xxx / Authorization=Basic xxx
    private val authHeader = Regex(
        """(?i)\b(authorization\s*[:=]\s*)(?:bearer|basic)?\s*\S+"""
    )
    private val bearer = Regex(
        """(?i)\bbearer\s+[A-Za-z0-9._~+/=\-]{4,}"""
    )

    // "token": "value" (JSON-style, quoted key and value)
    private val quotedSecret = Regex(
        """(?i)("(?:access_token|refresh_token|id_token|auth_token|token|password|passwd|pwd|secret|client_secret|api[_-]?key|session|cookie)"\s*:\s*")[^"]*(")"""
    )

    // token=value, password: value, ?api_key=value&... The value
    // stops at whitespace or a delimiter so surrounding text and
    // later query parameters survive.
    private val kvSecret = Regex(
        """(?i)\b(access_token|refresh_token|id_token|auth_token|token|password|passwd|pwd|secret|client_secret|api[_-]?key|session|cookie|set-cookie)(\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;&}\]]+)"""
    )

    // /home/<user>/..., /Users/<user>/..., C:\Users\<user>\...
    private val homePath = Regex("""(?i)(/(?:home|Users)/)[^/\s:'"]+""")
    private val winHomePath = Regex("""(?i)([a-z]:\\Users\\)[^\\\s:'"]+""")

    // Android shared storage: filenames there are personal data.
    private val sharedStorage = Regex(
        """(?i)(/storage/emulated/\d+/|/sdcard/)[^\s:'"]*"""
    )
    private val email = Regex(
        """\b[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}\b"""
    )

    // JWTs and long hex strings (the agentic token is 48 hex
    // chars; a bare one in a trace is a leaked credential, not
    // diagnostics). 40+ also catches a git SHA in a message —
    // an acceptable loss for a crash report.
    private val jwt = Regex(
        """\beyJ[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\b"""
    )
    private val longHex = Regex("""\b[0-9a-fA-F]{40,}\b""")

    fun scrub(text: String): String {
        var s = text
        s = urlCreds.replace(s, "$1[redacted]@")
        s = authHeader.replace(s, "$1[redacted]")
        s = bearer.replace(s, "Bearer [redacted]")
        s = quotedSecret.replace(s, "$1[redacted]$2")
        s = kvSecret.replace(s, "$1$2[redacted]")
        s = homePath.replace(s, "$1[redacted]")
        s = winHomePath.replace(s, "$1[redacted]")
        s = sharedStorage.replace(s, "$1[redacted]")
        s = email.replace(s, "[redacted-email]")
        s = jwt.replace(s, "[redacted]")
        s = longHex.replace(s, "[redacted]")
        return s
    }
}

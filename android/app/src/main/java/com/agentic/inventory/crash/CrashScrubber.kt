// SPDX-License-Identifier: GPL-3.0-only
package com.agentic.inventory.crash

/**
 * Redacts recognised credential-shaped and personal substrings
 * from crash report text before it is queued on disk, so a token
 * in a recognised shape that ended up in an exception message is
 * not sitting in a queue file, let alone uploaded. The server scrubs again with the same rules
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

    // "token": "value" (JSON-style, quoted key and value). Keys
    // include camelCase/compound forms (authToken, userPassword,
    // myDbPassword) and multiword forms ("user password"): a bare
    // \btoken\b would miss every one of those.
    private val quotedSecret = Regex(
        """(?i)("(?:token|password|passwd|pwd|passphrase|secret|api[_-]?key|key|steamid|private[_-]?key|session(?:[_-]?id)?|cookie|set-cookie|auth|[a-z][a-z0-9_-]*?(?:token|password|passwd|pwd|passphrase|secret|api[_-]?key|private[_-]?key|session(?:[_-]?id)?|cookie|auth)|auth token|user password|api key|private key|client secret|access token|refresh token|session id)"\s*:\s*")[^"]*(")"""
    )

    private val singleQuotedSecret = Regex(
        """(?i)('(?:token|password|passwd|pwd|passphrase|secret|api[_-]?key|key|steamid|private[_-]?key|session(?:[_-]?id)?|cookie|auth|[a-z][a-z0-9_-]*?(?:token|password|passwd|pwd|passphrase|secret|api[_-]?key|private[_-]?key|session(?:[_-]?id)?|cookie|auth)|auth token|user password|api key|private key|client secret|access token|refresh token|session id)'\s*:\s*')[^']*(')"""
    )

    // Password/secret fields, whose unquoted values may be a
    // multiword passphrase (password: correct horse battery
    // staple): the value runs over following plain words, stopping
    // before another key=value field or a delimiter. This can
    // over-redact the rest of a sentence after such a field;
    // that is the safe direction for a crash report.
    private val phraseSecret = Regex(
        """(?i)\b(password|passwd|pwd|passphrase|secret|[a-z][a-z0-9_-]*?(?:password|passwd|pwd|passphrase|secret)|user password|client secret|api key|auth token|access token|refresh token|private key|session id)(\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;&}\]]+(?:[ \t]+[A-Za-z0-9][A-Za-z0-9'\-]*\b)*)"""
    )

    // Other token-like fields: authToken=value, token: value,
    // ?api_key=value&... The value is a single token and stops at
    // whitespace or a delimiter so surrounding text and later
    // query parameters survive.
    // Bare key= is included: Steam's Web API puts its key in the
    // query string as ?key=<32 hex>&steamid=<id>, which neither
    // api_key nor the old 40+ hex rule caught. \b keeps monkey=
    // and tokenizer= untouched.
    private val kvSecret = Regex(
        """(?i)\b(access_token|refresh_token|id_token|auth_token|token|client_secret|api[_-]?key|key|steamid|private[_-]?key|session(?:[_-]?id)?|cookie|set-cookie|auth|[a-z][a-z0-9_-]*?(?:token|api[_-]?key|private[_-]?key|session(?:[_-]?id)?|cookie|auth)|auth token|api key|private key|access token|refresh token|session id)(\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;&}\]]+)"""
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
    // chars, a Steam Web API key is 32; a bare one in a trace is
    // a leaked credential, not diagnostics). 32+ also catches a
    // git SHA / MD5 in a message — an acceptable loss for a
    // crash report.
    private val jwt = Regex(
        """\beyJ[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\b"""
    )
    private val longHex = Regex("""\b[0-9a-fA-F]{32,}\b""")

    // Redacts password/secret fields, whose values may be
    // multiword passphrases. A plain regex would also swallow the
    // name of a following field ("password: correct horse
    // apiKey=..." — apiKey looks like another passphrase word),
    // leaving its value behind, so a match whose last word is
    // immediately followed by '=' or ':' is trimmed back to
    // before that word and scanning resumes there, letting the
    // following field be scrubbed in its own right. Mirrors
    // scrubPhraseSecrets in the server.
    private fun scrubPhraseSecrets(text: String): String {
        val out = StringBuilder()
        var rest = text
        while (true) {
            val match = phraseSecret.find(rest) ?: break
            var end = match.range.last + 1
            val value = match.groupValues[3]
            if (!value.startsWith("\"") && !value.startsWith("'") &&
                end < rest.length && (rest[end] == '=' || rest[end] == ':')
            ) {
                val cut = value.lastIndexOfAny(charArrayOf(' ', '\t'))
                if (cut > 0) {
                    end = match.groups[3]!!.range.first + cut
                }
            }
            out.append(rest.substring(0, match.range.first))
            out.append(match.groupValues[1])
            out.append(match.groupValues[2])
            out.append("[redacted]")
            rest = rest.substring(end)
        }
        out.append(rest)
        return out.toString()
    }

    fun scrub(text: String): String {
        var s = text
        s = urlCreds.replace(s, "$1[redacted]@")
        s = authHeader.replace(s, "$1[redacted]")
        s = bearer.replace(s, "Bearer [redacted]")
        s = quotedSecret.replace(s, "$1[redacted]$2")
        s = singleQuotedSecret.replace(s, "$1[redacted]$2")
        s = scrubPhraseSecrets(s)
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

// SPDX-License-Identifier: GPL-3.0-only
package api

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Maisie-the-cat/agentic/server/internal/models"
)

// Opt-in local crash reporting.
//
// The Android client only uploads a queued crash report when the
// user has turned crash reporting on (default off), and only to
// this server — the user's own machine. There is no third-party
// crash service. These endpoints are the whole "reports section":
// authenticated create/list/read/delete, nothing else reads them,
// and they are deliberately not part of export/import (an inventory
// export must not silently carry crash reports with it, and an
// import must not delete or resurrect them).
//
// Privacy is defence in depth: the client scrubs before queueing,
// and the server scrubs again here before storage, so recognised
// shapes of token, password, credentialed URL, home-directory
// path and email address are redacted even if a buggy or hostile
// client sends one in a stack trace. Scrubbing is pattern-based
// and cannot be perfect —
// an exception message that embeds personal data in some other
// shape can still get through — which is why reporting is opt-in,
// reports are deletable, and retention is bounded (below).

const (
	// Body cap for POST /crash-reports. A stack trace is capped
	// well below the general 1 MiB JSON limit: crash reports are
	// small, and a tight cap bounds what one request can store.
	maxCrashReportBytes = 128 << 10
	maxStackTraceRunes  = 32768
	// Retention: reports older than this (by server receipt time)
	// are pruned, and at most this many are kept, newest first.
	// Pruning runs on create and at most hourly on reads (reads
	// filter expired/overflow rows in the query instead of issuing
	// a DELETE per GET); there is no background sweeper, so a
	// report can outlive 90 days if nobody touches the endpoints.
	crashReportRetention = 90 * 24 * time.Hour
	maxCrashReportsKept  = 500
	// Upload rate limit per source IP (authenticated requests
	// only; the auth middleware runs first). Generous enough to
	// drain a full client queue after a crash loop, tight enough
	// that a token holder cannot flood the table — retention
	// bounds storage anyway, this bounds churn.
	crashUploadLimit  = 30
	crashUploadWindow = time.Hour
)

// crashUploadLimiter is a sliding-window limiter for crash-report
// uploads, keyed by client IP (same identification as the auth
// limiter, trusted proxies included).
type crashUploadLimiter struct {
	mu      sync.Mutex
	uploads map[string][]time.Time
}

const crashLimiterMaxEntries = 4096

// allow records an upload attempt and reports whether it is within
// the limit. When it returns false, retryAfter is how long until
// the oldest upload in the window ages out. Attempts that turn out
// to be invalid, or replays of an already-stored report, are
// refunded (see refund) so they do not count against the limit.
func (l *crashUploadLimiter) allow(ip string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.uploads == nil {
		l.uploads = map[string][]time.Time{}
	}
	if _, ok := l.uploads[ip]; !ok && len(l.uploads) >= crashLimiterMaxEntries {
		// Bound memory under address churn: drop expired entries,
		// and if still full refuse the new address rather than
		// growing without limit (uploads are authenticated, so a
		// full map means abuse or a very large LAN).
		for k := range l.uploads {
			l.pruneLocked(k, now)
		}
		if len(l.uploads) >= crashLimiterMaxEntries {
			return false, crashUploadWindow
		}
	}
	l.pruneLocked(ip, now)
	if len(l.uploads[ip]) >= crashUploadLimit {
		oldest := l.uploads[ip][0]
		retry := crashUploadWindow - now.Sub(oldest)
		if retry < time.Second {
			retry = time.Second
		}
		return false, retry
	}
	l.uploads[ip] = append(l.uploads[ip], now)
	return true, 0
}

// refund returns one previously recorded upload slot. Invalid
// requests and replays of an already-stored report store nothing
// new, so they must not burn the uploader's quota: a client
// retrying after a lost response, or fixing a malformed report,
// would otherwise lock itself out for the rest of the window.
func (l *crashUploadLimiter) refund(ip string, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	uploads := l.uploads[ip]
	for i := len(uploads) - 1; i >= 0; i-- {
		if uploads[i].Equal(at) {
			uploads = append(uploads[:i], uploads[i+1:]...)
			break
		}
	}
	if len(uploads) == 0 {
		delete(l.uploads, ip)
		return
	}
	l.uploads[ip] = uploads
}

func (l *crashUploadLimiter) pruneLocked(ip string, now time.Time) {
	cutoff := now.Add(-crashUploadWindow)
	kept := l.uploads[ip][:0]
	for _, t := range l.uploads[ip] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(l.uploads, ip)
		return
	}
	l.uploads[ip] = kept
}

func (s *Server) crashLimiter() *crashUploadLimiter {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.crashUploads == nil {
		s.crashUploads = &crashUploadLimiter{}
	}
	return s.crashUploads
}

// --- scrubbing ---------------------------------------------------
//
// The same rules run on the client before queueing
// (CrashScrubber.kt); keep the two in step. Order matters:
// credentialed URLs and Authorization headers first, then quoted
// JSON-style secrets, then key=value secrets, then paths, emails
// and bare token-shaped strings.

var (
	// scheme://user:pass@host -> scheme://[redacted]@host
	crashURLCredsRe = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.\-]*://)[^/\s@:?#]+(?::[^/\s@?#]*)?@`)
	// Authorization: <scheme> <credentials> — redact to end of
	// line, whatever the scheme. (Previously only Bearer/Basic
	// were consumed, so "Authorization: Token abc" left abc.)
	crashAuthHeaderRe = regexp.MustCompile(`(?i)\b((?:proxy-)?authorization\s*[:=]\s*)[^\r\n]+`)
	crashBearerRe     = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=\-]{4,}`)
	// "token": "value" (JSON-style, quoted key and value). Keys
	// include camelCase/compound forms (authToken, userPassword,
	// myDbPassword) and multiword forms ("user password"): a bare
	// \btoken\b would miss every one of those.
	crashQuotedSecretRe       = regexp.MustCompile(`(?i)("(?:authorization|proxy-authorization|token|password|passwd|pwd|passphrase|secret|api[_-]?key|key|steamid|private[_-]?key|session(?:[_-]?id)?|cookie|set-cookie|auth|[a-z][a-z0-9_-]*?(?:token|password|passwd|pwd|passphrase|secret|api[_-]?key|private[_-]?key|session(?:[_-]?id)?|cookie|auth)|auth token|user password|api key|private key|client secret|access token|refresh token|session id)"\s*:\s*")[^"]*(")`)
	crashSingleQuotedSecretRe = regexp.MustCompile(`(?i)('(?:authorization|proxy-authorization|token|password|passwd|pwd|passphrase|secret|api[_-]?key|key|steamid|private[_-]?key|session(?:[_-]?id)?|cookie|auth|[a-z][a-z0-9_-]*?(?:token|password|passwd|pwd|passphrase|secret|api[_-]?key|private[_-]?key|session(?:[_-]?id)?|cookie|auth)|auth token|user password|api key|private key|client secret|access token|refresh token|session id)'\s*:\s*')[^']*(')`)
	// Password/secret fields, whose unquoted values may be a
	// multiword passphrase (password: correct horse battery
	// staple): the value runs over following plain words, stopping
	// before another key=value field or a delimiter. This can
	// over-redact the rest of a sentence after such a field;
	// that is the safe direction for a crash report.
	crashPhraseSecretRe = regexp.MustCompile(`(?i)\b(password|passwd|pwd|passphrase|secret|[a-z][a-z0-9_-]*?(?:password|passwd|pwd|passphrase|secret)|user password|client secret|api key|auth token|access token|refresh token|private key|session id)(\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;&}\]]+(?:[ \t]+[A-Za-z0-9][A-Za-z0-9'\-]*\b)*)`)
	// Other token-like fields: authToken=value, token: value,
	// ?api_key=value&... The value is a single token and stops at
	// whitespace or a delimiter so surrounding text and later
	// query parameters survive.
	crashKVSecretRe = regexp.MustCompile(`(?i)\b(access_token|refresh_token|id_token|auth_token|token|client_secret|api[_-]?key|key|steamid|private[_-]?key|session(?:[_-]?id)?|cookie|set-cookie|auth|[a-z][a-z0-9_-]*?(?:token|api[_-]?key|private[_-]?key|session(?:[_-]?id)?|cookie|auth)|auth token|api key|private key|access token|refresh token|session id)(\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;&}\]]+)`)
	// /home/<user>/..., /Users/<user>/..., C:\Users\<user>\...
	crashHomePathRe    = regexp.MustCompile(`(?i)(/(?:home|Users)/)[^/\s:'"]+`)
	crashWinHomePathRe = regexp.MustCompile(`(?i)([a-z]:\\Users\\)[^\\\s:'"]+`)
	// Android shared storage: filenames there are personal data.
	crashSharedStorageRe = regexp.MustCompile(`(?i)(/storage/emulated/\d+/|/sdcard/)[^\s:'"]*`)
	crashEmailRe         = regexp.MustCompile(`\b[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}\b`)
	// JWTs and long hex strings (the agentic token is 48 hex
	// chars, a Steam Web API key is 32; a bare one in a trace is a leaked credential, not
	// diagnostics). 32+ also catches a git SHA/MD5 in a message —
	// an acceptable loss for a crash report.
	crashJWTRe     = regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\b`)
	crashLongHexRe = regexp.MustCompile(`\b[0-9a-fA-F]{32,}\b`)
	// One-time codes / PINs as key=value.
	crashOTPRe = regexp.MustCompile(`(?i)\b(otp|pin|one[_-]?time[_-]?code|verification[_-]?code|2fa[_-]?code)(\s*[:=]\s*)\S+`)
	// Payment-card-shaped digit runs (13-19 digits, optional
	// space/dash grouping).
	crashCardRe = regexp.MustCompile(`\b(?:\d[ -]?){12,18}\d\b`)
	// UNC paths \\\\server\\share\\...
	crashUNCPathRe = regexp.MustCompile(`\\\\[^\s:'"\\]+\\[^\s:'"\\]+`)
)

// scrubPhraseSecrets redacts password/secret fields, whose values
// may be multiword passphrases. A plain regex would also swallow
// the name of a following field ("password: correct horse
// apiKey=..." — apiKey looks like another passphrase word), leaving
// its value behind, so a match whose last word is immediately
// followed by '=' or ':' is trimmed back to before that word and
// scanning resumes there, letting the following field be scrubbed
// in its own right.
func scrubPhraseSecrets(s string) string {
	var b strings.Builder
	for {
		loc := crashPhraseSecretRe.FindStringSubmatchIndex(s)
		if loc == nil {
			b.WriteString(s)
			return b.String()
		}
		end := loc[1]
		value := s[loc[6]:loc[7]]
		if !strings.HasPrefix(value, `"`) && !strings.HasPrefix(value, "'") &&
			end < len(s) && (s[end] == '=' || s[end] == ':') {
			if cut := strings.LastIndexAny(value, " \t"); cut > 0 {
				end = loc[6] + cut
			}
		}
		b.WriteString(s[:loc[0]])
		b.WriteString(s[loc[2]:loc[3]]) // key
		b.WriteString(s[loc[4]:loc[5]]) // separator
		b.WriteString("[redacted]")
		s = s[end:]
	}
}

// scrubCrashText redacts recognised credential-shaped and
// personal substrings. It is applied to every text field before
// storage.
func scrubCrashText(s string) string {
	s = crashURLCredsRe.ReplaceAllString(s, `${1}[redacted]@`)
	s = crashAuthHeaderRe.ReplaceAllString(s, `${1}[redacted]`)
	s = crashBearerRe.ReplaceAllString(s, `Bearer [redacted]`)
	s = crashQuotedSecretRe.ReplaceAllString(s, `${1}[redacted]${2}`)
	s = crashSingleQuotedSecretRe.ReplaceAllString(s, `${1}[redacted]${2}`)
	s = scrubPhraseSecrets(s)
	s = crashKVSecretRe.ReplaceAllString(s, `${1}${2}[redacted]`)
	s = crashHomePathRe.ReplaceAllString(s, `${1}[redacted]`)
	s = crashWinHomePathRe.ReplaceAllString(s, `${1}[redacted]`)
	s = crashSharedStorageRe.ReplaceAllString(s, `${1}[redacted]`)
	s = crashEmailRe.ReplaceAllString(s, `[redacted-email]`)
	s = crashJWTRe.ReplaceAllString(s, `[redacted]`)
	s = crashLongHexRe.ReplaceAllString(s, `[redacted]`)
	s = crashOTPRe.ReplaceAllString(s, `${1}${2}[redacted]`)
	s = crashUNCPathRe.ReplaceAllString(s, `\\[redacted]`)
	s = crashCardRe.ReplaceAllString(s, `[redacted]`)
	return s
}

// stripControls removes control characters (keeping \n and \t in
// stack traces) so a report cannot smuggle terminal escapes into
// whatever later displays it.
func stripControls(s string, keepNewlines bool) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' || (keepNewlines && (r == '\n' || r == '\r')) {
			return r
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

func scrubCrashField(s string) string {
	return strings.TrimSpace(stripControls(scrubCrashText(s), false))
}

// validateCrashReport scrubs in place and returns an error message,
// or "" if the report may be stored.
func validateCrashReport(in *models.CrashReportInput, nowT time.Time) string {
	in.ClientReportID = strings.TrimSpace(in.ClientReportID)
	in.AppVersion = scrubCrashField(in.AppVersion)
	in.AndroidVersion = scrubCrashField(in.AndroidVersion)
	in.DeviceModel = scrubCrashField(in.DeviceModel)
	in.ExceptionType = scrubCrashField(in.ExceptionType)
	in.StackTrace = strings.TrimSpace(stripControls(scrubCrashText(in.StackTrace), true))
	in.OccurredAt = strings.TrimSpace(in.OccurredAt)

	if in.StackTrace == "" {
		return "stack_trace is required"
	}
	if utf8.RuneCountInString(in.StackTrace) > maxStackTraceRunes {
		return fmt.Sprintf("stack_trace must be at most %d characters", maxStackTraceRunes)
	}
	for _, c := range []struct {
		f, v string
		max  int
	}{
		{"app_version", in.AppVersion, 100},
		{"android_version", in.AndroidVersion, 100},
		{"device_model", in.DeviceModel, 200},
		{"exception_type", in.ExceptionType, 200},
	} {
		if msg := checkLen(c.f, c.v, c.max); msg != "" {
			return msg
		}
	}
	if in.ClientReportID != "" {
		// Real clients send a UUID. Short guessable ids would let
		// another principal replay (and read back) someone else's
		// report, so require enough entropy-bearing length.
		if len(in.ClientReportID) < 16 || len(in.ClientReportID) > 64 {
			return "client_report_id must be 16-64 characters"
		}
		for _, r := range in.ClientReportID {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' ||
				r >= '0' && r <= '9' || r == '-' || r == '_') {
				return "client_report_id must contain only letters, digits, '-' and '_'"
			}
		}
	}
	if in.OccurredAt == "" {
		return "occurred_at is required"
	}
	occurred, err := time.Parse(time.RFC3339, in.OccurredAt)
	if err != nil {
		return "occurred_at must be RFC3339"
	}
	// A device clock can be wrong; accept a day of skew, reject
	// nonsense that would corrupt retention/sorting. The stored
	// value is normalised to UTC.
	if occurred.After(nowT.Add(24 * time.Hour)) {
		return "occurred_at must not be more than 24 hours in the future"
	}
	if occurred.Year() < 2020 {
		return "occurred_at is implausibly old"
	}
	in.OccurredAt = occurred.UTC().Format(time.RFC3339)
	return ""
}

// pruneCrashReports enforces retention: nothing older than
// crashReportRetention by receipt time, at most
// maxCrashReportsKept newest. Runs inside the caller's transaction
// when q is a *sql.Tx.
func pruneCrashReports(ctx context.Context, q querier, nowT time.Time) error {
	cutoff := nowT.Add(-crashReportRetention).Format(time.RFC3339)
	if _, err := q.ExecContext(ctx,
		`DELETE FROM crash_reports WHERE created_at < ?`, cutoff); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx,
		`DELETE FROM crash_reports WHERE id NOT IN
		   (SELECT id FROM crash_reports ORDER BY created_at DESC, id DESC LIMIT ?)`,
		maxCrashReportsKept)
	return err
}

// maybePruneCrashReports prunes at most once an hour per server
// on read paths. Create always prunes (it is already writing).
func (s *Server) maybePruneCrashReports(ctx context.Context, nowT time.Time) {
	s.mu.Lock()
	if nowT.Sub(s.lastCrashPrune) < time.Hour {
		s.mu.Unlock()
		return
	}
	s.lastCrashPrune = nowT
	s.mu.Unlock()
	if err := pruneCrashReports(ctx, s.DB, nowT); err != nil {
		s.logger().Warn("pruning crash reports failed", "err", err)
	}
}

// unscopedReportID strips the internal principal scope prefix.
func unscopedReportID(id string) string {
	if i := strings.Index(id, ":"); i > 0 && id[0] == 'p' {
		return id[i+1:]
	}
	return id
}

func scanCrashReport(row interface{ Scan(...any) error }) (*models.CrashReport, error) {
	var r models.CrashReport
	err := row.Scan(&r.ID, &r.ClientReportID, &r.OccurredAt, &r.CreatedAt,
		&r.AppVersion, &r.AndroidVersion, &r.DeviceModel,
		&r.ExceptionType, &r.StackTrace)
	if err != nil {
		return nil, err
	}
	r.ClientReportID = unscopedReportID(r.ClientReportID)
	return &r, nil
}

func (s *Server) createCrashReport(w http.ResponseWriter, r *http.Request) {
	limiter := s.crashLimiter()
	ip := s.clientIP(r)
	attemptAt := time.Now()
	if ok, retry := limiter.allow(ip, attemptAt); !ok {
		seconds := int(retry.Seconds())
		if seconds < 1 {
			seconds = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		writeErr(w, http.StatusTooManyRequests, "rate_limited",
			"too many crash report uploads; retry later")
		return
	}
	var in models.CrashReportInput
	if !decodeJSONLimit(w, r, &in, maxCrashReportBytes) {
		limiter.refund(ip, attemptAt) // invalid: stored nothing
		return
	}
	nowT := time.Now().UTC()
	if msg := validateCrashReport(&in, nowT); msg != "" {
		limiter.refund(ip, attemptAt) // invalid: stored nothing
		writeErr(w, http.StatusBadRequest, "validation", msg)
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	// Prune BEFORE the insert/replay lookup: pruning afterwards
	// could delete the very report a replay is about to return,
	// answering 200 for a report that no longer exists. An expired
	// replay target is pruned here and then re-inserted as new.
	if err := pruneCrashReports(ctx, tx, nowT); err != nil {
		s.fail(w, err)
		return
	}
	// client_report_id makes a retried upload (response lost after
	// the server stored it) return the original report instead of
	// a duplicate. The stored id is scoped to the uploading
	// principal, so another household member replaying the same
	// client id inserts their own report and never reads back
	// someone else's. The partial unique index only covers
	// non-empty ids, so reports without one always insert.
	storedReportID := in.ClientReportID
	if storedReportID != "" {
		storedReportID = fmt.Sprintf("p%d:%s", principalFrom(ctx).ID, storedReportID)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO crash_reports(client_report_id, occurred_at, created_at,
		   app_version, android_version, device_model, exception_type, stack_trace)
		 VALUES(?,?,?,?,?,?,?,?)
		 ON CONFLICT(client_report_id) WHERE client_report_id <> '' DO NOTHING`,
		storedReportID, in.OccurredAt, nowT.Format(time.RFC3339),
		in.AppVersion, in.AndroidVersion, in.DeviceModel,
		in.ExceptionType, in.StackTrace)
	if err != nil {
		s.fail(w, err)
		return
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		s.fail(w, err)
		return
	}
	var report *models.CrashReport
	if inserted > 0 {
		id, err := res.LastInsertId()
		if err != nil {
			s.fail(w, err)
			return
		}
		report = &models.CrashReport{
			ID: id, ClientReportID: in.ClientReportID,
			OccurredAt: in.OccurredAt, CreatedAt: nowT.Format(time.RFC3339),
			AppVersion: in.AppVersion, AndroidVersion: in.AndroidVersion,
			DeviceModel: in.DeviceModel, ExceptionType: in.ExceptionType,
			StackTrace: in.StackTrace,
		}
	} else {
		report, err = scanCrashReport(tx.QueryRowContext(ctx,
			`SELECT id, client_report_id, occurred_at, created_at,
			        app_version, android_version, device_model, exception_type, stack_trace
			 FROM crash_reports WHERE client_report_id=?`,
			storedReportID))
		if err != nil {
			s.fail(w, err)
			return
		}
		report.ClientReportID = in.ClientReportID
	}
	if inserted > 0 {
		// Enforce the count cap for the row just added. A replay
		// adds nothing and must not prune (it could delete the
		// replayed report itself).
		if err := pruneCrashReports(ctx, tx, nowT); err != nil {
			s.fail(w, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	status := http.StatusCreated
	if inserted == 0 {
		// Replay of an already-stored report: nothing new was
		// stored, so it does not count against the upload limit.
		limiter.refund(ip, attemptAt)
		status = http.StatusOK
	}
	writeJSON(w, status, report)
}

func (s *Server) listCrashReports(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	limit, offset, msg := crashListPaging(r)
	if msg != "" {
		writeErr(w, http.StatusBadRequest, "validation", msg)
		return
	}
	ctx := r.Context()
	nowT := time.Now().UTC()
	s.maybePruneCrashReports(ctx, nowT)
	cutoff := nowT.Add(-crashReportRetention).Format(time.RFC3339)
	var total int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM (SELECT id FROM crash_reports
		 WHERE created_at >= ? ORDER BY created_at DESC, id DESC LIMIT ?)`,
		cutoff, maxCrashReportsKept).Scan(&total); err != nil {
		s.fail(w, err)
		return
	}
	// Summaries omit stack_trace: a list page must not ship
	// hundreds of traces. GET one report for the full text.
	// Same retained set as total/get-by-id (newest
	// maxCrashReportsKept within retention): paging past the cap
	// previously returned reports total excluded and get 404'd.
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, client_report_id, occurred_at, created_at, app_version,
		        android_version, device_model, exception_type
		 FROM crash_reports WHERE created_at >= ?
		   AND id IN (SELECT id FROM crash_reports WHERE created_at >= ?
		              ORDER BY created_at DESC, id DESC LIMIT ?)
		 ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`,
		cutoff, cutoff, maxCrashReportsKept, limit, offset)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer rows.Close()
	out := []models.CrashReportSummary{}
	for rows.Next() {
		var sum models.CrashReportSummary
		if err := rows.Scan(&sum.ID, &sum.ClientReportID, &sum.OccurredAt,
			&sum.CreatedAt, &sum.AppVersion, &sum.AndroidVersion,
			&sum.DeviceModel, &sum.ExceptionType); err != nil {
			s.fail(w, err)
			return
		}
		sum.ClientReportID = unscopedReportID(sum.ClientReportID)
		out = append(out, sum)
	}
	if err := rows.Err(); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"crash_reports": out, "total": total,
		"limit": limit, "offset": offset,
		"has_more": offset+len(out) < total,
	})
}

func crashListPaging(r *http.Request) (limit, offset int, msg string) {
	limit, offset = 50, 0
	q := r.URL.Query()
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return 0, 0, "limit must be a positive integer"
		}
		limit = min(n, maxCrashReportsKept)
	}
	if v := q.Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > maxOffset {
			return 0, 0, "offset must be between 0 and 1000000"
		}
		offset = n
	}
	return limit, offset, ""
}

func (s *Server) getCrashReport(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusNotFound, "not_found", "resource not found")
		return
	}
	// An expired or over-cap report must not stay readable by
	// direct id: filter in the query (no DELETE per read) and
	// prune at most hourly.
	nowT := time.Now().UTC()
	s.maybePruneCrashReports(r.Context(), nowT)
	cutoff := nowT.Add(-crashReportRetention).Format(time.RFC3339)
	report, err := scanCrashReport(s.DB.QueryRowContext(r.Context(),
		`SELECT id, client_report_id, occurred_at, created_at,
		        app_version, android_version, device_model, exception_type, stack_trace
		 FROM crash_reports WHERE id=? AND created_at >= ?
		   AND id IN (SELECT id FROM crash_reports
		              ORDER BY created_at DESC, id DESC LIMIT ?)`,
		id, cutoff, maxCrashReportsKept))
	if err == sql.ErrNoRows {
		writeErr(w, http.StatusNotFound, "not_found", "resource not found")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (s *Server) deleteCrashReport(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusNotFound, "not_found", "resource not found")
		return
	}
	res, err := s.DB.ExecContext(r.Context(),
		`DELETE FROM crash_reports WHERE id=?`, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err != nil {
			s.fail(w, err)
			return
		}
		writeErr(w, http.StatusNotFound, "not_found", "resource not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

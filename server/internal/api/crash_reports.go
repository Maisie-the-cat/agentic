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
// and the server scrubs again here before storage, so a buggy or
// hostile client cannot get a token, password, credentialed URL,
// home-directory path or email address stored by sending one in a
// stack trace. Scrubbing is pattern-based and cannot be perfect —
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
	// Pruning is opportunistic — on report create and list —
	// rather than a background sweeper; there is no timer in the
	// server, so a report can outlive 90 days if nobody touches
	// the reports endpoints, but it is deleted on next access.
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
// the oldest upload in the window ages out.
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
	// Authorization: Bearer xxx / Authorization=Basic xxx
	crashAuthHeaderRe = regexp.MustCompile(`(?i)\b(authorization\s*[:=]\s*)(?:bearer|basic)?\s*\S+`)
	crashBearerRe     = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=\-]{4,}`)
	// "token": "value" (JSON-style, quoted key and value)
	crashQuotedSecretRe = regexp.MustCompile(`(?i)("(?:access_token|refresh_token|id_token|auth_token|token|password|passwd|pwd|secret|client_secret|api[_-]?key|session|cookie)"\s*:\s*")[^"]*(")`)
	// token=value, password: value, ?api_key=value&... The value
	// stops at whitespace or a delimiter so surrounding text and
	// later query parameters survive.
	crashKVSecretRe = regexp.MustCompile(`(?i)\b(access_token|refresh_token|id_token|auth_token|token|password|passwd|pwd|secret|client_secret|api[_-]?key|session|cookie|set-cookie)(\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;&}\]]+)`)
	// /home/<user>/..., /Users/<user>/..., C:\Users\<user>\...
	crashHomePathRe    = regexp.MustCompile(`(?i)(/(?:home|Users)/)[^/\s:'"]+`)
	crashWinHomePathRe = regexp.MustCompile(`(?i)([a-z]:\\Users\\)[^\\\s:'"]+`)
	// Android shared storage: filenames there are personal data.
	crashSharedStorageRe = regexp.MustCompile(`(?i)(/storage/emulated/\d+/|/sdcard/)[^\s:'"]*`)
	crashEmailRe         = regexp.MustCompile(`\b[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}\b`)
	// JWTs and long hex strings (the agentic token is 48 hex
	// chars; a bare one in a trace is a leaked credential, not
	// diagnostics). 40+ also catches a git SHA in a message —
	// an acceptable loss for a crash report.
	crashJWTRe     = regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\b`)
	crashLongHexRe = regexp.MustCompile(`\b[0-9a-fA-F]{40,}\b`)
)

// scrubCrashText redacts credential-shaped and personal substrings.
// It is applied to every text field before storage.
func scrubCrashText(s string) string {
	s = crashURLCredsRe.ReplaceAllString(s, `${1}[redacted]@`)
	s = crashAuthHeaderRe.ReplaceAllString(s, `${1}[redacted]`)
	s = crashBearerRe.ReplaceAllString(s, `Bearer [redacted]`)
	s = crashQuotedSecretRe.ReplaceAllString(s, `${1}[redacted]${2}`)
	s = crashKVSecretRe.ReplaceAllString(s, `${1}${2}[redacted]`)
	s = crashHomePathRe.ReplaceAllString(s, `${1}[redacted]`)
	s = crashWinHomePathRe.ReplaceAllString(s, `${1}[redacted]`)
	s = crashSharedStorageRe.ReplaceAllString(s, `${1}[redacted]`)
	s = crashEmailRe.ReplaceAllString(s, `[redacted-email]`)
	s = crashJWTRe.ReplaceAllString(s, `[redacted]`)
	s = crashLongHexRe.ReplaceAllString(s, `[redacted]`)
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
		if len(in.ClientReportID) > 64 {
			return "client_report_id must be at most 64 characters"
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

const crashReportColumns = `id, client_report_id, occurred_at, created_at,
	app_version, android_version, device_model, exception_type, stack_trace`

func scanCrashReport(row interface{ Scan(...any) error }) (*models.CrashReport, error) {
	var r models.CrashReport
	err := row.Scan(&r.ID, &r.ClientReportID, &r.OccurredAt, &r.CreatedAt,
		&r.AppVersion, &r.AndroidVersion, &r.DeviceModel,
		&r.ExceptionType, &r.StackTrace)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *Server) createCrashReport(w http.ResponseWriter, r *http.Request) {
	if ok, retry := s.crashLimiter().allow(s.clientIP(r), time.Now()); !ok {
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
		return
	}
	nowT := time.Now().UTC()
	if msg := validateCrashReport(&in, nowT); msg != "" {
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
	// client_report_id makes a retried upload (response lost after
	// the server stored it) return the original report instead of
	// a duplicate. The partial unique index only covers non-empty
	// ids, so reports without one always insert.
	res, err := tx.ExecContext(ctx,
		`INSERT INTO crash_reports(client_report_id, occurred_at, created_at,
		   app_version, android_version, device_model, exception_type, stack_trace)
		 VALUES(?,?,?,?,?,?,?,?)
		 ON CONFLICT(client_report_id) WHERE client_report_id <> '' DO NOTHING`,
		in.ClientReportID, in.OccurredAt, nowT.Format(time.RFC3339),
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
			`SELECT `+crashReportColumns+` FROM crash_reports WHERE client_report_id=?`,
			in.ClientReportID))
		if err != nil {
			s.fail(w, err)
			return
		}
	}
	if err := pruneCrashReports(ctx, tx, nowT); err != nil {
		s.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	status := http.StatusCreated
	if inserted == 0 {
		status = http.StatusOK // replay of an already-stored report
	}
	writeJSON(w, status, report)
}

func (s *Server) listCrashReports(w http.ResponseWriter, r *http.Request) {
	limit, offset, msg := crashListPaging(r)
	if msg != "" {
		writeErr(w, http.StatusBadRequest, "validation", msg)
		return
	}
	ctx := r.Context()
	// Opportunistic retention (see crashReportRetention). A prune
	// failure must not hide the reports that exist, so log and
	// continue rather than failing the list.
	if err := pruneCrashReports(ctx, s.DB, time.Now().UTC()); err != nil {
		s.logger().Warn("pruning crash reports failed", "err", err)
	}
	var total int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM crash_reports`).Scan(&total); err != nil {
		s.fail(w, err)
		return
	}
	// Summaries omit stack_trace: a list page must not ship
	// hundreds of traces. GET one report for the full text.
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, client_report_id, occurred_at, created_at, app_version,
		        android_version, device_model, exception_type
		 FROM crash_reports ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`,
		limit, offset)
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
		out = append(out, sum)
	}
	if err := rows.Err(); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"crash_reports": out, "total": total,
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
	id, ok := pathID(r)
	if !ok {
		writeErr(w, http.StatusNotFound, "not_found", "resource not found")
		return
	}
	report, err := scanCrashReport(s.DB.QueryRowContext(r.Context(),
		`SELECT `+crashReportColumns+` FROM crash_reports WHERE id=?`, id))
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

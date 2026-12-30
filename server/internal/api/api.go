// Package api implements the /api/v1 HTTP API.
package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Maisie-the-cat/agentic/server/internal/auth"
	"github.com/Maisie-the-cat/agentic/server/internal/db"
	"github.com/Maisie-the-cat/agentic/server/internal/models"
)

const (
	maxJSONBytes    = 1 << 20
	maxImportBytes  = 32 << 20
	maxPhotoBytes   = 10 << 20
	maxPhotosPerItm = 100
	maxPhotoPixels  = 60_000_000 // decompression-bomb guard for clients
	maxImportRows   = 100_000    // per-section import row cap (see export warning)
	// Total inventory caps. They match the import/export row cap so
	// a server at the cap still produces a row-wise re-importable
	// export (the 32 MiB byte cap can still be exceeded by large
	// notes), and 100k items/loans/tags/photos is far beyond a
	// household inventory while bounding what one authenticated
	// member can grow the database to. Existing data over a cap
	// (older version, restored backup) stays readable, editable,
	// returnable and deletable; only creating more is refused.
	maxTotalItems  = 100_000
	maxTotalLoans  = 100_000
	maxTotalTags   = 100_000
	maxTotalPhotos = 100_000
	maxPhotoDim    = 20_000
	maxOffset      = 1_000_000
)

var errNotFound = errors.New("not found")

type Server struct {
	DB       *sql.DB
	DataDir  string
	Version  string
	EnvToken string // AGENTIC_TOKEN; if set it overrides the stored hash
	Log      *slog.Logger
	// TrustedProxies lists immediate peers whose X-Forwarded-For may
	// be believed when identifying a client for auth rate limiting.
	// Empty (the default) trusts nobody: X-Forwarded-For is ignored
	// because any direct client could spoof it. Only configure this
	// when a reverse proxy that appends to (or overwrites)
	// X-Forwarded-For is the only way to reach the server; a proxy
	// that passes a client-supplied header through unchanged would
	// let clients evade the limiter by forging addresses.
	TrustedProxies []netip.Prefix
	// BackupInterval/ExportReminderDays drive GET /backup-status
	// due flags; zero means the defaults (24h / 30 days).
	BackupInterval     time.Duration
	ExportReminderDays int

	mu           sync.Mutex
	limiter      *authLimiter
	crashUploads *crashUploadLimiter
	// Throttles for opportunistic DELETEs that used to run on
	// every read/claim (see maybePruneIdempotency/crash pruning).
	lastIdempotencyPrune time.Time
	lastCrashPrune       time.Time
	// Cached unauthenticated health result (see health).
	healthMu      sync.Mutex
	healthAt      time.Time
	healthErr     error
	healthChecked bool
	// Admission semaphores for pool-occupying work (see acquireHeavy).
	exportSem chan struct{}
	importSem chan struct{}
	uploadSem chan struct{}
	syncSem   chan struct{}
	// MaxPhotoTotalBytes caps total stored photo bytes (0 = default).
	MaxPhotoTotalBytes int64
	// MaxTotalItems/Loans/Tags/Photos override the total caps
	// above when positive; zero or negative means the default.
	// They exist for tests and embedding; the shipped binary uses
	// the defaults, which the API documentation states.
	MaxTotalItems  int
	MaxTotalLoans  int
	MaxTotalTags   int
	MaxTotalPhotos int
}

func (s *Server) itemCap() int {
	if s.MaxTotalItems > 0 {
		return s.MaxTotalItems
	}
	return maxTotalItems
}

func (s *Server) loanCap() int {
	if s.MaxTotalLoans > 0 {
		return s.MaxTotalLoans
	}
	return maxTotalLoans
}

func (s *Server) tagCap() int {
	if s.MaxTotalTags > 0 {
		return s.MaxTotalTags
	}
	return maxTotalTags
}

func (s *Server) photoCap() int {
	if s.MaxTotalPhotos > 0 {
		return s.MaxTotalPhotos
	}
	return maxTotalPhotos
}

var errTagQuota = errors.New("tag limit reached")

const defaultMaxPhotoTotalBytes = 10 << 30 // 10 GiB

type heavyHeldKey struct{}

// withHeavyHeld marks ctx as already holding admission for kind, so a
// handler reached through the idempotency middleware (which acquires
// admission before buffering the request body) does not acquire twice.
func withHeavyHeld(ctx context.Context, kind string) context.Context {
	return context.WithValue(ctx, heavyHeldKey{}, kind)
}

// acquireHeavy bounds concurrent pool-occupying operations so a
// few slow exports/imports/uploads cannot take every database
// connection (pool of 4) and starve ordinary requests. Excess
// work waits briefly (without holding a connection) and then
// gets a 503 + Retry-After instead of piling up indefinitely.
// Returns a release func, or nil if admission was refused (the
// error response has already been written).
func (s *Server) acquireHeavy(ctx context.Context, w http.ResponseWriter, kind string) func() {
	if held, _ := ctx.Value(heavyHeldKey{}).(string); held == kind && kind != "" {
		return func() {}
	}
	s.mu.Lock()
	if s.exportSem == nil {
		s.exportSem = make(chan struct{}, 1)
		s.importSem = make(chan struct{}, 1)
		s.uploadSem = make(chan struct{}, 2)
		s.syncSem = make(chan struct{}, 2)
	}
	var sem chan struct{}
	switch kind {
	case "export":
		sem = s.exportSem
	case "import":
		sem = s.importSem
	case "sync":
		sem = s.syncSem
	case "upload":
		sem = s.uploadSem
	default:
		// Unknown kind is a programming error; fail closed rather
		// than silently sharing the upload semaphore.
		s.mu.Unlock()
		writeErr(w, http.StatusInternalServerError, "internal", "internal server error")
		return nil
	}
	s.mu.Unlock()
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	select {
	case sem <- struct{}{}:
		return func() { <-sem }
	case <-ctx.Done():
		return nil
	case <-timer.C:
		w.Header().Set("Retry-After", "5")
		writeErr(w, http.StatusServiceUnavailable, "busy", "another "+kind+" is already in progress; retry shortly")
		return nil
	}
}

// authLimiter throttles failed authentication attempts per source IP.
// The token itself is 192 bits, so this is about blunting probing and
// log spam rather than making guessing infeasible.
type authLimiter struct {
	mu       sync.Mutex
	failures map[string][]time.Time
}

const (
	authFailLimit  = 30
	authFailWindow = time.Minute
	// Hard bound on tracked addresses. Under address churn (or a
	// spoofed-source flood) the map must not grow without limit:
	// expired entries are evicted first, then the entry whose most
	// recent failure is oldest.
	authLimiterMaxEntries = 4096
)

// Failures are tracked under two keys: the source IP alone (so
// rotating guessed tokens cannot evade the limit) and IP+token
// fingerprint (so a success can clear only its own token's
// failures). Previously a success deleted the whole IP bucket: on
// a shared NAT address, one legitimate client's success wiped an
// attacker's accumulated failures from the same address.
func authBucketKeys(ip, fingerprint string) []string {
	if fingerprint == "" {
		return []string{ip}
	}
	return []string{ip, ip + "|" + fingerprint}
}

func (l *authLimiter) limited(ip string, now time.Time, fingerprint ...string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	fp := ""
	if len(fingerprint) > 0 {
		fp = fingerprint[0]
	}
	for _, key := range authBucketKeys(ip, fp) {
		// Checking must not create an entry, or every distinct
		// source address would grow the map.
		if _, ok := l.failures[key]; !ok {
			continue
		}
		l.prune(key, now)
		if len(l.failures[key]) >= authFailLimit {
			return true
		}
	}
	return false
}

func (l *authLimiter) recordFailure(ip string, now time.Time, fingerprint ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fp := ""
	if len(fingerprint) > 0 {
		fp = fingerprint[0]
	}
	for _, key := range authBucketKeys(ip, fp) {
		if _, ok := l.failures[key]; !ok && len(l.failures) >= authLimiterMaxEntries {
			l.evictLocked(now)
		}
		l.prune(key, now)
		if len(l.failures[key]) < authFailLimit {
			l.failures[key] = append(l.failures[key], now)
		}
	}
}

// evictLocked makes room for a new entry: expired entries first,
// then the entry with the oldest most-recent failure.
func (l *authLimiter) evictLocked(now time.Time) {
	for k := range l.failures {
		l.prune(k, now)
		if len(l.failures[k]) == 0 {
			delete(l.failures, k)
		}
	}
	for len(l.failures) >= authLimiterMaxEntries {
		oldestKey := ""
		var oldest time.Time
		for k, ts := range l.failures {
			if len(ts) == 0 {
				oldestKey = k
				break
			}
			if last := ts[len(ts)-1]; oldestKey == "" || last.Before(oldest) {
				oldestKey, oldest = k, last
			}
		}
		if oldestKey == "" {
			return
		}
		delete(l.failures, oldestKey)
	}
}

// recordSuccess clears only the succeeding token's bucket, never
// the shared IP bucket (see authBucketKeys).
func (l *authLimiter) recordSuccess(ip string, fingerprint ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(fingerprint) > 0 && fingerprint[0] != "" {
		delete(l.failures, ip+"|"+fingerprint[0])
	}
}

func (l *authLimiter) prune(ip string, now time.Time) {
	cutoff := now.Add(-authFailWindow)
	kept := l.failures[ip][:0]
	for _, t := range l.failures[ip] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(l.failures, ip)
		return
	}
	l.failures[ip] = kept
}

func (s *Server) authLimiter() *authLimiter {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.limiter == nil {
		s.limiter = &authLimiter{failures: map[string][]time.Time{}}
	}
	return s.limiter
}

// clientIP identifies the client for auth rate limiting. The
// immediate peer is used unless it is a configured trusted proxy,
// in which case X-Forwarded-For is walked right-to-left skipping
// trusted hops and the first untrusted address is the client (the
// address the outermost trusted proxy actually saw; entries a
// client prepends itself are further left and never reached).
// Without a trusted proxy, X-Forwarded-For is ignored entirely:
// there is no proxy in front of this server by default, so the
// header would be spoofable. Behind a shared NAT/proxy many users
// share one address, which is why the limiter is only consulted
// after authentication fails (see middleware): a valid token is
// never locked out by somebody else's failures from the same IP.
func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	peer = peer.Unmap()
	if !s.isTrustedProxy(peer) {
		return peer.String()
	}
	xff := r.Header.Get("X-Forwarded-For")
	if xff == "" {
		return peer.String()
	}
	parts := strings.Split(xff, ",")
	if len(parts) > 32 {
		parts = parts[len(parts)-32:]
	}
	for i := len(parts) - 1; i >= 0; i-- {
		addr, err := netip.ParseAddr(strings.TrimSpace(parts[i]))
		if err != nil {
			// A malformed hop breaks the chain of trust; fall back
			// to the peer rather than believing anything left of it.
			return peer.String()
		}
		addr = addr.Unmap()
		if !s.isTrustedProxy(addr) {
			return addr.String()
		}
	}
	return peer.String()
}

func (s *Server) isTrustedProxy(addr netip.Addr) bool {
	for _, p := range s.TrustedProxies {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func (s *Server) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Handler returns the full HTTP handler (auth + security headers + logging).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.health)
	mux.HandleFunc("GET /api/v1/items", s.listItems)
	mux.HandleFunc("POST /api/v1/items", s.createItem)
	mux.HandleFunc("GET /api/v1/items/{id}", s.getItemHandler)
	mux.HandleFunc("PUT /api/v1/items/{id}", s.updateItem)
	mux.HandleFunc("DELETE /api/v1/items/{id}", s.deleteItem)
	mux.HandleFunc("POST /api/v1/items/{id}/photos", s.uploadPhoto)
	mux.HandleFunc("POST /api/v1/items/{id}/loan", s.createLoan)
	mux.HandleFunc("GET /api/v1/photos/{id}", s.servePhoto)
	mux.HandleFunc("DELETE /api/v1/photos/{id}", s.deletePhoto)
	mux.HandleFunc("GET /api/v1/categories", s.listCategories)
	mux.HandleFunc("POST /api/v1/categories", s.createCategory)
	mux.HandleFunc("PUT /api/v1/categories/{id}", s.updateCategory)
	mux.HandleFunc("DELETE /api/v1/categories/{id}", s.deleteCategory)
	mux.HandleFunc("GET /api/v1/locations", s.listLocations)
	mux.HandleFunc("POST /api/v1/locations", s.createLocation)
	mux.HandleFunc("PUT /api/v1/locations/{id}", s.updateLocation)
	mux.HandleFunc("DELETE /api/v1/locations/{id}", s.deleteLocation)
	mux.HandleFunc("GET /api/v1/tags", s.listTags)
	mux.HandleFunc("POST /api/v1/tags", s.createTag)
	mux.HandleFunc("DELETE /api/v1/tags/{id}", s.deleteTag)
	mux.HandleFunc("GET /api/v1/loans", s.listLoans)
	mux.HandleFunc("POST /api/v1/loans/{id}/return", s.returnLoan)
	mux.HandleFunc("GET /api/v1/stats", s.stats)
	mux.HandleFunc("GET /api/v1/export", s.export)
	mux.HandleFunc("POST /api/v1/import", s.importData)
	mux.HandleFunc("POST /api/v1/crash-reports", s.createCrashReport)
	mux.HandleFunc("GET /api/v1/crash-reports", s.listCrashReports)
	mux.HandleFunc("GET /api/v1/crash-reports/{id}", s.getCrashReport)
	mux.HandleFunc("DELETE /api/v1/crash-reports/{id}", s.deleteCrashReport)
	mux.HandleFunc("GET /api/v1/me", s.me)
	mux.HandleFunc("GET /api/v1/household/users", s.listHouseholdUsers)
	mux.HandleFunc("POST /api/v1/household/users", s.createHouseholdUser)
	mux.HandleFunc("PUT /api/v1/household/users/{id}", s.updateHouseholdUser)
	mux.HandleFunc("DELETE /api/v1/household/users/{id}", s.deleteHouseholdUser)
	mux.HandleFunc("POST /api/v1/household/users/{id}/token", s.rotateHouseholdToken)
	mux.HandleFunc("GET /api/v1/sync", s.syncChanges)
	mux.HandleFunc("GET /api/v1/backup-status", s.backupStatus)
	// Read-only web UI (session-cookie auth inside the handlers;
	// exempt from bearer auth in middleware).
	mux.HandleFunc("GET /{$}", s.webRoot)
	mux.HandleFunc("GET /ui", s.webHome)
	mux.HandleFunc("GET /ui/login", s.webLoginPage)
	mux.HandleFunc("POST /ui/login", s.webLogin)
	mux.HandleFunc("POST /ui/logout", s.webLogout)
	mux.HandleFunc("GET /ui/items/{id}", s.webItem)
	mux.HandleFunc("GET /ui/stats", s.webStats)
	mux.HandleFunc("GET /ui/loans", s.webLoans)
	mux.HandleFunc("GET /ui/photos/{id}", s.webPhoto)
	// Embedded app icon (public; see favicon.go).
	mux.HandleFunc("GET /favicon.ico", s.favicon)
	mux.HandleFunc("GET /favicon.png", s.faviconPNGHandler)
	mux.HandleFunc("GET /apple-touch-icon.png", s.appleTouchIcon)
	// Methodless patterns catch the right path with the wrong method
	// so clients get 405 (with Allow) instead of a misleading 404.
	for path, allow := range map[string]string{
		"/api/v1/health":                     "GET",
		"/api/v1/items":                      "GET, POST",
		"/api/v1/items/{id}":                 "GET, PUT, DELETE",
		"/api/v1/items/{id}/photos":          "POST",
		"/api/v1/items/{id}/loan":            "POST",
		"/api/v1/photos/{id}":                "GET, DELETE",
		"/api/v1/categories":                 "GET, POST",
		"/api/v1/categories/{id}":            "PUT, DELETE",
		"/api/v1/locations":                  "GET, POST",
		"/api/v1/locations/{id}":             "PUT, DELETE",
		"/api/v1/tags":                       "GET, POST",
		"/api/v1/tags/{id}":                  "DELETE",
		"/api/v1/loans":                      "GET",
		"/api/v1/loans/{id}/return":          "POST",
		"/api/v1/stats":                      "GET",
		"/api/v1/export":                     "GET",
		"/api/v1/import":                     "POST",
		"/api/v1/crash-reports":              "GET, POST",
		"/api/v1/crash-reports/{id}":         "GET, DELETE",
		"/api/v1/me":                         "GET",
		"/api/v1/household/users":            "GET, POST",
		"/api/v1/household/users/{id}":       "PUT, DELETE",
		"/api/v1/household/users/{id}/token": "POST",
		"/api/v1/sync":                       "GET",
		"/api/v1/backup-status":              "GET",
		"/favicon.ico":                       "GET",
		"/favicon.png":                       "GET",
		"/apple-touch-icon.png":              "GET",
	} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Allow", allow)
			writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed; use "+allow)
		})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, "not_found", "no such route")
	})
	return s.middleware(mux)
}

// statusWriter records status/bytes and optionally gzips JSON/CSV
// bodies. Photos (already compressed, range-served) are never gzipped.
type statusWriter struct {
	http.ResponseWriter
	status  int
	bytes   int
	gzipOK  bool
	gz      *gzip.Writer
	decided bool
}

func (w *statusWriter) WriteHeader(status int) {
	if w.decided {
		return
	}
	w.decided = true
	w.status = status
	ct := w.Header().Get("Content-Type")
	compressible := strings.HasPrefix(ct, "application/json") || strings.HasPrefix(ct, "text/csv")
	if w.gzipOK && compressible && status != http.StatusNoContent && status != http.StatusNotModified &&
		w.Header().Get("Content-Encoding") == "" {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Del("Content-Length")
		w.gz = gzip.NewWriter(w.ResponseWriter)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.decided {
		w.WriteHeader(http.StatusOK)
	}
	var n int
	var err error
	if w.gz != nil {
		n, err = w.gz.Write(b)
	} else {
		n, err = w.ResponseWriter.Write(b)
	}
	w.bytes += n
	return n, err
}

func (w *statusWriter) finish() {
	if w.gz != nil {
		_ = w.gz.Close()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Flush lets streaming responses (export) push data incrementally
// instead of buffering the whole body in the gzip writer.
func (w *statusWriter) Flush() {
	if !w.decided {
		w.WriteHeader(http.StatusOK)
	}
	if w.gz != nil {
		_ = w.gz.Flush()
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// ReadFrom preserves the sendfile fast path for photo downloads:
// without it, wrapping the ResponseWriter would force every photo
// through a userspace copy. When gzipping, fall back to Write.
func (w *statusWriter) ReadFrom(src io.Reader) (int64, error) {
	if !w.decided {
		w.WriteHeader(http.StatusOK)
	}
	if w.gz == nil {
		if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
			n, err := rf.ReadFrom(src)
			w.bytes += int(n)
			return n, err
		}
	}
	n, err := io.Copy(struct{ io.Writer }{w}, src)
	return n, err
}

// acceptsGzip parses Accept-Encoding properly, including q-values:
// "gzip;q=0" means the client refuses gzip and must not be sent it
// (the previous substring check gzipped anyway). An explicit gzip
// entry wins over "*".
func acceptsGzip(header string) bool {
	star := false
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, params, _ := strings.Cut(part, ";")
		name = strings.ToLower(strings.TrimSpace(name))
		q := 1.0
		for _, param := range strings.Split(params, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(param), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				if parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
					q = parsed
				} else {
					q = 0
				}
			}
		}
		switch name {
		case "gzip":
			return q > 0
		case "*":
			star = q > 0
		}
	}
	return star
}

func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		reqID, _ := auth.RandomName(6)
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Request-Id", reqID)
		// No CORS headers: the intended client is native, not a browser.
		sw := &statusWriter{ResponseWriter: w,
			gzipOK: r.Method != http.MethodHead && acceptsGzip(r.Header.Get("Accept-Encoding"))}
		if sw.gzipOK {
			h.Add("Vary", "Accept-Encoding")
		}
		defer func() {
			if rec := recover(); rec != nil {
				s.logger().Error("panic", "err", rec, "request_id", reqID, "method", r.Method, "path", r.URL.Path)
				if !sw.decided {
					writeErr(sw, http.StatusInternalServerError, "internal", "internal server error")
				}
			}
			sw.finish()
			s.logger().Info("request", "request_id", reqID, "method", r.Method, "path", r.URL.Path,
				"status", sw.status, "bytes", sw.bytes, "dur_ms", time.Since(start).Milliseconds())
		}()
		isWeb := r.URL.Path == "/" || r.URL.Path == "/ui" || strings.HasPrefix(r.URL.Path, "/ui/") ||
			r.URL.Path == "/favicon.ico" || r.URL.Path == "/favicon.png" ||
			r.URL.Path == "/apple-touch-icon.png"
		if r.URL.Path != "/api/v1/health" && !isWeb {
			// Authenticate first and consult the limiter only on
			// failure: checking the limiter first locked out valid
			// clients sharing an IP (NAT, reverse proxy) with an
			// attacker guessing tokens.
			p, ok, err := s.authenticate(r)
			if err != nil {
				s.logger().Error("auth check failed", "err", err, "request_id", reqID)
				writeErr(sw, http.StatusInternalServerError, "internal", "internal server error")
				return
			}
			ip := s.clientIP(r)
			limiter := s.authLimiter()
			fingerprint := tokenFingerprint(r)
			if !ok {
				if limiter.limited(ip, time.Now(), fingerprint) {
					sw.Header().Set("Retry-After", "60")
					writeErr(sw, http.StatusTooManyRequests, "rate_limited", "too many failed authentication attempts; retry later")
					return
				}
				limiter.recordFailure(ip, time.Now(), fingerprint)
				sw.Header().Set("WWW-Authenticate", `Bearer realm="agentic"`)
				writeErr(sw, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token")
				return
			}
			limiter.recordSuccess(ip, fingerprint)
			r = r.WithContext(withPrincipal(r.Context(), p))
			if !p.canWrite() && r.Method != http.MethodGet && r.Method != http.MethodHead &&
				!(r.Method == http.MethodPost && r.URL.Path == "/api/v1/crash-reports") {
				writeErr(sw, http.StatusForbidden, "forbidden", "this household token is read-only")
				return
			}
		}
		s.idempotency(next).ServeHTTP(sw, r)
	})
}

// tokenFingerprint identifies the presented token (by hash prefix,
// never the token itself) for per-token auth limiting.
func tokenFingerprint(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) < 8 || !strings.EqualFold(h[:7], "Bearer ") {
		return ""
	}
	token := strings.TrimSpace(h[7:])
	if token == "" {
		return ""
	}
	return auth.Hash(token)[:16]
}

// --- helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	if errors.Is(err, errNotFound) {
		writeErr(w, http.StatusNotFound, "not_found", "resource not found")
		return
	}
	s.logger().Error("internal error", "err", err)
	writeErr(w, http.StatusInternalServerError, "internal", "internal server error")
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeJSONLimit(w, r, v, maxJSONBytes)
}

func decodeJSONLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	// Unknown fields are rejected, not ignored: a typo'd field name
	// in a PUT (full replacement) or an import document must be a
	// 400, not a silent wipe of the fields the client meant to set.
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if err == io.EOF {
			writeErr(w, http.StatusBadRequest, "bad_json", "request body must not be empty")
			return false
		}
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, "too_large", "request body too large")
			return false
		}
		writeErr(w, http.StatusBadRequest, "bad_json", "invalid JSON body: "+err.Error())
		return false
	}
	// Reject trailing data / a second JSON value, which would
	// otherwise be silently ignored.
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeErr(w, http.StatusBadRequest, "bad_json", "body must contain exactly one JSON value")
		return false
	}
	return true
}

func isUniqueErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func isFKErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "FOREIGN KEY constraint failed")
}

func isCheckErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "CHECK constraint failed")
}

// isConstraintErr reports whether err is a data problem (unique /
// foreign-key / check constraint) as opposed to an infrastructure
// failure. Constraint errors map to 400/409; everything else is a
// 500 and must not be misreported to the client as bad input.
func isConstraintErr(err error) bool {
	return isUniqueErr(err) || isFKErr(err) || isCheckErr(err)
}

// querier is satisfied by *sql.DB, *sql.Tx and *sql.Conn. Every
// query takes the request context so a disconnected client cancels
// the database work instead of leaving it running.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// readSnapshot runs fn inside a single deferred read transaction so
// multi-query reads (export, list, stats) observe one consistent
// snapshot instead of a mix of states from concurrent writes. A
// plain BEGIN (not the DSN's _txlock=immediate) is used on a
// dedicated connection: in WAL mode a deferred read transaction
// never blocks writers. fn must materialise what it needs before
// returning if the caller writes the response afterwards, or stream
// the response inside fn (export) to keep the snapshot.
func (s *Server) readSnapshot(ctx context.Context, fn func(q querier) error) error {
	conn, err := s.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN`); err != nil {
		return err
	}
	committed := false
	defer func() {
		if committed {
			return
		}
		// WithoutCancel: the rollback must run even if the
		// request context was cancelled, but it stays tied to
		// that context's values rather than a fresh Background.
		if _, err := conn.ExecContext(context.WithoutCancel(ctx), `ROLLBACK`); err != nil {
			// Never return a connection with unknown transaction
			// state to the pool.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()
	if err := fn(conn); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	committed = true
	return nil
}

func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

// parseDateFlex parses YYYY-MM-DD or RFC3339 (any offset).
func parseDateFlex(s string) (time.Time, bool) {
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t, true
	}
	t, err := time.Parse(time.RFC3339, s)
	return t, err == nil
}

// normalizeTimestamp rewrites an RFC3339 timestamp to UTC so stored
// values sort/compare as strings; date-only values pass through.
func normalizeTimestamp(s string) string {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC().Format(time.RFC3339)
	}
	return s
}

func validDate(s string) bool {
	if s == "" {
		return true
	}
	if _, err := time.Parse("2006-01-02", s); err == nil {
		return true
	}
	_, err := time.Parse(time.RFC3339, s)
	return err == nil
}

func checkLen(field, v string, max int) string {
	if len([]rune(v)) > max {
		return fmt.Sprintf("%s must be at most %d characters", field, max)
	}
	return ""
}

// validateItem returns an error message, or "".
func validateItem(in *models.ItemInput) string {
	in.Title = strings.TrimSpace(in.Title)
	in.Creator = strings.TrimSpace(in.Creator)
	in.Format = strings.TrimSpace(in.Format)
	in.Platform = strings.TrimSpace(in.Platform)
	in.Condition = strings.TrimSpace(in.Condition)
	in.Barcode = strings.TrimSpace(in.Barcode)
	in.ISBN = strings.TrimSpace(in.ISBN)
	in.PurchaseSource = strings.TrimSpace(in.PurchaseSource)
	in.PurchaseDate = strings.TrimSpace(in.PurchaseDate)
	for i := range in.Tags {
		in.Tags[i] = strings.TrimSpace(in.Tags[i])
	}
	if in.Title == "" {
		return "title is required"
	}
	for _, c := range []struct {
		f, v string
		max  int
	}{
		{"title", in.Title, 500}, {"creator", in.Creator, 500},
		{"format", in.Format, 200}, {"platform", in.Platform, 200},
		{"condition", in.Condition, 200}, {"barcode", in.Barcode, 100},
		{"isbn", in.ISBN, 100}, {"purchase_source", in.PurchaseSource, 500},
		{"notes", in.Notes, 10000},
	} {
		if msg := checkLen(c.f, c.v, c.max); msg != "" {
			return msg
		}
	}
	if in.Rating != nil && (*in.Rating < 0 || *in.Rating > 5) {
		return "rating must be between 0 and 5"
	}
	if in.PurchasePriceCents != nil && (*in.PurchasePriceCents < 0 || *in.PurchasePriceCents > db.MaxPriceCents) {
		return fmt.Sprintf("purchase_price_cents must be between 0 and %d", db.MaxPriceCents)
	}
	if in.CategoryID != nil && *in.CategoryID <= 0 {
		return "category_id must be a positive integer"
	}
	if in.LocationID != nil && *in.LocationID <= 0 {
		return "location_id must be a positive integer"
	}
	if !validDate(in.PurchaseDate) {
		return "purchase_date must be YYYY-MM-DD or RFC3339"
	}
	if t, err := time.Parse(time.RFC3339, in.PurchaseDate); err == nil {
		in.PurchaseDate = t.UTC().Format("2006-01-02")
	}
	if len(in.Tags) > 50 {
		return "at most 50 tags"
	}
	for _, t := range in.Tags {
		if t == "" || len([]rune(t)) > 100 {
			return "each tag must be 1-100 characters"
		}
	}
	return ""
}

// health is unauthenticated, so it reports only readiness, never
// the server version. Readiness means the database answers a real
// query against the expected schema, not merely that a connection
// can be opened.
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	// Unauthenticated and therefore unrated by the auth limiter:
	// cache the readiness result briefly (and coalesce concurrent
	// checks under the mutex) so a health-check flood cannot turn
	// into unbounded database queries. 2s staleness is immaterial
	// for readiness.
	s.healthMu.Lock()
	if s.healthChecked && time.Since(s.healthAt) < 2*time.Second {
		err := s.healthErr
		s.healthMu.Unlock()
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "error"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		return
	}
	defer s.healthMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	ready := func() error {
		var version int
		if err := s.DB.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
			return err
		}
		if version != db.SchemaVersion {
			return fmt.Errorf("schema version %d, want %d", version, db.SchemaVersion)
		}
		var n int
		if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM settings`).Scan(&n); err != nil {
			return err
		}
		if s.DataDir != "" {
			info, err := os.Stat(filepath.Join(s.DataDir, "photos"))
			if err != nil {
				return err
			}
			if !info.IsDir() {
				return fmt.Errorf("photos path is not a directory")
			}
		}
		return nil
	}
	err := ready()
	s.healthChecked, s.healthAt, s.healthErr = true, time.Now(), err
	if err != nil {
		s.logger().Error("health check failed", "err", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "error"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// --- items ---

const itemCols = `items.id, items.title, items.creator, items.category_id,
	COALESCE(c.name,''), items.format, items.platform, items.condition,
	items.location_id, COALESCE(l.name,''), items.barcode, items.isbn,
	items.purchase_price_cents, items.purchase_date, items.purchase_source,
	items.notes, items.rating, items.created_at, items.updated_at,
	COALESCE(iv.visibility,'shared'), iv.owner_id`

const itemFrom = ` FROM items
	LEFT JOIN categories c ON c.id = items.category_id
	LEFT JOIN locations l ON l.id = items.location_id
	LEFT JOIN item_visibility iv ON iv.item_id = items.id`

func scanItem(row interface{ Scan(...any) error }) (*models.Item, error) {
	var it models.Item
	var catID, locID, price sql.NullInt64
	var rating sql.NullInt64
	var owner sql.NullInt64
	err := row.Scan(&it.ID, &it.Title, &it.Creator, &catID, &it.CategoryName,
		&it.Format, &it.Platform, &it.Condition, &locID, &it.LocationName,
		&it.Barcode, &it.ISBN, &price, &it.PurchaseDate, &it.PurchaseSource,
		&it.Notes, &rating, &it.CreatedAt, &it.UpdatedAt, &it.Visibility, &owner)
	if err != nil {
		return nil, err
	}
	if catID.Valid {
		it.CategoryID = &catID.Int64
	}
	if locID.Valid {
		it.LocationID = &locID.Int64
	}
	if price.Valid {
		it.PurchasePriceCents = &price.Int64
	}
	if rating.Valid {
		v := int(rating.Int64)
		it.Rating = &v
	}
	if owner.Valid {
		it.OwnerID = &owner.Int64
	}
	if it.Visibility == "" {
		it.Visibility = "shared"
	}
	it.Tags = []string{}
	it.PhotoIDs = []int64{}
	return &it, nil
}

// enrich fills tags, photo_ids and active_loan for one item.
func (s *Server) enrich(ctx context.Context, q querier, it *models.Item) error {
	return s.enrichBatch(ctx, q, []*models.Item{it})
}

// enrichBatch fills tags, photo_ids and active_loan for many items in
// three queries total (not three per item). q may be the DB, a write
// transaction (create/update re-fetch before commit, so a concurrent
// delete cannot turn a successful write into a 404/500) or a read
// snapshot (list/export consistency).
func (s *Server) enrichBatch(ctx context.Context, q querier, items []*models.Item) error {
	if len(items) == 0 {
		return nil
	}
	byID := make(map[int64]*models.Item, len(items))
	ids := make([]int64, 0, len(items))
	for _, it := range items {
		byID[it.ID] = it
		ids = append(ids, it.ID)
		if it.Tags == nil {
			it.Tags = []string{}
		}
		if it.PhotoIDs == nil {
			it.PhotoIDs = []int64{}
		}
	}
	// Bind the ID list as one JSON parameter expanded by json_each, so
	// the SQL text is fully static (no dynamically built placeholder
	// list) and every ID stays a bound value.
	idsJSON, err := json.Marshal(ids)
	if err != nil {
		return err
	}

	rows, err := q.QueryContext(ctx, `SELECT it.item_id, t.name FROM item_tags it
		JOIN tags t ON t.id=it.tag_id
		WHERE it.item_id IN (SELECT value FROM json_each(?))
		ORDER BY it.item_id, t.name_fold`, string(idsJSON))
	if err != nil {
		return err
	}
	for rows.Next() {
		var itemID int64
		var name string
		if err := rows.Scan(&itemID, &name); err != nil {
			rows.Close()
			return err
		}
		if it := byID[itemID]; it != nil {
			it.Tags = append(it.Tags, name)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	prows, err := q.QueryContext(ctx, `SELECT item_id, id FROM photos
		WHERE item_id IN (SELECT value FROM json_each(?))
		ORDER BY item_id, id`, string(idsJSON))
	if err != nil {
		return err
	}
	for prows.Next() {
		var itemID, photoID int64
		if err := prows.Scan(&itemID, &photoID); err != nil {
			prows.Close()
			return err
		}
		if it := byID[itemID]; it != nil {
			it.PhotoIDs = append(it.PhotoIDs, photoID)
		}
	}
	prows.Close()
	if err := prows.Err(); err != nil {
		return err
	}

	lrows, err := q.QueryContext(ctx, `SELECT loans.id,loans.item_id,items.title,loans.borrower,
		loans.loaned_at,loans.due_at,loans.returned_at,loans.notes
		FROM loans JOIN items ON items.id=loans.item_id
		WHERE loans.item_id IN (SELECT value FROM json_each(?))
		AND loans.returned_at IS NULL
		ORDER BY loans.id`, string(idsJSON))
	if err != nil {
		return err
	}
	for lrows.Next() {
		var ln models.Loan
		var due, ret sql.NullString
		if err := lrows.Scan(&ln.ID, &ln.ItemID, &ln.ItemTitle, &ln.Borrower,
			&ln.LoanedAt, &due, &ret, &ln.Notes); err != nil {
			return err
		}
		if due.Valid {
			ln.DueAt = &due.String
		}
		if ret.Valid {
			ln.ReturnedAt = &ret.String
		}
		if it := byID[ln.ItemID]; it != nil {
			loan := ln
			it.ActiveLoan = &loan
		}
	}
	lrows.Close()
	if err := lrows.Err(); err != nil {
		return err
	}
	// A shared item may sit in another member's private location;
	// its location must not leak through the item. Redact id+name.
	p := principalFrom(ctx)
	if !p.Admin {
		var locIDs []int64
		seen := map[int64]bool{}
		for _, it := range items {
			if it.LocationID != nil && !seen[*it.LocationID] {
				seen[*it.LocationID] = true
				locIDs = append(locIDs, *it.LocationID)
			}
		}
		if len(locIDs) > 0 {
			locJSON, err := json.Marshal(locIDs)
			if err != nil {
				return err
			}
			vrows, err := q.QueryContext(ctx, `SELECT location_id,visibility,owner_id
				FROM location_visibility WHERE location_id IN (SELECT value FROM json_each(?))`, string(locJSON))
			if err != nil {
				return err
			}
			hidden := map[int64]bool{}
			for vrows.Next() {
				var locID int64
				var vis string
				var owner sql.NullInt64
				if err := vrows.Scan(&locID, &vis, &owner); err != nil {
					vrows.Close()
					return err
				}
				var ownerPtr *int64
				if owner.Valid {
					ownerPtr = &owner.Int64
				}
				if !canSee(p, vis, ownerPtr) {
					hidden[locID] = true
				}
			}
			vrows.Close()
			if err := vrows.Err(); err != nil {
				return err
			}
			for _, it := range items {
				if it.LocationID != nil && hidden[*it.LocationID] {
					it.LocationID = nil
					it.LocationName = ""
				}
			}
		}
	}
	return nil
}

func (s *Server) fetchItem(ctx context.Context, q querier, id int64) (*models.Item, error) {
	it, err := scanItem(q.QueryRowContext(ctx, `SELECT `+itemCols+itemFrom+` WHERE items.id=?`, id))
	if err == sql.ErrNoRows {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := s.enrich(ctx, q, it); err != nil {
		return nil, err
	}
	return it, nil
}

// ftsQuery turns free text into a safe FTS5 prefix query: each term quoted.
func ftsQuery(q string) string {
	terms := strings.Fields(q)
	parts := make([]string, 0, len(terms))
	for _, t := range terms {
		parts = append(parts, `"`+strings.ReplaceAll(t, `"`, `""`)+`"*`)
	}
	return strings.Join(parts, " AND ")
}

func (s *Server) listItems(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var where []string
	var args []any
	join := ""
	p := principalFrom(r.Context())
	if frag, fragArgs := p.visibleItemSQL(); frag != "1=1" {
		where = append(where, frag)
		args = append(args, fragArgs...)
	}
	if v := strings.TrimSpace(q.Get("q")); v != "" {
		if len([]rune(v)) > 500 || len(strings.Fields(v)) > 32 {
			writeErr(w, 400, "validation", "q must be at most 500 characters and 32 terms")
			return
		}
		join = ` JOIN items_fts ON items_fts.rowid = items.id`
		where = append(where, `items_fts MATCH ?`)
		args = append(args, ftsQuery(v))
	}
	for _, f := range []struct{ param, col string }{
		{"category_id", "items.category_id"}, {"location_id", "items.location_id"},
	} {
		if v := q.Get(f.param); v != "" {
			id, err := strconv.ParseInt(v, 10, 64)
			if err != nil || id <= 0 {
				writeErr(w, 400, "validation", f.param+" must be a positive integer")
				return
			}
			where = append(where, f.col+"=?")
			args = append(args, id)
		}
	}
	if v := q.Get("tag"); v != "" {
		where = append(where, `EXISTS (SELECT 1 FROM item_tags it JOIN tags t ON t.id=it.tag_id
			WHERE it.item_id=items.id AND t.name_fold=?)`)
		args = append(args, db.FoldName(strings.TrimSpace(v)))
	}
	if v := q.Get("loaned"); v != "" {
		switch v {
		case "true":
			where = append(where, `EXISTS (SELECT 1 FROM loans WHERE item_id=items.id AND returned_at IS NULL)`)
		case "false":
			where = append(where, `NOT EXISTS (SELECT 1 FROM loans WHERE item_id=items.id AND returned_at IS NULL)`)
		default:
			writeErr(w, 400, "validation", "loaned must be true or false")
			return
		}
	}
	order := "items.title COLLATE NOCASE ASC, items.id ASC"
	switch q.Get("sort") {
	case "", "title":
	case "created":
		order = "items.created_at DESC, items.id DESC"
	case "updated":
		order = "items.updated_at DESC, items.id DESC"
	default:
		writeErr(w, 400, "validation", "sort must be title, created or updated")
		return
	}
	limit, offset := 50, 0
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeErr(w, 400, "validation", "limit must be a positive integer")
			return
		}
		limit = min(n, 500)
	}
	if v := q.Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > maxOffset {
			writeErr(w, 400, "validation", "offset must be between 0 and 1000000")
			return
		}
		offset = n
	}
	whereSQL := ""
	if len(where) > 0 {
		whereSQL = " WHERE " + strings.Join(where, " AND ")
	}
	// Count, page and enrichment in one read snapshot: total and
	// items cannot disagree because of a concurrent write. The page
	// is bounded (limit <= 500) and materialised before responding,
	// so the snapshot is not held during the network write.
	var total int
	items := []*models.Item{}
	err := s.readSnapshot(r.Context(), func(q querier) error {
		if err := q.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM items`+join+whereSQL, args...).Scan(&total); err != nil {
			return err
		}
		rows, err := q.QueryContext(r.Context(), `SELECT `+itemCols+itemFrom+join+whereSQL+
			` ORDER BY `+order+` LIMIT ? OFFSET ?`, append(args, limit, offset)...)
		if err != nil {
			return err
		}
		for rows.Next() {
			it, err := scanItem(rows)
			if err != nil {
				rows.Close()
				return err
			}
			items = append(items, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		return s.enrichBatch(r.Context(), q, items)
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "total": total, "limit": limit, "offset": offset})
}

// checkRefs verifies category/location exist; returns error message
// or "". Pass the transaction so the check and the write are atomic
// against a concurrent category/location delete.
func checkRefs(ctx context.Context, q querier, in *models.ItemInput) (string, error) {
	if in.LocationID != nil {
		visible, err := locationVisibleTo(ctx, q, principalFrom(ctx), *in.LocationID)
		if err != nil {
			return "", err
		}
		if !visible {
			return "location_id does not exist", nil
		}
	}
	for _, ref := range []struct {
		id    *int64
		table string
		field string
	}{{in.CategoryID, "categories", "category_id"}, {in.LocationID, "locations", "location_id"}} {
		if ref.id == nil {
			continue
		}
		var n int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+ref.table+` WHERE id=?`, *ref.id).Scan(&n); err != nil {
			return "", err
		}
		if n == 0 {
			return ref.field + " does not exist", nil
		}
	}
	return "", nil
}

// tagWriter sets an item's tags using prepared statements, so bulk
// import does not re-prepare (or re-scan) per tag per item.
type tagWriter struct {
	ctx context.Context
	tx  *sql.Tx
	// cap is the total-tag cap; count is the number of tags known
	// to exist once countKnown (seeded by preload on import, or
	// counted once on first use otherwise, so bulk import does not
	// recount per tag).
	cap        int
	count      int
	countKnown bool
	// One upsert-with-RETURNING per distinct tag instead of an
	// insert plus a select, and a fold->id cache so bulk import
	// does not re-query the same tag for every item carrying it.
	upsertTag *sql.Stmt
	selectTag *sql.Stmt
	link      *sql.Stmt
	cache     map[string]int64
}

func newTagWriter(ctx context.Context, tx *sql.Tx, cap int) (*tagWriter, error) {
	if cap <= 0 {
		cap = maxTotalTags
	}
	tw := &tagWriter{ctx: ctx, tx: tx, cap: cap, cache: map[string]int64{}}
	var err error
	if tw.upsertTag, err = tx.PrepareContext(ctx,
		`INSERT INTO tags(name,name_fold) VALUES(?,?)
		 ON CONFLICT(name_fold) DO NOTHING RETURNING id`); err != nil {
		return nil, err
	}
	if tw.selectTag, err = tx.PrepareContext(ctx,
		`SELECT id FROM tags WHERE name_fold=?`); err != nil {
		tw.close()
		return nil, err
	}
	if tw.link, err = tx.PrepareContext(ctx,
		`INSERT OR IGNORE INTO item_tags(item_id,tag_id) VALUES(?,?)`); err != nil {
		tw.close()
		return nil, err
	}
	return tw, nil
}

func (tw *tagWriter) close() {
	for _, stmt := range []*sql.Stmt{tw.upsertTag, tw.selectTag, tw.link} {
		if stmt != nil {
			stmt.Close()
		}
	}
}

// preload seeds the cache from tags already in the database (import
// inserts its tag table first), so linking known tags is query-free.
func (tw *tagWriter) preload(tx *sql.Tx) error {
	rows, err := tx.QueryContext(tw.ctx, `SELECT id, name_fold FROM tags`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var fold string
		if err := rows.Scan(&id, &fold); err != nil {
			return err
		}
		tw.cache[fold] = id
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// preload read every tag, so the cache size is the total.
	tw.count = len(tw.cache)
	tw.countKnown = true
	return nil
}

// ensureCount counts existing tags once, stopping at the cap: a
// restored database far over the cap must not make every tag write
// scan the whole table just to refuse a new tag.
func (tw *tagWriter) ensureCount() error {
	if tw.countKnown {
		return nil
	}
	if err := tw.tx.QueryRowContext(tw.ctx,
		`SELECT COUNT(*) FROM (SELECT 1 FROM tags LIMIT ?)`, tw.cap).Scan(&tw.count); err != nil {
		return err
	}
	tw.countKnown = true
	return nil
}

func (tw *tagWriter) tagID(name, fold string) (int64, error) {
	if id, ok := tw.cache[fold]; ok {
		return id, nil
	}
	if err := tw.ensureCount(); err != nil {
		return 0, err
	}
	if tw.count >= tw.cap {
		// At the cap only an already-existing tag may be reused;
		// creating tags through item create/update/import must not
		// bypass the POST /tags quota.
		var id int64
		err := tw.selectTag.QueryRowContext(tw.ctx, fold).Scan(&id)
		if err == sql.ErrNoRows {
			return 0, errTagQuota
		}
		if err != nil {
			return 0, err
		}
		tw.cache[fold] = id
		return id, nil
	}
	var id int64
	err := tw.upsertTag.QueryRowContext(tw.ctx, name, fold).Scan(&id)
	if err == sql.ErrNoRows {
		// Tag already existed; the no-op upsert avoids firing the
		// sync trigger for an unchanged tag on every item save.
		err = tw.selectTag.QueryRowContext(tw.ctx, fold).Scan(&id)
	} else if err == nil {
		tw.count++
	}
	if err != nil {
		return 0, err
	}
	tw.cache[fold] = id
	return id, nil
}

func (tw *tagWriter) linkTags(itemID int64, names []string) error {
	seen := map[string]bool{}
	for _, name := range names {
		name = strings.TrimSpace(name)
		fold := db.FoldName(name)
		if seen[fold] {
			continue
		}
		seen[fold] = true
		tagID, err := tw.tagID(name, fold)
		if err != nil {
			return err
		}
		if _, err := tw.link.ExecContext(tw.ctx, itemID, tagID); err != nil {
			return err
		}
	}
	return nil
}

// setNew links tags for a freshly inserted item (import): no old
// links to read/delete and no orphans to collect, which previously
// cost three redundant queries per imported item.
func (tw *tagWriter) setNew(itemID int64, names []string) error {
	return tw.linkTags(itemID, names)
}

// set replaces itemID's tags with names (de-duplicated under the
// same Unicode fold as the database uniqueness) and deletes tags
// left orphaned by the replacement. Standalone tags created via
// POST /tags or preserved by import are not touched unless they
// were previously attached to this item.
func (tw *tagWriter) set(tx *sql.Tx, itemID int64, names []string) error {
	oldIDs, err := itemTagIDs(tw.ctx, tx, itemID)
	if err != nil {
		return err
	}
	// Diff only: deleting and re-inserting every link fired a sync
	// change per tag on every save, even when tags were unchanged.
	// Resolve already-existing wanted tags first, then drop removed
	// links and collect their orphans before creating any new tag:
	// swapping one tag for another at the total-tag cap is then a
	// net-zero change and succeeds, instead of being refused for a
	// transient over-cap state. Any later failure rolls the whole
	// transaction back, so the early deletes are never visible.
	want := map[int64]bool{}
	seen := map[string]bool{}
	var missing []string
	for _, name := range names {
		name = strings.TrimSpace(name)
		fold := db.FoldName(name)
		if seen[fold] {
			continue
		}
		seen[fold] = true
		if id, ok := tw.cache[fold]; ok {
			want[id] = true
			continue
		}
		var id int64
		err := tw.selectTag.QueryRowContext(tw.ctx, fold).Scan(&id)
		if err == sql.ErrNoRows {
			missing = append(missing, name)
			continue
		}
		if err != nil {
			return err
		}
		tw.cache[fold] = id
		want[id] = true
	}
	var removed []int64
	for _, id := range oldIDs {
		if !want[id] {
			removed = append(removed, id)
		}
	}
	if len(removed) > 0 {
		idsJSON, err := json.Marshal(removed)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(tw.ctx,
			`DELETE FROM item_tags WHERE item_id=? AND tag_id IN (SELECT value FROM json_each(?))`,
			itemID, string(idsJSON)); err != nil {
			return err
		}
		if err := deleteOrphanTags(tw.ctx, tx, removed); err != nil {
			return err
		}
		// Orphan collection may have freed cap slots (or none, if
		// other items still use those tags); recount lazily.
		tw.countKnown = false
	}
	for _, name := range missing {
		if _, err := tw.tagID(name, db.FoldName(name)); err != nil {
			return err
		}
	}
	return tw.linkTags(itemID, names)
}

func itemTagIDs(ctx context.Context, q querier, itemID int64) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT tag_id FROM item_tags WHERE item_id=?`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// deleteOrphanTags removes the given tags if no item uses them any
// more. Only tags that just lost a reference are considered, so
// deliberately-created unused tags survive.
func deleteOrphanTags(ctx context.Context, tx *sql.Tx, tagIDs []int64) error {
	if len(tagIDs) == 0 {
		return nil
	}
	idsJSON, err := json.Marshal(tagIDs)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx,
		`DELETE FROM tags WHERE id IN (SELECT value FROM json_each(?))
		 AND NOT EXISTS (SELECT 1 FROM item_tags WHERE tag_id=tags.id)`,
		string(idsJSON))
	return err
}

func setTags(ctx context.Context, tx *sql.Tx, itemID int64, names []string, cap int) error {
	tw, err := newTagWriter(ctx, tx, cap)
	if err != nil {
		return err
	}
	defer tw.close()
	return tw.set(tx, itemID, names)
}

// nextUpdatedAt returns a timestamp strictly after prev (second
// resolution would otherwise let a same-second change leave
// updated_at unmoved, hiding it from sync clients).
func nextUpdatedAt(prev string) string {
	ts := time.Now().UTC().Truncate(time.Second)
	if parsed, err := time.Parse(time.RFC3339, prev); err == nil && !ts.After(parsed) {
		ts = parsed.Add(time.Second)
	}
	return ts.Format(time.RFC3339)
}

// touchItem moves an item's updated_at inside tx. Loans, photos and
// tag/category/location changes alter what a client sees for the
// item, so they must move updated_at just like a PUT does. One
// UPDATE (the strictly-after rule computed in SQL), not a
// select+update pair per item: touching a category with thousands
// of items previously ran 2N queries inside the write transaction.
// Each query below is a single static literal (the CASE expression
// is repeated rather than concatenated) so no SQL text is assembled
// at runtime; every value is a bound parameter.
func touchItem(ctx context.Context, tx *sql.Tx, itemID int64) error {
	ts := now()
	_, err := tx.ExecContext(ctx,
		`UPDATE items SET updated_at=CASE WHEN updated_at >= ?
			THEN COALESCE(strftime('%Y-%m-%dT%H:%M:%SZ', updated_at, '+1 second'), ?)
			ELSE ? END WHERE id=?`,
		ts, ts, ts, itemID)
	return err
}

// touchScope selects which items touchItemsWhere touches.
type touchScope int

const (
	touchByCategory touchScope = iota
	touchByLocation
	touchByTag
)

// touchItemsWhere touches every item in the given scope
// (category/location/tag changes) in a single UPDATE. arg is bound.
func touchItemsWhere(ctx context.Context, tx *sql.Tx, scope touchScope, arg int64) error {
	ts := now()
	var err error
	switch scope {
	case touchByCategory:
		_, err = tx.ExecContext(ctx,
			`UPDATE items SET updated_at=CASE WHEN updated_at >= ?
				THEN COALESCE(strftime('%Y-%m-%dT%H:%M:%SZ', updated_at, '+1 second'), ?)
				ELSE ? END WHERE category_id=?`,
			ts, ts, ts, arg)
	case touchByLocation:
		_, err = tx.ExecContext(ctx,
			`UPDATE items SET updated_at=CASE WHEN updated_at >= ?
				THEN COALESCE(strftime('%Y-%m-%dT%H:%M:%SZ', updated_at, '+1 second'), ?)
				ELSE ? END WHERE location_id=?`,
			ts, ts, ts, arg)
	case touchByTag:
		_, err = tx.ExecContext(ctx,
			`UPDATE items SET updated_at=CASE WHEN updated_at >= ?
				THEN COALESCE(strftime('%Y-%m-%dT%H:%M:%SZ', updated_at, '+1 second'), ?)
				ELSE ? END WHERE id IN (SELECT item_id FROM item_tags WHERE tag_id=?)`,
			ts, ts, ts, arg)
	default:
		return fmt.Errorf("unknown touch scope %d", scope)
	}
	return err
}

func nullableInt(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}
func nullableRating(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func (s *Server) createItem(w http.ResponseWriter, r *http.Request) {
	var in models.ItemInput
	if !decodeJSON(w, r, &in) {
		return
	}
	if msg := validateItem(&in); msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	if msg, err := checkRefs(ctx, tx, &in); err != nil {
		s.fail(w, err)
		return
	} else if msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	vis, owner, msg, forbidden := resolveVisibility(principalFrom(ctx), "shared", nil, in.Visibility, in.OwnerID, true)
	if msg != "" {
		status := 400
		if forbidden {
			status = 403
		}
		writeErr(w, status, map[bool]string{true: "forbidden", false: "validation"}[forbidden], msg)
		return
	}
	if ok, err := ownerExists(ctx, tx, owner); err != nil {
		s.fail(w, err)
		return
	} else if !ok {
		writeErr(w, 400, "validation", "owner_id does not exist")
		return
	}
	// Total item cap, checked inside the immediate transaction so
	// concurrent creates cannot race past it. The LIMIT subquery
	// stops counting at the cap even on an over-cap restored DB.
	var itemCount int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM (SELECT 1 FROM items LIMIT ?)`, s.itemCap()).Scan(&itemCount); err != nil {
		s.fail(w, err)
		return
	}
	if itemCount >= s.itemCap() {
		writeErr(w, http.StatusInsufficientStorage, "quota_exceeded",
			fmt.Sprintf("item limit reached (%d items); delete items before adding more", s.itemCap()))
		return
	}
	ts := now()
	res, err := tx.ExecContext(ctx, `INSERT INTO items(title,creator,category_id,format,platform,condition,
		location_id,barcode,isbn,purchase_price_cents,purchase_date,purchase_source,notes,rating,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		in.Title, in.Creator, nullableInt(in.CategoryID), in.Format, in.Platform, in.Condition,
		nullableInt(in.LocationID), in.Barcode, in.ISBN, nullableInt(in.PurchasePriceCents),
		in.PurchaseDate, in.PurchaseSource, in.Notes, nullableRating(in.Rating), ts, ts)
	if err != nil {
		if isConstraintErr(err) {
			writeErr(w, 400, "validation", "category_id or location_id does not exist, or a value is out of range")
			return
		}
		s.fail(w, err)
		return
	}
	id, _ := res.LastInsertId()
	if err := setItemVisibility(ctx, tx, id, vis, owner); err != nil {
		s.fail(w, err)
		return
	}
	if err := setTags(ctx, tx, id, in.Tags, s.tagCap()); err != nil {
		if errors.Is(err, errTagQuota) {
			writeErr(w, http.StatusInsufficientStorage, "quota_exceeded",
				fmt.Sprintf("tag limit reached (%d tags); delete tags before adding more", s.tagCap()))
			return
		}
		s.fail(w, err)
		return
	}
	// Re-fetch inside the transaction: after commit a concurrent
	// delete could make the fetch 404 even though the create
	// succeeded, and the response must reflect the write.
	it, err := s.fetchItem(ctx, tx, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, 201, it)
}

// itemETag is scoped to the principal: the representation differs
// per principal (private-location redaction, visibility fields), so
// an ETag minted for one member must never validate another's copy.
// Format "u<principalID>-<updated_at>" keeps If-Match parseable.
func itemETag(p principal, updatedAt string) string {
	return fmt.Sprintf(`"u%d-%s"`, p.ID, updatedAt)
}

// parseItemIfMatch extracts the expected updated_at from an If-Match
// value minted by itemETag for this principal, or a legacy bare
// updated_at. A value scoped to another principal never matches.
func parseItemIfMatch(p principal, v string) string {
	v = strings.Trim(strings.TrimSpace(v), `"`)
	prefix := fmt.Sprintf("u%d-", p.ID)
	if strings.HasPrefix(v, prefix) {
		return strings.TrimPrefix(v, prefix)
	}
	if strings.HasPrefix(v, "u") {
		if i := strings.Index(v, "-"); i > 1 {
			if _, err := strconv.ParseInt(v[1:i], 10, 64); err == nil {
				return "\x00other-principal"
			}
		}
	}
	return v
}

func (s *Server) getItemHandler(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var it *models.Item
	err := s.readSnapshot(r.Context(), func(q querier) error {
		var err error
		it, err = s.fetchItem(r.Context(), q, id)
		return err
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	if !canSee(principalFrom(r.Context()), it.Visibility, it.OwnerID) {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	etag := itemETag(principalFrom(r.Context()), it.UpdatedAt)
	w.Header().Set("ETag", etag)
	if match := strings.TrimSpace(r.Header.Get("If-None-Match")); match == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, 200, it)
}

func (s *Server) updateItem(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var in models.ItemInput
	if !decodeJSON(w, r, &in) {
		return
	}
	if msg := validateItem(&in); msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	if msg, err := checkRefs(ctx, tx, &in); err != nil {
		s.fail(w, err)
		return
	} else if msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	var prevUpdated string
	var prevLocation sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT updated_at, location_id FROM items WHERE id=?`, id).Scan(&prevUpdated, &prevLocation)
	if err == sql.ErrNoRows {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	curVis, curOwner, _, err := itemVisibility(ctx, tx, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !canSee(principalFrom(ctx), curVis, curOwner) {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	vis, owner, vmsg, forbidden := resolveVisibility(principalFrom(ctx), curVis, curOwner, in.Visibility, in.OwnerID, false)
	if vmsg != "" {
		status, code := 400, "validation"
		if forbidden {
			status, code = 403, "forbidden"
		}
		writeErr(w, status, code, vmsg)
		return
	}
	if ok, err := ownerExists(ctx, tx, owner); err != nil {
		s.fail(w, err)
		return
	} else if !ok {
		writeErr(w, 400, "validation", "owner_id does not exist")
		return
	}
	// Preserve a location the editor cannot see (redacted to null
	// in their view) instead of clearing it on a full-replacement PUT.
	if in.LocationID == nil && prevLocation.Valid {
		if visible, err := locationVisibleTo(ctx, tx, principalFrom(ctx), prevLocation.Int64); err != nil {
			s.fail(w, err)
			return
		} else if !visible {
			loc := prevLocation.Int64
			in.LocationID = &loc
		}
	}
	// Optional optimistic concurrency: expected_updated_at in the
	// body or an If-Match header. Absent = unconditional (older
	// clients). A mismatch is a 409 so a stale editor cannot
	// silently overwrite a newer change.
	expected := ""
	if in.ExpectedUpdatedAt != nil {
		expected = strings.TrimSpace(*in.ExpectedUpdatedAt)
	}
	if ifMatch := parseItemIfMatch(principalFrom(ctx), r.Header.Get("If-Match")); ifMatch != "" && ifMatch != "*" {
		if expected != "" && expected != ifMatch {
			writeErr(w, 400, "validation", "expected_updated_at and If-Match disagree")
			return
		}
		expected = ifMatch
	}
	if expected != "" && expected != prevUpdated {
		writeErr(w, 409, "conflict", "item was modified since "+expected+"; current updated_at is "+prevUpdated+"; reload and retry")
		return
	}
	// No-op PUT: identical fields/tags/visibility must not move
	// updated_at (ETag) or emit sync churn on every save.
	if cur, err := s.fetchItem(ctx, tx, id); err == nil {
		samePtr := func(a, b *int64) bool {
			return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
		}
		var curLoc *int64
		if prevLocation.Valid {
			curLoc = &prevLocation.Int64
		}
		curTags := map[string]bool{}
		for _, t := range cur.Tags {
			curTags[db.FoldName(t)] = true
		}
		wantTags := map[string]bool{}
		for _, t := range in.Tags {
			wantTags[db.FoldName(strings.TrimSpace(t))] = true
		}
		sameTags := len(curTags) == len(wantTags)
		for t := range wantTags {
			if !curTags[t] {
				sameTags = false
			}
		}
		sameRating := (cur.Rating == nil && in.Rating == nil) ||
			(cur.Rating != nil && in.Rating != nil && *cur.Rating == *in.Rating)
		if cur.Title == in.Title && cur.Creator == in.Creator &&
			samePtr(cur.CategoryID, in.CategoryID) && cur.Format == in.Format &&
			cur.Platform == in.Platform && cur.Condition == in.Condition &&
			samePtr(curLoc, in.LocationID) && cur.Barcode == in.Barcode &&
			cur.ISBN == in.ISBN && samePtr(cur.PurchasePriceCents, in.PurchasePriceCents) &&
			cur.PurchaseDate == in.PurchaseDate && cur.PurchaseSource == in.PurchaseSource &&
			cur.Notes == in.Notes && sameRating && sameTags &&
			curVis == vis && samePtr(curOwner, owner) {
			w.Header().Set("ETag", itemETag(principalFrom(ctx), cur.UpdatedAt))
			writeJSON(w, 200, cur)
			return
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE items SET title=?,creator=?,category_id=?,format=?,platform=?,
		condition=?,location_id=?,barcode=?,isbn=?,purchase_price_cents=?,purchase_date=?,
		purchase_source=?,notes=?,rating=?,updated_at=? WHERE id=?`,
		in.Title, in.Creator, nullableInt(in.CategoryID), in.Format, in.Platform, in.Condition,
		nullableInt(in.LocationID), in.Barcode, in.ISBN, nullableInt(in.PurchasePriceCents),
		in.PurchaseDate, in.PurchaseSource, in.Notes, nullableRating(in.Rating),
		nextUpdatedAt(prevUpdated), id); err != nil {
		if isConstraintErr(err) {
			writeErr(w, 400, "validation", "category_id or location_id does not exist, or a value is out of range")
			return
		}
		s.fail(w, err)
		return
	}
	if err := setItemVisibility(ctx, tx, id, vis, owner); err != nil {
		s.fail(w, err)
		return
	}
	if err := setTags(ctx, tx, id, in.Tags, s.tagCap()); err != nil {
		if errors.Is(err, errTagQuota) {
			writeErr(w, http.StatusInsufficientStorage, "quota_exceeded",
				fmt.Sprintf("tag limit reached (%d tags); delete tags before adding more", s.tagCap()))
			return
		}
		s.fail(w, err)
		return
	}
	it, err := s.fetchItem(ctx, tx, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("ETag", itemETag(principalFrom(ctx), it.UpdatedAt))
	writeJSON(w, 200, it)
}

func (s *Server) deleteItem(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	if visible, err := itemVisibleTo(ctx, tx, principalFrom(ctx), id); err != nil {
		s.fail(w, err)
		return
	} else if !visible {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	rows, err := tx.QueryContext(ctx, `SELECT filename FROM photos WHERE item_id=?`, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	var files []string
	for rows.Next() {
		var f string
		if err := rows.Scan(&f); err != nil {
			rows.Close()
			s.fail(w, err)
			return
		}
		files = append(files, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		s.fail(w, err)
		return
	}
	tagIDs, err := itemTagIDs(ctx, tx, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM items WHERE id=?`, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if err := deleteOrphanTags(ctx, tx, tagIDs); err != nil {
		s.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	s.removePhotoFiles(files)
	w.WriteHeader(http.StatusNoContent)
}

// removePhotoFiles deletes photo files after their rows are gone,
// logging (not hiding) failures that leave orphans behind.
func (s *Server) removePhotoFiles(filenames []string) {
	for _, f := range filenames {
		path := filepath.Join(s.DataDir, "photos", filepath.Base(f))
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.logger().Warn("could not remove photo file", "file", filepath.Base(f), "err", err)
		}
	}
}

// syncDir fsyncs a directory so creations/renames inside it are
// durable. Best-effort on platforms without directory fsync.
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Sync(); err != nil {
		// Some platforms/filesystems reject directory sync; the
		// file itself was already synced, so do not fail the
		// operation for a durability nicety they cannot provide.
		return nil
	}
	return nil
}

// --- categories & locations ---

type categoryInput struct {
	Name  string `json:"name"`
	Icon  string `json:"icon"`
	Color string `json:"color"`
}

var colorRe = regexp.MustCompile(`^#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{6}|[0-9a-fA-F]{8})$`)

func validateNameIconColor(in *categoryInput) string {
	in.Name = strings.TrimSpace(in.Name)
	in.Icon = strings.TrimSpace(in.Icon)
	in.Color = strings.TrimSpace(in.Color)
	if in.Name == "" {
		return "name is required"
	}
	if msg := checkLen("name", in.Name, 200); msg != "" {
		return msg
	}
	if msg := checkLen("icon", in.Icon, 100); msg != "" {
		return msg
	}
	if in.Color != "" && !colorRe.MatchString(in.Color) {
		return "color must be empty or a hex colour like #4e79a7"
	}
	return ""
}

func (s *Server) listCategories(w http.ResponseWriter, r *http.Request) {
	// Literal predicate (admin flag + principal id bound) so the
	// query is never dynamically formatted: a category is hidden
	// only when every item in it is private to another member.
	rows, err := s.DB.QueryContext(r.Context(), `SELECT categories.id,categories.name,categories.icon,categories.color,categories.created_at FROM categories WHERE (?=1 OR NOT EXISTS (SELECT 1 FROM items WHERE items.category_id=categories.id)
		OR EXISTS (SELECT 1 FROM items WHERE items.category_id=categories.id
			AND NOT EXISTS (SELECT 1 FROM item_visibility v WHERE v.item_id=items.id
				AND v.visibility<>'shared' AND (v.visibility<>'private' OR v.owner_id IS NULL OR v.owner_id<>?)))) ORDER BY categories.name_fold LIMIT 100001`, principalFrom(r.Context()).visibleArgs()...)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer rows.Close()
	out := []models.Category{}
	for rows.Next() {
		var c models.Category
		if err := rows.Scan(&c.ID, &c.Name, &c.Icon, &c.Color, &c.CreatedAt); err != nil {
			s.fail(w, err)
			return
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		s.fail(w, err)
		return
	}
	if len(out) > 100000 {
		out = out[:100000]
		w.Header().Set("X-Agentic-Truncated", "true")
	}
	writeJSON(w, 200, out)
}

func (s *Server) createCategory(w http.ResponseWriter, r *http.Request) {
	var in categoryInput
	if !decodeJSON(w, r, &in) {
		return
	}
	if msg := validateNameIconColor(&in); msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	// Count-and-insert in one immediate transaction: checking the
	// quota outside it let concurrent creates race past the cap.
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	var catCount int
	if err := tx.QueryRowContext(r.Context(),
		`SELECT COUNT(*) FROM (SELECT 1 FROM categories LIMIT ?)`, maxImportRows).Scan(&catCount); err != nil {
		s.fail(w, err)
		return
	}
	if catCount >= maxImportRows {
		writeErr(w, http.StatusInsufficientStorage, "quota_exceeded", "category limit reached")
		return
	}
	ts := now()
	res, err := tx.ExecContext(r.Context(), `INSERT INTO categories(name,name_fold,icon,color,created_at) VALUES(?,?,?,?,?)`,
		in.Name, db.FoldName(in.Name), in.Icon, in.Color, ts)
	if err != nil {
		if isUniqueErr(err) {
			writeErr(w, 409, "conflict", "category name already exists")
			return
		}
		s.fail(w, err)
		return
	}
	id, _ := res.LastInsertId()
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, 201, models.Category{ID: id, Name: in.Name, Icon: in.Icon, Color: in.Color, CreatedAt: ts})
}

func (s *Server) updateCategory(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var in categoryInput
	if !decodeJSON(w, r, &in) {
		return
	}
	if msg := validateNameIconColor(&in); msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	var curCat models.Category
	err = tx.QueryRowContext(r.Context(), `SELECT id,name,icon,color,created_at FROM categories WHERE id=?`, id).
		Scan(&curCat.ID, &curCat.Name, &curCat.Icon, &curCat.Color, &curCat.CreatedAt)
	if err == sql.ErrNoRows {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if curCat.Name == in.Name && curCat.Icon == in.Icon && curCat.Color == in.Color {
		// No-op PUT: no UPDATE, no item touches, no sync churn.
		writeJSON(w, 200, curCat)
		return
	}
	res, err := tx.ExecContext(r.Context(), `UPDATE categories SET name=?,name_fold=?,icon=?,color=? WHERE id=?`, in.Name, db.FoldName(in.Name), in.Icon, in.Color, id)
	if err != nil {
		if isUniqueErr(err) {
			writeErr(w, 409, "conflict", "category name already exists")
			return
		}
		s.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	// Items embed only the category name; icon/color changes do
	// not move item ETags or emit per-item sync changes.
	if curCat.Name != in.Name {
		if err := touchItemsWhere(r.Context(), tx, touchByCategory, id); err != nil {
			s.fail(w, err)
			return
		}
	}
	var c models.Category
	err = tx.QueryRowContext(r.Context(), `SELECT id,name,icon,color,created_at FROM categories WHERE id=?`, id).
		Scan(&c.ID, &c.Name, &c.Icon, &c.Color, &c.CreatedAt)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, 200, c)
}

// forceFlag parses ?force=; ok=false for values other than
// true/1/false/0/absent, so a typo is a 400 rather than a silent no.
func forceFlag(r *http.Request) (force, ok bool) {
	switch r.URL.Query().Get("force") {
	case "", "false", "0":
		return false, true
	case "true", "1":
		return true, true
	default:
		return false, false
	}
}

func (s *Server) deleteCategory(w http.ResponseWriter, r *http.Request) {
	// Categories are shared, but deleting one clears it on private
	// items too and the in-use count would leak their existence.
	if !requireAdmin(w, r) {
		return
	}
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	force, valid := forceFlag(r)
	if !valid {
		writeErr(w, 400, "validation", "force must be true or false")
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	var inUse int
	if err := tx.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM items WHERE category_id=?`, id).Scan(&inUse); err != nil {
		s.fail(w, err)
		return
	}
	if inUse > 0 && !force {
		writeErr(w, 409, "conflict", fmt.Sprintf("category is used by %d item(s); retry with ?force=true to clear it on those items", inUse))
		return
	}
	// Clear + touch in one UPDATE: one sync change per item, not two.
	if _, err := tx.ExecContext(r.Context(), `UPDATE items SET category_id=NULL,
		updated_at=CASE WHEN updated_at >= ? THEN COALESCE(strftime('%Y-%m-%dT%H:%M:%SZ', updated_at, '+1 second'), ?) ELSE ? END
		WHERE category_id=?`, now(), now(), now(), id); err != nil {
		s.fail(w, err)
		return
	}
	res, err := tx.ExecContext(r.Context(), `DELETE FROM categories WHERE id=?`, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type locationInput struct {
	Name       string  `json:"name"`
	ParentID   *int64  `json:"parent_id"`
	Notes      string  `json:"notes"`
	Visibility *string `json:"visibility,omitempty"`
	OwnerID    *int64  `json:"owner_id,omitempty"`
}

// checkParent validates existence and rejects cycles. selfID 0 on create.
func checkParent(ctx context.Context, q querier, selfID int64, parentID *int64) (string, error) {
	if parentID == nil {
		return "", nil
	}
	if *parentID <= 0 {
		return "parent_id must be a positive integer", nil
	}
	if *parentID == selfID {
		return "parent_id must not be the location itself", nil
	}
	if visible, err := locationVisibleTo(ctx, q, principalFrom(ctx), *parentID); err != nil {
		return "", err
	} else if !visible {
		return "parent_id does not exist", nil
	}
	cur := *parentID
	for depth := 0; depth < 100; depth++ {
		var parent sql.NullInt64
		err := q.QueryRowContext(ctx, `SELECT parent_id FROM locations WHERE id=?`, cur).Scan(&parent)
		if err == sql.ErrNoRows {
			return "parent_id does not exist", nil
		}
		if err != nil {
			return "", err
		}
		if !parent.Valid {
			return "", nil
		}
		if parent.Int64 == selfID {
			return "parent_id would create a cycle", nil
		}
		cur = parent.Int64
	}
	return "location hierarchy too deep", nil
}

func validateLocation(in *locationInput) string {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return "name is required"
	}
	if msg := checkLen("name", in.Name, 200); msg != "" {
		return msg
	}
	return checkLen("notes", in.Notes, 2000)
}

func (s *Server) listLocations(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	rows, err := s.DB.QueryContext(r.Context(), `SELECT locations.id,locations.name,locations.parent_id,locations.notes,
		COALESCE(lv.visibility,'shared'),lv.owner_id FROM locations
		LEFT JOIN location_visibility lv ON lv.location_id=locations.id
		WHERE (?=1 OR NOT EXISTS (SELECT 1 FROM location_visibility v
		WHERE v.location_id=locations.id AND v.visibility<>'shared'
		AND (v.visibility<>'private' OR v.owner_id IS NULL OR v.owner_id<>?))) ORDER BY locations.name COLLATE NOCASE LIMIT 100001`, p.visibleArgs()...)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer rows.Close()
	out := []models.Location{}
	for rows.Next() {
		var loc models.Location
		var parent, owner sql.NullInt64
		if err := rows.Scan(&loc.ID, &loc.Name, &parent, &loc.Notes, &loc.Visibility, &owner); err != nil {
			s.fail(w, err)
			return
		}
		if parent.Valid {
			loc.ParentID = &parent.Int64
		}
		if owner.Valid {
			loc.OwnerID = &owner.Int64
		}
		out = append(out, loc)
	}
	if err := rows.Err(); err != nil {
		s.fail(w, err)
		return
	}
	rows.Close()
	if len(out) > 100000 {
		out = out[:100000]
		w.Header().Set("X-Agentic-Truncated", "true")
	}
	// Redact parent_id pointing at a location this principal cannot
	// see (shared child under another member's private parent).
	if !p.Admin {
		visibleIDs := map[int64]bool{}
		for _, loc := range out {
			visibleIDs[loc.ID] = true
		}
		for i := range out {
			if out[i].ParentID != nil && !visibleIDs[*out[i].ParentID] {
				out[i].ParentID = nil
			}
		}
	}
	writeJSON(w, 200, out)
}

func (s *Server) createLocation(w http.ResponseWriter, r *http.Request) {
	var in locationInput
	if !decodeJSON(w, r, &in) {
		return
	}
	if msg := validateLocation(&in); msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	// Check-and-insert in one immediate transaction: two concurrent
	// updates must not be able to create a parent cycle between them.
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	if msg, err := checkParent(r.Context(), tx, 0, in.ParentID); err != nil {
		s.fail(w, err)
		return
	} else if msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	vis, owner, vmsg, forbidden := resolveVisibility(principalFrom(r.Context()), "shared", nil, in.Visibility, in.OwnerID, true)
	if vmsg != "" {
		status, code := 400, "validation"
		if forbidden {
			status, code = 403, "forbidden"
		}
		writeErr(w, status, code, vmsg)
		return
	}
	if ok, err := ownerExists(r.Context(), tx, owner); err != nil {
		s.fail(w, err)
		return
	} else if !ok {
		writeErr(w, 400, "validation", "owner_id does not exist")
		return
	}
	var locCount int
	if err := tx.QueryRowContext(r.Context(),
		`SELECT COUNT(*) FROM (SELECT 1 FROM locations LIMIT ?)`, maxImportRows).Scan(&locCount); err != nil {
		s.fail(w, err)
		return
	}
	if locCount >= maxImportRows {
		writeErr(w, http.StatusInsufficientStorage, "quota_exceeded", "location limit reached")
		return
	}
	res, err := tx.ExecContext(r.Context(), `INSERT INTO locations(name,parent_id,notes) VALUES(?,?,?)`,
		in.Name, nullableInt(in.ParentID), in.Notes)
	if err != nil {
		s.fail(w, err)
		return
	}
	id, _ := res.LastInsertId()
	if err := setLocationVisibility(r.Context(), tx, id, vis, owner); err != nil {
		s.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, 201, models.Location{ID: id, Name: in.Name, ParentID: in.ParentID, Notes: in.Notes, Visibility: vis, OwnerID: owner})
}

func (s *Server) updateLocation(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var in locationInput
	if !decodeJSON(w, r, &in) {
		return
	}
	if msg := validateLocation(&in); msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	curVis, curOwner, _, err := locationVisibility(r.Context(), tx, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	var exists int
	if err := tx.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM locations WHERE id=?`, id).Scan(&exists); err != nil {
		s.fail(w, err)
		return
	}
	if exists == 0 || !canSee(principalFrom(r.Context()), curVis, curOwner) {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	vis, owner, vmsg, forbidden := resolveVisibility(principalFrom(r.Context()), curVis, curOwner, in.Visibility, in.OwnerID, false)
	if vmsg != "" {
		status, code := 400, "validation"
		if forbidden {
			status, code = 403, "forbidden"
		}
		writeErr(w, status, code, vmsg)
		return
	}
	if ok, err := ownerExists(r.Context(), tx, owner); err != nil {
		s.fail(w, err)
		return
	} else if !ok {
		writeErr(w, 400, "validation", "owner_id does not exist")
		return
	}
	// A shared child under another member's private parent is
	// served with parent_id redacted to null; a member saving it
	// back must not silently clear the real parent. Preserve a
	// current parent this principal cannot see when the request
	// sends null (only admin/the parent's owner can clear it).
	var curParent sql.NullInt64
	var curLocName, curLocNotes string
	if err := tx.QueryRowContext(r.Context(), `SELECT parent_id,name,notes FROM locations WHERE id=?`, id).Scan(&curParent, &curLocName, &curLocNotes); err != nil {
		s.fail(w, err)
		return
	}
	preserveParent := false
	if in.ParentID == nil && curParent.Valid && !principalFrom(r.Context()).Admin {
		if visible, err := locationVisibleTo(r.Context(), tx, principalFrom(r.Context()), curParent.Int64); err != nil {
			s.fail(w, err)
			return
		} else if !visible {
			preserveParent = true
			in.ParentID = &curParent.Int64
		}
	}
	if !preserveParent {
		if msg, err := checkParent(r.Context(), tx, id, in.ParentID); err != nil {
			s.fail(w, err)
			return
		} else if msg != "" {
			writeErr(w, 400, "validation", msg)
			return
		}
	}
	sameParent := (curParent.Valid && in.ParentID != nil && curParent.Int64 == *in.ParentID) ||
		(!curParent.Valid && in.ParentID == nil)
	sameOwner := (curOwner == nil && owner == nil) ||
		(curOwner != nil && owner != nil && *curOwner == *owner)
	if curLocName == in.Name && curLocNotes == in.Notes && sameParent && curVis == vis && sameOwner {
		respParent := in.ParentID
		if preserveParent {
			respParent = nil
		}
		writeJSON(w, 200, models.Location{ID: id, Name: in.Name, ParentID: respParent, Notes: in.Notes, Visibility: vis, OwnerID: owner})
		return
	}
	res, err := tx.ExecContext(r.Context(), `UPDATE locations SET name=?,parent_id=?,notes=? WHERE id=?`,
		in.Name, nullableInt(in.ParentID), in.Notes, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if err := setLocationVisibility(r.Context(), tx, id, vis, owner); err != nil {
		s.fail(w, err)
		return
	}
	// Items embed only the location name.
	if curLocName != in.Name {
		if err := touchItemsWhere(r.Context(), tx, touchByLocation, id); err != nil {
			s.fail(w, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	respParent := in.ParentID
	if preserveParent {
		respParent = nil
	}
	writeJSON(w, 200, models.Location{ID: id, Name: in.Name, ParentID: respParent, Notes: in.Notes, Visibility: vis, OwnerID: owner})
}

func (s *Server) deleteLocation(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	force, valid := forceFlag(r)
	if !valid {
		writeErr(w, 400, "validation", "force must be true or false")
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	if visible, err := locationVisibleTo(r.Context(), tx, principalFrom(r.Context()), id); err != nil {
		s.fail(w, err)
		return
	} else if !visible {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var items, children int
	if err := tx.QueryRowContext(r.Context(), `SELECT (SELECT COUNT(*) FROM items WHERE location_id=?),
		(SELECT COUNT(*) FROM locations WHERE parent_id=?)`, id, id).Scan(&items, &children); err != nil {
		s.fail(w, err)
		return
	}
	if (items > 0 || children > 0) && !force {
		// Counts include private items/children of other members;
		// only the admin may see them (cf. deleteCategory).
		if principalFrom(r.Context()).Admin {
			writeErr(w, 409, "conflict", fmt.Sprintf("location is used by %d item(s) and %d child location(s); retry with ?force=true to clear it", items, children))
		} else {
			writeErr(w, 409, "conflict", "location is in use; retry with ?force=true to clear it")
		}
		return
	}
	if force && !principalFrom(r.Context()).Admin && (items > 0 || children > 0) {
		// Force-clearing would touch items/children this member may
		// not be able to see; only admin may force a used location.
		writeErr(w, 403, "forbidden", "only the admin may force-delete a location that is in use")
		return
	}
	if _, err := tx.ExecContext(r.Context(), `UPDATE items SET location_id=NULL,
		updated_at=CASE WHEN updated_at >= ? THEN COALESCE(strftime('%Y-%m-%dT%H:%M:%SZ', updated_at, '+1 second'), ?) ELSE ? END
		WHERE location_id=?`, now(), now(), now(), id); err != nil {
		s.fail(w, err)
		return
	}
	if _, err := tx.ExecContext(r.Context(), `UPDATE locations SET parent_id=NULL WHERE parent_id=?`, id); err != nil {
		s.fail(w, err)
		return
	}
	res, err := tx.ExecContext(r.Context(), `DELETE FROM locations WHERE id=?`, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- tags ---

func (s *Server) listTags(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	// Predicate references items.id; join items so it can filter counts.
	rows, err := s.DB.QueryContext(r.Context(), `SELECT t.id,t.name,COUNT(items.id) FROM tags t
		LEFT JOIN item_tags it ON it.tag_id=t.id
		LEFT JOIN items ON items.id=it.item_id AND (?=1 OR NOT EXISTS (SELECT 1 FROM item_visibility v
		WHERE v.item_id=items.id AND v.visibility<>'shared'
		AND (v.visibility<>'private' OR v.owner_id IS NULL OR v.owner_id<>?)))
		WHERE (?=1 OR NOT EXISTS (SELECT 1 FROM item_tags it2 WHERE it2.tag_id=t.id)
		OR EXISTS (SELECT 1 FROM item_tags it2 JOIN items ON items.id=it2.item_id
			WHERE it2.tag_id=t.id
			AND NOT EXISTS (SELECT 1 FROM item_visibility v WHERE v.item_id=items.id
				AND v.visibility<>'shared' AND (v.visibility<>'private' OR v.owner_id IS NULL OR v.owner_id<>?))))
		GROUP BY t.id ORDER BY t.name_fold LIMIT 100001`, append(p.visibleArgs(), p.visibleArgs()...)...)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer rows.Close()
	out := []models.Tag{}
	for rows.Next() {
		var t models.Tag
		if err := rows.Scan(&t.ID, &t.Name, &t.Count); err != nil {
			s.fail(w, err)
			return
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		s.fail(w, err)
		return
	}
	if len(out) > 100000 {
		out = out[:100000]
		w.Header().Set("X-Agentic-Truncated", "true")
	}
	writeJSON(w, 200, out)
}

func (s *Server) createTag(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len([]rune(in.Name)) > 100 {
		writeErr(w, 400, "validation", "name must be 1-100 characters")
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	var tagCount, tagExists int
	if err := tx.QueryRowContext(r.Context(),
		`SELECT (SELECT COUNT(*) FROM (SELECT 1 FROM tags LIMIT ?)),
		(SELECT COUNT(*) FROM tags WHERE name_fold=?)`, s.tagCap(), db.FoldName(in.Name)).Scan(&tagCount, &tagExists); err != nil {
		s.fail(w, err)
		return
	}
	if tagExists == 0 && tagCount >= s.tagCap() {
		writeErr(w, http.StatusInsufficientStorage, "quota_exceeded", "tag limit reached")
		return
	}
	res, err := tx.ExecContext(r.Context(), `INSERT INTO tags(name,name_fold) VALUES(?,?) ON CONFLICT(name_fold) DO NOTHING`, in.Name, db.FoldName(in.Name))
	if err != nil {
		s.fail(w, err)
		return
	}
	var t models.Tag
	if err := tx.QueryRowContext(r.Context(), `SELECT t.id,t.name,COUNT(items.id) FROM tags t
		LEFT JOIN item_tags it ON it.tag_id=t.id
		LEFT JOIN items ON items.id=it.item_id AND (?=1 OR NOT EXISTS (SELECT 1 FROM item_visibility v
		WHERE v.item_id=items.id AND v.visibility<>'shared'
		AND (v.visibility<>'private' OR v.owner_id IS NULL OR v.owner_id<>?)))
		WHERE t.name_fold=? GROUP BY t.id`,
		append(principalFrom(r.Context()).visibleArgs(), db.FoldName(in.Name))...).Scan(&t.ID, &t.Name, &t.Count); err != nil {
		s.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	status := 200
	if n, _ := res.RowsAffected(); n > 0 {
		status = 201
	}
	writeJSON(w, status, t)
}

func (s *Server) deleteTag(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	if err := touchItemsWhere(ctx, tx, touchByTag, id); err != nil {
		s.fail(w, err)
		return
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM tags WHERE id=?`, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- photos ---

var photoTypes = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

// imageDimensions validates that data really is a decodable image
// header (not just a sniffed magic prefix) and returns its size.
// WebP has no stdlib decoder, so its header is parsed directly.
func imageDimensions(mime string, data []byte) (int, int, error) {
	if mime == "image/webp" {
		return webpDimensions(data)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0, err
	}
	want := map[string]string{"image/jpeg": "jpeg", "image/png": "png", "image/gif": "gif"}[mime]
	if format != want {
		return 0, 0, fmt.Errorf("content is %s, not %s", format, want)
	}
	return cfg.Width, cfg.Height, nil
}

func webpDimensions(data []byte) (int, int, error) {
	// RIFF....WEBP then a VP8 / VP8L / VP8X chunk.
	if len(data) < 21 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return 0, 0, fmt.Errorf("not a WebP file")
	}
	switch string(data[12:16]) {
	case "VP8X":
		if len(data) < 30 {
			return 0, 0, fmt.Errorf("truncated WebP header")
		}
		w := int(uint32(data[24])|uint32(data[25])<<8|uint32(data[26])<<16) + 1
		h := int(uint32(data[27])|uint32(data[28])<<8|uint32(data[29])<<16) + 1
		return w, h, nil
	case "VP8L":
		if len(data) < 25 || data[20] != 0x2f {
			return 0, 0, fmt.Errorf("truncated WebP header")
		}
		bits := binary.LittleEndian.Uint32(data[21:25])
		return int(bits&0x3fff) + 1, int((bits>>14)&0x3fff) + 1, nil
	case "VP8 ":
		if len(data) < 30 || data[23] != 0x9d || data[24] != 0x01 || data[25] != 0x2a {
			return 0, 0, fmt.Errorf("truncated WebP header")
		}
		w := int(binary.LittleEndian.Uint16(data[26:28]) & 0x3fff)
		h := int(binary.LittleEndian.Uint16(data[28:30]) & 0x3fff)
		return w, h, nil
	default:
		return 0, 0, fmt.Errorf("unsupported WebP chunk")
	}
}

// photoDecodeSem bounds concurrent full-image decodes: the pixel
// cap allows a 60M-pixel image, and decoding several at once could
// exhaust memory on a small home server.
var photoDecodeSem = make(chan struct{}, 2)

// validateAndSanitizePhoto fully decodes the image (a valid header
// with a corrupt/truncated body is rejected, as is trailing data
// appended after the image end) and strips metadata containers
// that can carry GPS/location and other private data: JPEG EXIF
// (orientation is preserved in a minimal replacement segment) and
// XMP/comments, PNG eXIf/text chunks, GIF comment/plain-text
// extensions and WebP EXIF/XMP chunks. The image data itself is
// not re-encoded, so quality and animation are preserved.
// WebP has no stdlib decoder, so it gets structural RIFF/chunk
// validation instead of a pixel decode.
func validateAndSanitizePhoto(ctx context.Context, mime string, data []byte) ([]byte, error) {
	if mime != "image/webp" {
		select {
		case photoDecodeSem <- struct{}{}:
			defer func() { <-photoDecodeSem }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		img, format, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		_ = img
		want := map[string]string{"image/jpeg": "jpeg", "image/png": "png", "image/gif": "gif"}[mime]
		if format != want {
			return nil, fmt.Errorf("content is %s, not %s", format, want)
		}
	}
	switch mime {
	case "image/jpeg":
		if len(data) < 2 || data[len(data)-2] != 0xff || data[len(data)-1] != 0xd9 {
			return nil, fmt.Errorf("trailing data after JPEG end")
		}
		return sanitizeJPEG(data)
	case "image/png":
		return sanitizePNG(data)
	case "image/gif":
		return sanitizeGIF(data)
	case "image/webp":
		return sanitizeWebP(data)
	default:
		return nil, fmt.Errorf("unsupported photo type %s", mime)
	}
}

// sanitizeJPEG rebuilds the file from an allowlist of markers.
// Everything else — APPn (EXIF/XMP/ICC/Photoshop IRB/JFXX
// thumbnails), COM comments, unknown markers — is dropped wherever
// it appears, including between the scans of a progressive JPEG:
// entropy-coded scan data is parsed (FF00 stuffing, restart
// markers, fill bytes) rather than copied verbatim to EOF, which
// previously let segments after the first SOS through untouched.
// Only the EXIF orientation survives, in a minimal segment.
func sanitizeJPEG(data []byte) ([]byte, error) {
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return nil, fmt.Errorf("not a JPEG file")
	}
	var segments bytes.Buffer
	var orientation int
	seenSOF, seenSOS := false, false
	pos := 2
	for {
		// Find next marker, skipping fill 0xFF bytes.
		if pos+2 > len(data) || data[pos] != 0xff {
			return nil, fmt.Errorf("malformed JPEG segment")
		}
		marker := data[pos+1]
		for marker == 0xff {
			pos++
			if pos+2 > len(data) {
				return nil, fmt.Errorf("malformed JPEG segment")
			}
			marker = data[pos+1]
		}
		if marker == 0x00 || marker == 0xd8 {
			return nil, fmt.Errorf("malformed JPEG marker")
		}
		if marker == 0xd9 { // EOI
			if !seenSOF || !seenSOS {
				return nil, fmt.Errorf("JPEG has no image scan")
			}
			segments.Write(data[pos : pos+2])
			pos += 2
			if pos != len(data) {
				return nil, fmt.Errorf("trailing data after JPEG end")
			}
			break
		}
		if marker == 0x01 || (marker >= 0xd0 && marker <= 0xd7) {
			// Standalone markers outside scan data: TEM/RSTn carry
			// no payload and no meaning here; drop them.
			pos += 2
			continue
		}
		if pos+4 > len(data) {
			return nil, fmt.Errorf("truncated JPEG segment")
		}
		segLen := int(binary.BigEndian.Uint16(data[pos+2 : pos+4]))
		if segLen < 2 || pos+2+segLen > len(data) {
			return nil, fmt.Errorf("truncated JPEG segment")
		}
		payload := data[pos+4 : pos+2+segLen]
		keep := false
		switch {
		case marker == 0xe0 && bytes.HasPrefix(payload, []byte("JFIF\x00")):
			keep = true // JFIF header only; JFXX extension dropped
		case marker == 0xdb, // DQT
			marker == 0xc4, // DHT
			marker == 0xdd, // DRI
			marker == 0xcc: // DAC (arithmetic conditioning)
			keep = true
		case marker >= 0xc0 && marker <= 0xcf && marker != 0xc4 && marker != 0xc8 && marker != 0xcc:
			// SOFn. Validate frame dimensions here too (the
			// header check only sees the first frame).
			if len(payload) < 6 {
				return nil, fmt.Errorf("truncated JPEG frame header")
			}
			h := int(binary.BigEndian.Uint16(payload[1:3]))
			wd := int(binary.BigEndian.Uint16(payload[3:5]))
			if wd <= 0 || h <= 0 || wd > maxPhotoDim || h > maxPhotoDim ||
				int64(wd)*int64(h) > maxPhotoPixels {
				return nil, fmt.Errorf("JPEG frame dimensions are too large")
			}
			seenSOF = true
			keep = true
		case marker == 0xe1 && bytes.HasPrefix(payload, []byte("Exif\x00\x00")):
			if o := exifOrientation(payload[6:]); o >= 1 && o <= 8 {
				orientation = o
			}
		}
		if marker == 0xda { // SOS: header + entropy-coded scan
			if !seenSOF {
				return nil, fmt.Errorf("JPEG scan before frame header")
			}
			seenSOS = true
			segments.Write(data[pos : pos+2+segLen])
			pos += 2 + segLen
			// Copy scan data until a real marker: FF00 is a stuffed
			// data byte, FFD0-D7 are restart markers, FFFF is fill.
			scanStart := pos
			for {
				if pos >= len(data) {
					return nil, fmt.Errorf("truncated JPEG scan")
				}
				if data[pos] != 0xff {
					pos++
					continue
				}
				if pos+1 >= len(data) {
					return nil, fmt.Errorf("truncated JPEG scan")
				}
				next := data[pos+1]
				if next == 0x00 || (next >= 0xd0 && next <= 0xd7) {
					pos += 2
					continue
				}
				if next == 0xff { // fill byte before a marker
					pos++
					continue
				}
				break
			}
			segments.Write(data[scanStart:pos])
			continue
		}
		if keep {
			segments.Write(data[pos : pos+2+segLen])
		}
		pos += 2 + segLen
	}
	var out bytes.Buffer
	out.Write(data[:2])
	if orientation != 0 {
		out.Write(minimalEXIFSegment(orientation))
	}
	out.Write(segments.Bytes())
	return out.Bytes(), nil
}

// exifOrientation extracts the Orientation tag (0x0112) from a TIFF
// block, or 0 if absent/unparseable. Everything else in the EXIF
// (GPS, timestamps, device serials, thumbnail) is discarded.
func exifOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 0
	}
	var order binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 0
	}
	if order.Uint16(tiff[2:4]) != 42 {
		return 0
	}
	ifd := int(order.Uint32(tiff[4:8]))
	if ifd < 0 || ifd+2 > len(tiff) {
		return 0
	}
	count := int(order.Uint16(tiff[ifd : ifd+2]))
	for i := 0; i < count; i++ {
		entry := ifd + 2 + i*12
		if entry+12 > len(tiff) {
			return 0
		}
		if order.Uint16(tiff[entry:entry+2]) == 0x0112 &&
			order.Uint16(tiff[entry+2:entry+4]) == 3 && // SHORT
			order.Uint32(tiff[entry+4:entry+8]) == 1 {
			return int(order.Uint16(tiff[entry+8 : entry+10]))
		}
	}
	return 0
}

func minimalEXIFSegment(orientation int) []byte {
	// APP1, "Exif\0\0", little-endian TIFF with a single
	// Orientation entry and no next IFD.
	seg := make([]byte, 0, 36)
	seg = append(seg, 0xff, 0xe1, 0x00, 0x22) // length 34 incl. length bytes
	seg = append(seg, []byte("Exif\x00\x00")...)
	seg = append(seg, 'I', 'I', 42, 0, 8, 0, 0, 0) // header, IFD at 8
	seg = append(seg, 1, 0)                        // one entry
	seg = append(seg, 0x12, 0x01, 3, 0, 1, 0, 0, 0)
	seg = append(seg, byte(orientation), 0, 0, 0)
	seg = append(seg, 0, 0, 0, 0) // no next IFD
	return seg
}

// sanitizePNG keeps an allowlist of chunks and drops everything
// else — unknown ancillary chunks, XMP/text/eXIf, iCCP profiles —
// instead of only dropping a denylist. Unknown *critical* chunks
// are rejected (per PNG spec a decoder must not guess at them).
// APNG animation chunks are kept only with validated frame
// geometry (fcTL rectangles inside the IHDR canvas, monotonic
// sequence numbers).
func sanitizePNG(data []byte) ([]byte, error) {
	sig := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	if len(data) < len(sig) || !bytes.Equal(data[:len(sig)], sig) {
		return nil, fmt.Errorf("not a PNG file")
	}
	keep := map[string]bool{
		"IHDR": true, "PLTE": true, "IDAT": true, "IEND": true,
		"tRNS": true, "cHRM": true, "gAMA": true, "sBIT": true,
		"sRGB": true, "bKGD": true, "hIST": true, "pHYs": true,
		"acTL": true, "fcTL": true, "fdAT": true,
	}
	var out bytes.Buffer
	out.Write(sig)
	pos := len(sig)
	seenIHDR, seenIEND, seenIDAT := false, false, false
	var canvasW, canvasH int
	var nextSeq uint32
	seenSeq := false
	for pos < len(data) {
		if pos+12 > len(data) {
			return nil, fmt.Errorf("truncated PNG chunk")
		}
		length := int(binary.BigEndian.Uint32(data[pos : pos+4]))
		chunkType := string(data[pos+4 : pos+8])
		if length < 0 || pos+12+length > len(data) {
			return nil, fmt.Errorf("truncated PNG chunk")
		}
		payload := data[pos+8 : pos+8+length]
		crcStored := binary.BigEndian.Uint32(data[pos+8+length : pos+12+length])
		if crc32.ChecksumIEEE(data[pos+4:pos+8+length]) != crcStored {
			return nil, fmt.Errorf("PNG chunk %s has a bad CRC", chunkType)
		}
		if !seenIHDR && chunkType != "IHDR" {
			return nil, fmt.Errorf("PNG does not start with IHDR")
		}
		switch chunkType {
		case "IHDR":
			if seenIHDR || length != 13 {
				return nil, fmt.Errorf("malformed PNG IHDR")
			}
			canvasW = int(binary.BigEndian.Uint32(payload[0:4]))
			canvasH = int(binary.BigEndian.Uint32(payload[4:8]))
			if canvasW <= 0 || canvasH <= 0 || canvasW > maxPhotoDim || canvasH > maxPhotoDim ||
				int64(canvasW)*int64(canvasH) > maxPhotoPixels {
				return nil, fmt.Errorf("PNG dimensions are too large")
			}
			seenIHDR = true
		case "IDAT":
			seenIDAT = true
		case "fcTL":
			// sequence, width, height, x, y, delay num/den, dispose, blend
			if length != 26 {
				return nil, fmt.Errorf("malformed PNG fcTL")
			}
			seq := binary.BigEndian.Uint32(payload[0:4])
			fw := int(binary.BigEndian.Uint32(payload[4:8]))
			fh := int(binary.BigEndian.Uint32(payload[8:12]))
			fx := int(binary.BigEndian.Uint32(payload[12:16]))
			fy := int(binary.BigEndian.Uint32(payload[16:20]))
			if fw <= 0 || fh <= 0 || fx < 0 || fy < 0 ||
				fx+fw > canvasW || fy+fh > canvasH ||
				int64(fw)*int64(fh) > maxPhotoPixels {
				return nil, fmt.Errorf("PNG animation frame exceeds canvas")
			}
			if seenSeq && seq != nextSeq {
				return nil, fmt.Errorf("PNG animation sequence out of order")
			}
			seenSeq, nextSeq = true, seq+1
		case "fdAT":
			if length < 4 {
				return nil, fmt.Errorf("malformed PNG fdAT")
			}
			seq := binary.BigEndian.Uint32(payload[0:4])
			if seenSeq && seq != nextSeq {
				return nil, fmt.Errorf("PNG animation sequence out of order")
			}
			seenSeq, nextSeq = true, seq+1
		case "acTL":
			if length != 8 || seenIDAT {
				return nil, fmt.Errorf("malformed PNG acTL")
			}
			frames := binary.BigEndian.Uint32(payload[0:4])
			if frames == 0 || frames > 10000 {
				return nil, fmt.Errorf("PNG animation frame count implausible")
			}
		}
		if keep[chunkType] {
			out.Write(data[pos : pos+12+length])
		} else if chunkType[0] >= 'A' && chunkType[0] <= 'Z' {
			// Unknown critical chunk: refuse rather than strip
			// something essential to rendering.
			return nil, fmt.Errorf("unsupported critical PNG chunk %s", chunkType)
		}
		// Unknown/metadata ancillary chunks are stripped.
		pos += 12 + length
		if chunkType == "IEND" {
			seenIEND = true
			break
		}
	}
	if !seenIEND || pos != len(data) {
		return nil, fmt.Errorf("PNG has trailing data or no IEND")
	}
	return out.Bytes(), nil
}

// sanitizeGIF keeps only graphic-control extensions, the
// NETSCAPE2.0 looping application extension, and image data.
// Comment, plain-text, XMP/ICC application and unknown extensions
// are stripped. Every frame rectangle is validated against the
// logical screen (animated frames previously went unchecked, so a
// small header could declare huge later frames).
func sanitizeGIF(data []byte) ([]byte, error) {
	if len(data) < 13 || (string(data[:6]) != "GIF87a" && string(data[:6]) != "GIF89a") {
		return nil, fmt.Errorf("not a GIF file")
	}
	screenW := int(binary.LittleEndian.Uint16(data[6:8]))
	screenH := int(binary.LittleEndian.Uint16(data[8:10]))
	if screenW <= 0 || screenH <= 0 || screenW > maxPhotoDim || screenH > maxPhotoDim ||
		int64(screenW)*int64(screenH) > maxPhotoPixels {
		return nil, fmt.Errorf("GIF dimensions are too large")
	}
	var out bytes.Buffer
	out.Write(data[:13])
	pos := 13
	if data[10]&0x80 != 0 {
		size := 3 << ((data[10] & 0x07) + 1)
		if pos+size > len(data) {
			return nil, fmt.Errorf("truncated GIF colour table")
		}
		out.Write(data[pos : pos+size])
		pos += size
	}
	// readSubBlocks consumes sub-blocks, optionally copying them,
	// and returns their concatenated payload for inspection.
	readSubBlocks := func(dst *bytes.Buffer) ([]byte, error) {
		var payload []byte
		for {
			if pos >= len(data) {
				return nil, fmt.Errorf("truncated GIF sub-blocks")
			}
			n := int(data[pos])
			if pos+1+n > len(data) {
				return nil, fmt.Errorf("truncated GIF sub-blocks")
			}
			if dst != nil {
				dst.Write(data[pos : pos+1+n])
			}
			payload = append(payload, data[pos+1:pos+1+n]...)
			pos += 1 + n
			if n == 0 {
				return payload, nil
			}
		}
	}
	frames := 0
	for {
		if pos >= len(data) {
			return nil, fmt.Errorf("GIF has no trailer")
		}
		switch data[pos] {
		case 0x3b:
			if frames == 0 {
				return nil, fmt.Errorf("GIF has no image frame")
			}
			out.WriteByte(0x3b)
			pos++
			if pos != len(data) {
				return nil, fmt.Errorf("trailing data after GIF trailer")
			}
			return out.Bytes(), nil
		case 0x21:
			if pos+2 > len(data) {
				return nil, fmt.Errorf("truncated GIF extension")
			}
			label := data[pos+1]
			start := pos
			pos += 2
			switch label {
			case 0xf9: // graphic control: keep verbatim
				var buf bytes.Buffer
				if _, err := readSubBlocks(&buf); err != nil {
					return nil, err
				}
				out.Write(data[start : start+2])
				out.Write(buf.Bytes())
			case 0xff: // application: keep only NETSCAPE2.0 looping
				payload, err := readSubBlocks(nil)
				if err != nil {
					return nil, err
				}
				if len(payload) >= 11 && string(payload[:11]) == "NETSCAPE2.0" {
					// Re-emit canonically: app id block + the
					// looping sub-block only.
					out.Write([]byte{0x21, 0xff, 11})
					out.WriteString("NETSCAPE2.0")
					rest := payload[11:]
					if len(rest) == 3 && rest[0] == 1 {
						out.Write([]byte{3, 1, rest[1], rest[2], 0})
					} else {
						out.WriteByte(0)
					}
				}
				// XMP/ICC/other application extensions stripped.
			default:
				// Comment, plain-text and unknown extensions stripped.
				if _, err := readSubBlocks(nil); err != nil {
					return nil, err
				}
			}
		case 0x2c:
			if pos+10 > len(data) {
				return nil, fmt.Errorf("truncated GIF image descriptor")
			}
			left := int(binary.LittleEndian.Uint16(data[pos+1 : pos+3]))
			top := int(binary.LittleEndian.Uint16(data[pos+3 : pos+5]))
			fw := int(binary.LittleEndian.Uint16(data[pos+5 : pos+7]))
			fh := int(binary.LittleEndian.Uint16(data[pos+7 : pos+9]))
			if fw <= 0 || fh <= 0 || left+fw > screenW || top+fh > screenH ||
				int64(fw)*int64(fh) > maxPhotoPixels {
				return nil, fmt.Errorf("GIF frame exceeds logical screen")
			}
			frames++
			if frames > 10000 {
				return nil, fmt.Errorf("GIF has too many frames")
			}
			packed := data[pos+9]
			out.Write(data[pos : pos+10])
			pos += 10
			if packed&0x80 != 0 {
				size := 3 << ((packed & 0x07) + 1)
				if pos+size > len(data) {
					return nil, fmt.Errorf("truncated GIF colour table")
				}
				out.Write(data[pos : pos+size])
				pos += size
			}
			if pos >= len(data) {
				return nil, fmt.Errorf("truncated GIF image data")
			}
			out.WriteByte(data[pos])
			pos++
			if _, err := readSubBlocks(&out); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("malformed GIF block 0x%02x", data[pos])
		}
	}
}

// webpChunkDims extracts VP8/VP8L frame dimensions from a chunk
// payload (used for ANMF sub-chunks).
func webpChunkDims(fourCC string, payload []byte) (int, int, error) {
	switch fourCC {
	case "VP8L":
		if len(payload) < 5 || payload[0] != 0x2f {
			return 0, 0, fmt.Errorf("truncated WebP VP8L")
		}
		bits := binary.LittleEndian.Uint32(payload[1:5])
		return int(bits&0x3fff) + 1, int((bits>>14)&0x3fff) + 1, nil
	case "VP8 ":
		if len(payload) < 10 || payload[3] != 0x9d || payload[4] != 0x01 || payload[5] != 0x2a {
			return 0, 0, fmt.Errorf("truncated WebP VP8")
		}
		return int(binary.LittleEndian.Uint16(payload[6:8]) & 0x3fff),
			int(binary.LittleEndian.Uint16(payload[8:10]) & 0x3fff), nil
	}
	return 0, 0, fmt.Errorf("unsupported WebP chunk %q", fourCC)
}

// sanitizeWebP keeps an allowlist of chunks (image, alpha,
// animation) and strips EXIF, XMP, ICCP and unknown chunks.
// Animated frames (ANMF) are validated: rectangle inside the VP8X
// canvas, sub-chunks allowlisted, embedded frame dimensions
// matching the ANMF header.
func sanitizeWebP(data []byte) ([]byte, error) {
	if len(data) < 20 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return nil, fmt.Errorf("not a WebP file")
	}
	riffSize := int(binary.LittleEndian.Uint32(data[4:8]))
	if riffSize+8 > len(data) || len(data)-(riffSize+8) > 1 {
		return nil, fmt.Errorf("WebP RIFF size does not match file size")
	}
	end := riffSize + 8
	canvasW, canvasH, err := webpDimensions(data)
	if err != nil {
		return nil, err
	}
	if canvasW <= 0 || canvasH <= 0 || canvasW > maxPhotoDim || canvasH > maxPhotoDim ||
		int64(canvasW)*int64(canvasH) > maxPhotoPixels {
		return nil, fmt.Errorf("WebP dimensions are too large")
	}
	var chunks bytes.Buffer
	pos := 12
	first := true
	seenImage, seenAnim, seenANMF, seenVP8X, seenALPH := false, false, false, false, false
	var vp8xFlags byte
	frames := 0
	for pos < end {
		if pos+8 > end {
			return nil, fmt.Errorf("truncated WebP chunk")
		}
		fourCC := string(data[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(data[pos+4 : pos+8]))
		if size < 0 || pos+8+size > end {
			return nil, fmt.Errorf("truncated WebP chunk")
		}
		if first && fourCC != "VP8 " && fourCC != "VP8L" && fourCC != "VP8X" {
			return nil, fmt.Errorf("WebP does not start with an image chunk")
		}
		first = false
		padded := size + (size & 1)
		if pos+8+padded > end {
			padded = size
		}
		payload := data[pos+8 : pos+8+size]
		emit := func(chunk []byte) {
			chunks.Write(chunk)
			if len(chunk)%2 == 1 {
				chunks.WriteByte(0)
			}
		}
		switch fourCC {
		case "VP8 ", "VP8L":
			if seenImage {
				return nil, fmt.Errorf("WebP has multiple image chunks")
			}
			fw, fh, err := webpChunkDims(fourCC, payload)
			if err != nil {
				return nil, err
			}
			if fw != canvasW || fh != canvasH {
				return nil, fmt.Errorf("WebP frame dimensions do not match canvas")
			}
			seenImage = true
			emit(data[pos : pos+8+size])
		case "VP8X":
			// Exactly one VP8X, first, exactly 10 bytes: a second
			// VP8X later in the file previously went unchecked, so
			// its (huge) canvas could bypass the dimension guard
			// for decoders that honour the later header.
			if seenVP8X || pos != 12 {
				return nil, fmt.Errorf("WebP has a misplaced or duplicate VP8X chunk")
			}
			if size != 10 {
				return nil, fmt.Errorf("malformed WebP VP8X")
			}
			seenVP8X = true
			vp8xFlags = payload[0]
			chunk := make([]byte, 8+size)
			copy(chunk, data[pos:pos+8+size])
			// Clear ICC/EXIF/XMP flags: those chunks are stripped.
			chunk[8] &^= 0x20 | 0x08 | 0x04
			emit(chunk)
		case "ANIM":
			if !seenVP8X || vp8xFlags&0x02 == 0 {
				return nil, fmt.Errorf("WebP ANIM without VP8X animation flag")
			}
			if seenAnim {
				return nil, fmt.Errorf("WebP has multiple ANIM chunks")
			}
			if size != 6 {
				return nil, fmt.Errorf("malformed WebP ANIM")
			}
			seenAnim = true
			emit(data[pos : pos+8+size])
		case "ANMF":
			if !seenAnim {
				return nil, fmt.Errorf("WebP ANMF without ANIM")
			}
			if size < 16 {
				return nil, fmt.Errorf("truncated WebP ANMF")
			}
			// x,y stored /2; width-1,height-1; duration; flags.
			fx := int(uint32(payload[0])|uint32(payload[1])<<8|uint32(payload[2])<<16) * 2
			fy := int(uint32(payload[3])|uint32(payload[4])<<8|uint32(payload[5])<<16) * 2
			fw := int(uint32(payload[6])|uint32(payload[7])<<8|uint32(payload[8])<<16) + 1
			fh := int(uint32(payload[9])|uint32(payload[10])<<8|uint32(payload[11])<<16) + 1
			if fw <= 0 || fh <= 0 || fx+fw > canvasW || fy+fh > canvasH ||
				int64(fw)*int64(fh) > maxPhotoPixels {
				return nil, fmt.Errorf("WebP animation frame exceeds canvas")
			}
			frames++
			if frames > 10000 {
				return nil, fmt.Errorf("WebP has too many frames")
			}
			// Rebuild ANMF from allowlisted sub-chunks only.
			var sub bytes.Buffer
			sub.Write(payload[:16])
			sp := 16
			subImage := false
			for sp < len(payload) {
				if sp+8 > len(payload) {
					return nil, fmt.Errorf("truncated WebP frame sub-chunk")
				}
				subCC := string(payload[sp : sp+4])
				subSize := int(binary.LittleEndian.Uint32(payload[sp+4 : sp+8]))
				if subSize < 0 || sp+8+subSize > len(payload) {
					return nil, fmt.Errorf("truncated WebP frame sub-chunk")
				}
				subPayload := payload[sp+8 : sp+8+subSize]
				switch subCC {
				case "VP8 ", "VP8L":
					if subImage {
						return nil, fmt.Errorf("WebP frame has multiple image chunks")
					}
					dw, dh, err := webpChunkDims(subCC, subPayload)
					if err != nil {
						return nil, err
					}
					if dw != fw || dh != fh {
						return nil, fmt.Errorf("WebP frame dimensions do not match ANMF header")
					}
					subImage = true
					sub.Write(payload[sp : sp+8+subSize])
					if subSize%2 == 1 {
						sub.WriteByte(0)
					}
				case "ALPH":
					sub.Write(payload[sp : sp+8+subSize])
					if subSize%2 == 1 {
						sub.WriteByte(0)
					}
				default:
					// Unknown/EXIF/XMP sub-chunks stripped.
				}
				sp += 8 + subSize + (subSize & 1)
				if sp > len(payload) {
					sp = len(payload) // tolerate missing final pad
				}
			}
			if !subImage {
				return nil, fmt.Errorf("WebP animation frame has no image")
			}
			seenANMF = true
			var hdr [8]byte
			copy(hdr[:4], "ANMF")
			binary.LittleEndian.PutUint32(hdr[4:], uint32(sub.Len()))
			chunks.Write(hdr[:])
			emit(sub.Bytes())
		case "ALPH":
			if !seenVP8X || vp8xFlags&0x10 == 0 {
				return nil, fmt.Errorf("WebP ALPH without VP8X alpha flag")
			}
			if seenALPH || seenImage {
				return nil, fmt.Errorf("WebP has a misplaced or duplicate ALPH chunk")
			}
			seenALPH = true
			emit(data[pos : pos+8+size])
		default:
			// EXIF, XMP , ICCP and unknown chunks stripped.
		}
		pos += 8 + padded
	}
	if first || (!seenImage && !seenANMF) {
		return nil, fmt.Errorf("WebP has no image chunk")
	}
	if seenVP8X && vp8xFlags&0x02 != 0 && !seenANMF {
		return nil, fmt.Errorf("WebP animation flag set but no animation frames")
	}
	if seenANMF && seenImage {
		return nil, fmt.Errorf("WebP has both a still image and animation frames")
	}
	var out bytes.Buffer
	out.WriteString("RIFF")
	var sizeBuf [4]byte
	binary.LittleEndian.PutUint32(sizeBuf[:], uint32(4+chunks.Len()))
	out.Write(sizeBuf[:])
	out.WriteString("WEBP")
	out.Write(chunks.Bytes())
	return out.Bytes(), nil
}

var errPhotoCap = errors.New("photo cap reached")
var errPhotoQuota = errors.New("photo storage quota reached")
var errPhotoTotalCap = errors.New("total photo cap reached")

func (s *Server) uploadPhoto(w http.ResponseWriter, r *http.Request) {
	release := s.acquireHeavy(r.Context(), w, "upload")
	if release == nil {
		return
	}
	defer release()
	itemID, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	ctx := r.Context()
	if visible, err := itemVisibleTo(ctx, s.DB, principalFrom(ctx), itemID); err != nil {
		s.fail(w, err)
		return
	} else if !visible {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPhotoBytes+(1<<20))
	file, _, err := r.FormFile("file")
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, 413, "too_large", "photo exceeds 10 MB")
			return
		}
		writeErr(w, 400, "validation", "multipart field 'file' is required (max 10 MB)")
		return
	}
	defer file.Close()
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	data, err := io.ReadAll(io.LimitReader(file, maxPhotoBytes+1))
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(data) == 0 {
		writeErr(w, 400, "validation", "photo file is empty")
		return
	}
	if len(data) > maxPhotoBytes {
		writeErr(w, 413, "too_large", "photo exceeds 10 MB")
		return
	}
	mime := http.DetectContentType(data)
	ext, ok := photoTypes[mime]
	if !ok {
		writeErr(w, 415, "unsupported_media", "only JPEG, PNG, GIF or WebP images are accepted")
		return
	}
	width, height, err := imageDimensions(mime, data)
	if err != nil || width <= 0 || height <= 0 {
		writeErr(w, 415, "unsupported_media", "file is not a valid "+strings.TrimPrefix(mime, "image/")+" image")
		return
	}
	if width > maxPhotoDim || height > maxPhotoDim || int64(width)*int64(height) > maxPhotoPixels {
		writeErr(w, 413, "too_large", "photo dimensions are too large")
		return
	}
	data, err = validateAndSanitizePhoto(ctx, mime, data)
	if err != nil {
		if ctx.Err() != nil {
			return // client went away
		}
		writeErr(w, 415, "unsupported_media", "file is not a valid "+strings.TrimPrefix(mime, "image/")+" image")
		return
	}
	name, err := auth.RandomName(16)
	if err != nil {
		s.fail(w, err)
		return
	}
	filename := name + ext
	path := filepath.Join(s.DataDir, "photos", filename)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		s.fail(w, err)
		return
	}
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		s.fail(w, err)
		return
	}
	if _, err := out.Write(data); err != nil {
		out.Close()
		_ = os.Remove(path)
		s.fail(w, err)
		return
	}
	if err := out.Sync(); err != nil {
		out.Close()
		_ = os.Remove(path)
		s.fail(w, err)
		return
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(path)
		s.fail(w, err)
		return
	}
	// fsync the directory too: syncing only the file does not make
	// the directory entry durable, so a crash could lose the photo
	// while its database row (committed below) survives.
	if err := syncDir(filepath.Dir(path)); err != nil {
		_ = os.Remove(path)
		s.fail(w, err)
		return
	}
	// The per-item cap and the item's existence are checked inside
	// the same immediate transaction as the insert, so concurrent
	// uploads cannot race past the cap. Any failure removes the
	// file just written; a crash between write and commit leaves an
	// orphan that CleanupOrphanPhotos removes.
	ts := now()
	var photoID int64
	err = func() error {
		tx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		// Re-check visibility inside the insert transaction: the
		// pre-upload check raced with a concurrent privatisation /
		// ownership change during the (slow) upload and sanitise.
		if visible, err := itemVisibleTo(ctx, tx, principalFrom(ctx), itemID); err != nil {
			return err
		} else if !visible {
			return errNotFound
		}
		var existing, totalPhotos int
		var totalBytes int64
		if err := tx.QueryRowContext(ctx,
			`SELECT (SELECT COUNT(*) FROM photos WHERE item_id=?),
			        (SELECT COUNT(*) FROM (SELECT 1 FROM photos LIMIT ?)),
			        COALESCE((SELECT SUM(size) FROM photos),0)`,
			itemID, s.photoCap()).Scan(&existing, &totalPhotos, &totalBytes); err != nil {
			return err
		}
		if existing >= maxPhotosPerItm {
			return errPhotoCap
		}
		// Total photo count cap as well as the byte quota: tiny
		// images could otherwise create unbounded rows/files well
		// under 10 GiB (100 per item x the item cap).
		if totalPhotos >= s.photoCap() {
			return errPhotoTotalCap
		}
		quota := s.MaxPhotoTotalBytes
		if quota <= 0 {
			quota = defaultMaxPhotoTotalBytes
		}
		if totalBytes+int64(len(data)) > quota {
			return errPhotoQuota
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO photos(item_id,filename,mime,size,created_at) VALUES(?,?,?,?,?)`,
			itemID, filename, mime, len(data), ts)
		if err != nil {
			return err
		}
		photoID, _ = res.LastInsertId()
		if err := touchItem(ctx, tx, itemID); err != nil {
			return err
		}
		return tx.Commit()
	}()
	if err != nil {
		_ = os.Remove(path)
		switch {
		case errors.Is(err, errNotFound) || isFKErr(err):
			writeErr(w, 404, "not_found", "resource not found")
		case errors.Is(err, errPhotoCap):
			writeErr(w, 409, "conflict", fmt.Sprintf("item already has the maximum of %d photos", maxPhotosPerItm))
		case errors.Is(err, errPhotoTotalCap):
			writeErr(w, http.StatusInsufficientStorage, "quota_exceeded",
				fmt.Sprintf("photo limit reached (%d photos); delete photos before adding more", s.photoCap()))
		case errors.Is(err, errPhotoQuota):
			writeErr(w, http.StatusInsufficientStorage, "quota_exceeded", "photo storage quota reached; delete photos before adding more")
		default:
			s.fail(w, err)
		}
		return
	}
	writeJSON(w, 201, models.Photo{ID: photoID, ItemID: itemID, Filename: filename, Mime: mime, Size: int64(len(data)), CreatedAt: ts})
}

func (s *Server) servePhoto(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var filename, mime string
	var size, itemID int64
	err := s.DB.QueryRowContext(r.Context(), `SELECT filename,mime,size,item_id FROM photos WHERE id=?`, id).Scan(&filename, &mime, &size, &itemID)
	if err == sql.ErrNoRows {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if visible, err := itemVisibleTo(r.Context(), s.DB, principalFrom(r.Context()), itemID); err != nil {
		s.fail(w, err)
		return
	} else if !visible {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	base := filepath.Base(filename)
	f, err := os.Open(filepath.Join(s.DataDir, "photos", base))
	if err != nil {
		s.logger().Warn("photo file missing on disk", "photo_id", id, "file", base)
		writeErr(w, 404, "not_found", "photo file missing on disk")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		s.fail(w, err)
		return
	}
	if !info.Mode().IsRegular() {
		writeErr(w, 404, "not_found", "photo file missing on disk")
		return
	}
	// Re-check visibility after opening: the item may have been
	// made private between the first check and now.
	if visible, err := itemVisibleTo(r.Context(), s.DB, principalFrom(r.Context()), itemID); err != nil {
		s.fail(w, err)
		return
	} else if !visible {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	// Filenames are random and content never changes under a name,
	// so clients may cache immutably; ETag covers revalidation.
	// ServeContent uses the statusWriter's ReadFrom, preserving
	// the sendfile path for the file body.
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Disposition", `inline; filename="`+base+`"`)
	w.Header().Set("ETag", fmt.Sprintf(`"%s-%d"`, base, info.Size()))
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	http.ServeContent(w, r, base, info.ModTime(), f)
}

func (s *Server) deletePhoto(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	var filename string
	var itemID int64
	err = tx.QueryRowContext(ctx, `SELECT filename,item_id FROM photos WHERE id=?`, id).Scan(&filename, &itemID)
	if err == sql.ErrNoRows {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if visible, err := itemVisibleTo(ctx, tx, principalFrom(ctx), itemID); err != nil {
		s.fail(w, err)
		return
	} else if !visible {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM photos WHERE id=?`, id); err != nil {
		s.fail(w, err)
		return
	}
	if err := touchItem(ctx, tx, itemID); err != nil {
		s.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	s.removePhotoFiles([]string{filename})
	w.WriteHeader(http.StatusNoContent)
}

// CleanupOrphanPhotos deletes photo files that no database row
// references (crash between file write and commit, failed file
// removal after delete/import) once they are older than maxAge.
// The age guard protects in-flight uploads, whose file exists
// before its row; callers at startup (before serving, holding the
// data-directory lock) may pass 0. Rows whose file is missing are
// only logged: the file may be on temporarily unavailable storage,
// and deleting the row would lose the record for good.
func (s *Server) CleanupOrphanPhotos(ctx context.Context, maxAge time.Duration) (int, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT filename FROM photos`)
	if err != nil {
		return 0, err
	}
	referenced := map[string]bool{}
	for rows.Next() {
		var f string
		if err := rows.Scan(&f); err != nil {
			rows.Close()
			return 0, err
		}
		referenced[filepath.Base(f)] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	photosDir := filepath.Join(s.DataDir, "photos")
	entries, err := os.ReadDir(photosDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	cutoff := time.Now().Add(-maxAge)
	for _, e := range entries {
		if !e.Type().IsRegular() || referenced[e.Name()] {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(photosDir, e.Name())); err != nil {
			s.logger().Warn("could not remove orphan photo file", "file", e.Name(), "err", err)
			continue
		}
		removed++
	}
	if removed > 0 {
		s.logger().Info("removed orphan photo files", "count", removed)
	}
	return removed, nil
}

// --- loans ---

type loanInput struct {
	Borrower string  `json:"borrower"`
	DueAt    *string `json:"due_at"`
	Notes    string  `json:"notes"`
}

func (s *Server) createLoan(w http.ResponseWriter, r *http.Request) {
	itemID, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var in loanInput
	if !decodeJSON(w, r, &in) {
		return
	}
	in.Borrower = strings.TrimSpace(in.Borrower)
	if in.Borrower == "" || len([]rune(in.Borrower)) > 200 {
		writeErr(w, 400, "validation", "borrower is required (max 200 characters)")
		return
	}
	if msg := checkLen("notes", in.Notes, 2000); msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	if in.DueAt != nil {
		trimmed := strings.TrimSpace(*in.DueAt)
		if trimmed == "" {
			in.DueAt = nil
		} else {
			in.DueAt = &trimmed
		}
	}
	if in.DueAt != nil && !validDate(*in.DueAt) {
		writeErr(w, 400, "validation", "due_at must be YYYY-MM-DD or RFC3339")
		return
	}
	// One immediate transaction plus the partial unique index on
	// active loans: concurrent loan requests cannot both succeed.
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	var title string
	err = tx.QueryRowContext(r.Context(), `SELECT title FROM items WHERE id=?`, itemID).Scan(&title)
	if err == sql.ErrNoRows {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if visible, err := itemVisibleTo(r.Context(), tx, principalFrom(r.Context()), itemID); err != nil {
		s.fail(w, err)
		return
	} else if !visible {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var activeBorrower string
	err = tx.QueryRowContext(r.Context(), `SELECT borrower FROM loans WHERE item_id=? AND returned_at IS NULL
		ORDER BY id DESC LIMIT 1`, itemID).Scan(&activeBorrower)
	if err != nil && err != sql.ErrNoRows {
		s.fail(w, err)
		return
	}
	if err == nil {
		writeErr(w, 409, "conflict", "item is already on loan to "+activeBorrower)
		return
	}
	// Total loan cap (history included), inside the same immediate
	// transaction as the insert. Returning a loan never needs cap
	// headroom, and deleting an item frees its loans.
	var loanCount int
	if err := tx.QueryRowContext(r.Context(),
		`SELECT COUNT(*) FROM (SELECT 1 FROM loans LIMIT ?)`, s.loanCap()).Scan(&loanCount); err != nil {
		s.fail(w, err)
		return
	}
	if loanCount >= s.loanCap() {
		writeErr(w, http.StatusInsufficientStorage, "quota_exceeded",
			fmt.Sprintf("loan limit reached (%d loans); delete items with old loans before recording more", s.loanCap()))
		return
	}
	ts := now()
	var due any
	if in.DueAt != nil {
		due = *in.DueAt
	}
	res, err := tx.ExecContext(r.Context(), `INSERT INTO loans(item_id,borrower,loaned_at,due_at,notes) VALUES(?,?,?,?,?)`,
		itemID, in.Borrower, ts, due, in.Notes)
	if err != nil {
		if isUniqueErr(err) {
			writeErr(w, 409, "conflict", "item is already on loan")
			return
		}
		s.fail(w, err)
		return
	}
	id, _ := res.LastInsertId()
	if err := touchItem(r.Context(), tx, itemID); err != nil {
		s.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		if isUniqueErr(err) {
			writeErr(w, 409, "conflict", "item is already on loan")
			return
		}
		s.fail(w, err)
		return
	}
	writeJSON(w, 201, models.Loan{ID: id, ItemID: itemID, ItemTitle: title, Borrower: in.Borrower, LoanedAt: ts, DueAt: in.DueAt, Notes: in.Notes})
}

func (s *Server) returnLoan(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	var itemID int64
	var returnedAt sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT item_id,returned_at FROM loans WHERE id=?`, id).Scan(&itemID, &returnedAt)
	if err == sql.ErrNoRows {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if visible, err := itemVisibleTo(ctx, tx, principalFrom(ctx), itemID); err != nil {
		s.fail(w, err)
		return
	} else if !visible {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if returnedAt.Valid {
		writeErr(w, 409, "conflict", "loan has already been returned")
		return
	}
	if _, err := tx.ExecContext(ctx, `UPDATE loans SET returned_at=? WHERE id=? AND returned_at IS NULL`, now(), id); err != nil {
		s.fail(w, err)
		return
	}
	if err := touchItem(ctx, tx, itemID); err != nil {
		s.fail(w, err)
		return
	}
	ln, err := s.fetchLoan(ctx, tx, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, 200, ln)
}

func (s *Server) fetchLoan(ctx context.Context, q querier, id int64) (*models.Loan, error) {
	var ln models.Loan
	var due, ret sql.NullString
	err := q.QueryRowContext(ctx, `SELECT loans.id,loans.item_id,items.title,loans.borrower,loans.loaned_at,
		loans.due_at,loans.returned_at,loans.notes FROM loans JOIN items ON items.id=loans.item_id
		WHERE loans.id=?`, id).
		Scan(&ln.ID, &ln.ItemID, &ln.ItemTitle, &ln.Borrower, &ln.LoanedAt, &due, &ret, &ln.Notes)
	if err == sql.ErrNoRows {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	if due.Valid {
		ln.DueAt = &due.String
	}
	if ret.Valid {
		ln.ReturnedAt = &ret.String
	}
	return &ln, nil
}

func (s *Server) listLoans(w http.ResponseWriter, r *http.Request) {
	active := r.URL.Query().Get("active")
	if active != "" && active != "true" && active != "false" {
		writeErr(w, 400, "validation", "active must be true or false")
		return
	}
	fragArgs := principalFrom(r.Context()).visibleArgs()
	// Bounded by default so a huge loan history cannot produce an
	// unbounded response; clients page with limit/offset.
	limit, offset := 1000, 0
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeErr(w, 400, "validation", "limit must be a positive integer")
			return
		}
		limit = min(n, 1000)
	}
	if v := r.URL.Query().Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > maxOffset {
			writeErr(w, 400, "validation", "offset must be between 0 and 1000000")
			return
		}
		offset = n
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT loans.id,loans.item_id,items.title,loans.borrower,loans.loaned_at,
		loans.due_at,loans.returned_at,loans.notes FROM loans JOIN items ON items.id=loans.item_id
		WHERE (?=1 OR NOT EXISTS (SELECT 1 FROM item_visibility v
		WHERE v.item_id=items.id AND v.visibility<>'shared'
		AND (v.visibility<>'private' OR v.owner_id IS NULL OR v.owner_id<>?)))
		AND (?='' OR (?='true' AND loans.returned_at IS NULL)
			OR (?='false' AND loans.returned_at IS NOT NULL))
		ORDER BY loans.loaned_at DESC, loans.id DESC LIMIT ? OFFSET ?`, append(fragArgs, active, active, active, limit, offset)...)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer rows.Close()
	out := []models.Loan{}
	for rows.Next() {
		var ln models.Loan
		var due, ret sql.NullString
		if err := rows.Scan(&ln.ID, &ln.ItemID, &ln.ItemTitle, &ln.Borrower, &ln.LoanedAt, &due, &ret, &ln.Notes); err != nil {
			s.fail(w, err)
			return
		}
		if due.Valid {
			ln.DueAt = &due.String
		}
		if ret.Valid {
			ln.ReturnedAt = &ret.String
		}
		out = append(out, ln)
	}
	if err := rows.Err(); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("X-Agentic-Limit", strconv.Itoa(limit))
	w.Header().Set("X-Agentic-Offset", strconv.Itoa(offset))
	writeJSON(w, 200, out)
}

// --- export / import ---

// ExportDoc is the JSON export/import format. Import replaces all
// inventory data (categories, locations, tags, items, loans) in one
// transaction, preserving IDs. Photo metadata is exported for
// reference but photo files are not embedded, so import validates
// but does not restore the photos field; use `agentic backup` for a
// complete copy. All top-level arrays must be present in an import
// document (export always writes them); a missing or typo'd field
// is rejected rather than treated as "delete everything".
type ExportDoc struct {
	Version    int               `json:"version"`
	ExportedAt string            `json:"exported_at"`
	Categories []models.Category `json:"categories"`
	Locations  []models.Location `json:"locations"`
	Tags       []models.Tag      `json:"tags"`
	Items      []*models.Item    `json:"items"`
	Loans      []models.Loan     `json:"loans"`
	Photos     []models.Photo    `json:"photos"`
}

// exportItemCols adds tags/photo_ids as JSON arrays so export can
// stream items one at a time. They come from two aggregated
// derived tables joined once, not correlated subqueries re-run for
// every item row. The ordered inner selects feed json_group_array
// in tag-fold / photo-id order.
// Single static literal (no concatenation) so the query is plainly
// not dynamically constructed.
const exportItemsQuery = `SELECT items.id, items.title, items.creator, items.category_id,
	COALESCE(c.name,''), items.format, items.platform, items.condition,
	items.location_id, COALESCE(l.name,''), items.barcode, items.isbn,
	items.purchase_price_cents, items.purchase_date, items.purchase_source,
	items.notes, items.rating, items.created_at, items.updated_at,
	COALESCE(iv.visibility,'shared'), iv.owner_id,
	COALESCE(export_tags.tags_json, '[]'),
	COALESCE(export_photos.photo_ids_json, '[]')
	FROM items
	LEFT JOIN categories c ON c.id = items.category_id
	LEFT JOIN locations l ON l.id = items.location_id
	LEFT JOIN item_visibility iv ON iv.item_id = items.id
	LEFT JOIN (
		SELECT item_id, json_group_array(name) AS tags_json FROM (
			SELECT it.item_id AS item_id, t.name AS name
			FROM item_tags it JOIN tags t ON t.id=it.tag_id
			ORDER BY it.item_id, t.name_fold)
		GROUP BY item_id) export_tags ON export_tags.item_id = items.id
	LEFT JOIN (
		SELECT item_id, json_group_array(id) AS photo_ids_json FROM (
			SELECT item_id, id FROM photos ORDER BY item_id, id)
		GROUP BY item_id) export_photos ON export_photos.item_id = items.id
	ORDER BY items.id`

func scanExportItem(rows *sql.Rows) (*models.Item, error) {
	var it models.Item
	var catID, locID, price sql.NullInt64
	var rating sql.NullInt64
	var owner sql.NullInt64
	var tagsJSON, photoIDsJSON string
	err := rows.Scan(&it.ID, &it.Title, &it.Creator, &catID, &it.CategoryName,
		&it.Format, &it.Platform, &it.Condition, &locID, &it.LocationName,
		&it.Barcode, &it.ISBN, &price, &it.PurchaseDate, &it.PurchaseSource,
		&it.Notes, &rating, &it.CreatedAt, &it.UpdatedAt, &it.Visibility, &owner, &tagsJSON, &photoIDsJSON)
	if err != nil {
		return nil, err
	}
	if catID.Valid {
		it.CategoryID = &catID.Int64
	}
	if locID.Valid {
		it.LocationID = &locID.Int64
	}
	if price.Valid {
		it.PurchasePriceCents = &price.Int64
	}
	if rating.Valid {
		v := int(rating.Int64)
		it.Rating = &v
	}
	if owner.Valid {
		it.OwnerID = &owner.Int64
	}
	it.Tags = []string{}
	it.PhotoIDs = []int64{}
	if err := json.Unmarshal([]byte(tagsJSON), &it.Tags); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(photoIDsJSON), &it.PhotoIDs); err != nil {
		return nil, err
	}
	if it.Tags == nil {
		it.Tags = []string{}
	}
	if it.PhotoIDs == nil {
		it.PhotoIDs = []int64{}
	}
	// Active loan is derivable from loans; keep export canonical.
	it.ActiveLoan = nil
	return &it, nil
}

// csvCell neutralises spreadsheet formula injection: a cell starting
// with =, +, -, @, tab or CR is prefixed with a single quote so
// Excel/Sheets treat it as text, not a formula.
func csvCell(v string) string {
	if v == "" {
		return v
	}
	switch v[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + v
	}
	return v
}

func (s *Server) export(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	release := s.acquireHeavy(r.Context(), w, "export")
	if release == nil {
		return
	}
	defer release()
	format := r.URL.Query().Get("format")
	if format == "" {
		format = "json"
	}
	if format != "json" && format != "csv" {
		writeErr(w, 400, "validation", "format must be json or csv")
		return
	}
	// Stream inside one read snapshot: the export is a consistent
	// point-in-time view (an export taken during writes is always
	// re-importable) without loading the inventory into memory.
	// WAL readers do not block writers, so a slow download does
	// not stall the server; it only pins old WAL pages.
	wrote := false
	err := s.readSnapshot(r.Context(), func(q querier) error {
		var err error
		wrote, err = s.streamExport(r.Context(), q, w, format)
		return err
	})
	if err == nil && wrote && format == "json" {
		// Export-reminder bookkeeping (see backup-status). Only a
		// JSON export is a restorable copy, so CSV does not clear
		// the reminder. Best effort: a settings write must not
		// fail a completed export.
		_ = db.SetSettingContext(context.WithoutCancel(r.Context()), s.DB, "last_export_at", now())
	}
	if err != nil {
		if wrote {
			// Headers/body already sent; the client sees a
			// truncated download rather than a corrupt mix of
			// export and error JSON.
			s.logger().Error("export failed mid-stream", "err", err)
			return
		}
		s.fail(w, err)
	}
}

func (s *Server) streamExport(ctx context.Context, q querier, w http.ResponseWriter, format string) (bool, error) {
	flush := func() {
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
	if format == "csv" {
		w.Header().Set("X-Agentic-Reimportable", "false")
		w.Header().Set("X-Agentic-Export-Warning",
			"CSV export is for spreadsheets and cannot be re-imported; use the JSON export or agentic backup for a restorable copy")
		rows, err := q.QueryContext(ctx, exportItemsQuery)
		if err != nil {
			return false, err
		}
		defer rows.Close()
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="agentic-items.csv"`)
		w.WriteHeader(200)
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"id", "title", "creator", "category", "format", "platform", "condition",
			"location", "barcode", "isbn", "purchase_price_cents", "purchase_date", "purchase_source",
			"rating", "tags", "notes", "created_at", "updated_at"})
		n := 0
		for rows.Next() {
			it, err := scanExportItem(rows)
			if err != nil {
				return true, err
			}
			price, rating := "", ""
			if it.PurchasePriceCents != nil {
				price = strconv.FormatInt(*it.PurchasePriceCents, 10)
			}
			if it.Rating != nil {
				rating = strconv.Itoa(*it.Rating)
			}
			row := []string{strconv.FormatInt(it.ID, 10), it.Title, it.Creator, it.CategoryName,
				it.Format, it.Platform, it.Condition, it.LocationName, it.Barcode, it.ISBN, price,
				it.PurchaseDate, it.PurchaseSource, rating, strings.Join(it.Tags, ";"), it.Notes,
				it.CreatedAt, it.UpdatedAt}
			for i := range row {
				row[i] = csvCell(row[i])
			}
			if err := cw.Write(row); err != nil {
				return true, err
			}
			if n++; n%200 == 0 {
				cw.Flush()
				if err := cw.Error(); err != nil {
					return true, err
				}
				flush()
			}
		}
		if err := rows.Err(); err != nil {
			return true, err
		}
		cw.Flush()
		return true, cw.Error()
	}

	// Surface database errors (and establish the snapshot) before
	// committing to a 200 response.
	// Import caps (32 MiB / 100k rows per section) are lower than
	// what an unbounded export can produce. Rather than truncating
	// the user's only copy, export everything and say plainly in
	// headers when this document will not re-import as-is, so the
	// client can warn before relying on it as a backup.
	var catN, locN, tagN, itemN, loanN, photoN int
	var approxBytes int64
	// Estimate in bytes, not characters: length(text) counts
	// characters, so a notes field of multibyte runes (or quotes /
	// backslashes / control characters, which JSON escapes)
	// previously underestimated the document size and the
	// reimportable header could claim true for a document over
	// the 32 MiB import cap. CAST AS BLOB gives UTF-8 bytes;
	// the replace() terms add an escape allowance per quote,
	// backslash and newline; per-row constants cover field names,
	// numbers, nulls and punctuation with headroom. Overestimating
	// (warning unnecessarily) is the safe direction.
	if err := q.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM categories), (SELECT COUNT(*) FROM locations),
		(SELECT COUNT(*) FROM tags), (SELECT COUNT(*) FROM items),
		(SELECT COUNT(*) FROM loans), (SELECT COUNT(*) FROM photos),
		COALESCE((SELECT SUM(length(CAST(title||creator||format||platform||condition||barcode||isbn||purchase_date||purchase_source||notes||created_at||updated_at AS BLOB))
			+ (length(notes)-length(replace(notes,'"','')))
			+ (length(notes)-length(replace(notes,'\','')))
			+ 5*(length(notes)-length(replace(notes,char(10),'')))
			+ 600) FROM items),0) +
		COALESCE((SELECT SUM(length(CAST(name||icon||color||created_at AS BLOB))+200) FROM categories),0) +
		COALESCE((SELECT SUM(length(CAST(name||notes AS BLOB))+200) FROM locations),0) +
		COALESCE((SELECT SUM(length(CAST(name AS BLOB))+120) FROM tags),0) +
		COALESCE((SELECT SUM(length(CAST(borrower||loaned_at||notes AS BLOB))+260) FROM loans),0) +
		COALESCE((SELECT SUM(length(CAST(filename||mime||created_at AS BLOB))+220) FROM photos),0) +
		COALESCE((SELECT SUM(length(CAST(t.name AS BLOB))+12) FROM item_tags it JOIN tags t ON t.id=it.tag_id),0) +
		COALESCE((SELECT SUM(12) FROM photos),0)`).Scan(&catN, &locN, &tagN, &itemN, &loanN, &photoN, &approxBytes); err != nil {
		return false, err
	}
	reimportable := approxBytes <= maxImportBytes &&
		catN <= maxImportRows && locN <= maxImportRows && tagN <= maxImportRows &&
		itemN <= maxImportRows && loanN <= maxImportRows && photoN <= maxImportRows
	if reimportable {
		w.Header().Set("X-Agentic-Reimportable", "true")
	} else {
		w.Header().Set("X-Agentic-Reimportable", "false")
		w.Header().Set("X-Agentic-Export-Warning",
			"this export exceeds the JSON import limits (32 MiB / 100000 rows per section) and cannot be re-imported as-is; use agentic backup for a restorable copy")
	}
	// JSON: write the ExportDoc shape incrementally, one row at a
	// time. Section queries run sequentially on the snapshot.
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="agentic-export.json"`)
	w.WriteHeader(200)
	enc := json.NewEncoder(w)
	writeRaw := func(v string) error {
		_, err := io.WriteString(w, v)
		return err
	}
	writeValue := func(v any) error { return enc.Encode(v) }
	// Encoder adds a newline after each value; that is valid JSON
	// whitespace between tokens.
	exportedAt, _ := json.Marshal(now())
	if err := writeRaw(`{"version":1,"exported_at":` + string(exportedAt)); err != nil {
		return true, err
	}

	section := func(name string, query string, scan func(*sql.Rows) (any, error)) error {
		if err := writeRaw(`,"` + name + `":[`); err != nil {
			return err
		}
		rows, err := q.QueryContext(ctx, query)
		if err != nil {
			return err
		}
		defer rows.Close()
		first := true
		n := 0
		for rows.Next() {
			v, err := scan(rows)
			if err != nil {
				return err
			}
			if !first {
				if err := writeRaw(","); err != nil {
					return err
				}
			}
			first = false
			if err := writeValue(v); err != nil {
				return err
			}
			if n++; n%200 == 0 {
				flush()
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return writeRaw("]")
	}

	if err := section("categories",
		`SELECT id,name,icon,color,created_at FROM categories ORDER BY id`,
		func(rows *sql.Rows) (any, error) {
			var c models.Category
			err := rows.Scan(&c.ID, &c.Name, &c.Icon, &c.Color, &c.CreatedAt)
			return c, err
		}); err != nil {
		return true, err
	}
	if err := section("locations",
		`SELECT locations.id,locations.name,locations.parent_id,locations.notes,
		 COALESCE(lv.visibility,'shared'),lv.owner_id FROM locations
		 LEFT JOIN location_visibility lv ON lv.location_id=locations.id ORDER BY locations.id`,
		func(rows *sql.Rows) (any, error) {
			var loc models.Location
			var parent, owner sql.NullInt64
			err := rows.Scan(&loc.ID, &loc.Name, &parent, &loc.Notes, &loc.Visibility, &owner)
			if parent.Valid {
				loc.ParentID = &parent.Int64
			}
			if owner.Valid {
				loc.OwnerID = &owner.Int64
			}
			return loc, err
		}); err != nil {
		return true, err
	}
	if err := section("tags",
		`SELECT t.id,t.name,COUNT(it.item_id) FROM tags t
		 LEFT JOIN item_tags it ON it.tag_id=t.id GROUP BY t.id ORDER BY t.id`,
		func(rows *sql.Rows) (any, error) {
			var t models.Tag
			err := rows.Scan(&t.ID, &t.Name, &t.Count)
			return t, err
		}); err != nil {
		return true, err
	}
	if err := section("items",
		exportItemsQuery,
		func(rows *sql.Rows) (any, error) { return scanExportItem(rows) }); err != nil {
		return true, err
	}
	if err := section("loans",
		`SELECT id,item_id,borrower,loaned_at,due_at,returned_at,notes FROM loans ORDER BY id`,
		func(rows *sql.Rows) (any, error) {
			var ln models.Loan
			var due, ret sql.NullString
			err := rows.Scan(&ln.ID, &ln.ItemID, &ln.Borrower, &ln.LoanedAt, &due, &ret, &ln.Notes)
			if due.Valid {
				ln.DueAt = &due.String
			}
			if ret.Valid {
				ln.ReturnedAt = &ret.String
			}
			return ln, err
		}); err != nil {
		return true, err
	}
	if err := section("photos",
		`SELECT id,item_id,filename,mime,size,created_at FROM photos ORDER BY id`,
		func(rows *sql.Rows) (any, error) {
			var p models.Photo
			err := rows.Scan(&p.ID, &p.ItemID, &p.Filename, &p.Mime, &p.Size, &p.CreatedAt)
			return p, err
		}); err != nil {
		return true, err
	}
	if err := writeRaw("}\n"); err != nil {
		return true, err
	}
	flush()
	return true, nil
}

// validateImport checks the whole document before anything is
// deleted, so a bad import leaves the existing inventory untouched
// and reports the actual problem instead of a raw SQLite error.
// It also normalises fields in place (trims, empty dates to nil).
func validateImport(doc *ExportDoc) string {
	// Every top-level array must be present. Export always writes
	// them all; a missing array almost certainly means a typo'd
	// field name or a truncated document, and treating it as
	// "empty" would wipe that part of the inventory.
	for _, f := range []struct {
		name    string
		present bool
	}{
		{"categories", doc.Categories != nil},
		{"locations", doc.Locations != nil},
		{"tags", doc.Tags != nil},
		{"items", doc.Items != nil},
		{"loans", doc.Loans != nil},
		{"photos", doc.Photos != nil},
	} {
		if !f.present {
			return f.name + " is required (use [] for none); refusing to treat a missing field as empty"
		}
	}
	if doc.ExportedAt != "" && !validDate(doc.ExportedAt) {
		return "exported_at is not a valid date"
	}
	doc.ExportedAt = normalizeTimestamp(doc.ExportedAt)
	nowT := time.Now().UTC()
	// checkTimestamp validates a stored timestamp field: parseable,
	// not implausibly future, normalised to UTC in place.
	checkTimestamp := func(kind string, id int64, field string, v *string) string {
		if *v == "" {
			return ""
		}
		t, ok := parseDateFlex(*v)
		if !ok {
			return fmt.Sprintf("%s %d: %s is not a valid date", kind, id, field)
		}
		if t.After(nowT.Add(24 * time.Hour)) {
			return fmt.Sprintf("%s %d: %s is in the future", kind, id, field)
		}
		*v = normalizeTimestamp(*v)
		return ""
	}
	const maxRows = maxImportRows
	for _, c := range []struct {
		name string
		n    int
	}{{"categories", len(doc.Categories)}, {"locations", len(doc.Locations)},
		{"tags", len(doc.Tags)}, {"items", len(doc.Items)}, {"loans", len(doc.Loans)},
		{"photos", len(doc.Photos)}} {
		if c.n > maxRows {
			return fmt.Sprintf("too many %s (max %d)", c.name, maxRows)
		}
	}
	// IDs must be positive and unique. ID 0 used to be auto-assigned
	// on insert while references to it could never resolve, leaving
	// half-broken data; export always writes real IDs.
	seenIDs := func(kind string, ids []int64) (map[int64]bool, string) {
		set := map[int64]bool{}
		for _, id := range ids {
			if id <= 0 {
				return nil, fmt.Sprintf("%s id %d must be a positive integer", kind, id)
			}
			if set[id] {
				return nil, fmt.Sprintf("duplicate %s id %d", kind, id)
			}
			set[id] = true
		}
		return set, ""
	}
	catIDs := make([]int64, len(doc.Categories))
	for i, c := range doc.Categories {
		catIDs[i] = c.ID
	}
	categorySet, msg := seenIDs("category", catIDs)
	if msg != "" {
		return msg
	}
	catNames := map[string]bool{}
	for i := range doc.Categories {
		c := &doc.Categories[i]
		in := categoryInput{Name: c.Name, Icon: c.Icon, Color: c.Color}
		if msg := validateNameIconColor(&in); msg != "" {
			return fmt.Sprintf("category %d: %s", c.ID, msg)
		}
		c.Name, c.Icon, c.Color = in.Name, in.Icon, in.Color
		// Same Unicode fold as the database uniqueness, so an
		// export can always be re-imported (Éclair/éclair).
		key := db.FoldName(c.Name)
		if catNames[key] {
			return "duplicate category name " + strconv.Quote(c.Name)
		}
		catNames[key] = true
		if msg := checkTimestamp("category", c.ID, "created_at", &c.CreatedAt); msg != "" {
			return msg
		}
	}

	locIDs := make([]int64, len(doc.Locations))
	for i, l := range doc.Locations {
		locIDs[i] = l.ID
	}
	locationSet, msg := seenIDs("location", locIDs)
	if msg != "" {
		return msg
	}
	parentOf := map[int64]int64{}
	for i := range doc.Locations {
		loc := &doc.Locations[i]
		in := locationInput{Name: loc.Name, ParentID: loc.ParentID, Notes: loc.Notes}
		if msg := validateLocation(&in); msg != "" {
			return fmt.Sprintf("location %d: %s", loc.ID, msg)
		}
		loc.Name, loc.Notes = in.Name, in.Notes
		loc.Visibility = strings.ToLower(strings.TrimSpace(loc.Visibility))
		if loc.Visibility == "" {
			loc.Visibility = "shared" // pre-household export
		}
		if loc.Visibility != "shared" && loc.Visibility != "private" {
			return fmt.Sprintf("location %d: visibility must be shared or private", loc.ID)
		}
		if loc.OwnerID != nil && *loc.OwnerID <= 0 {
			return fmt.Sprintf("location %d: owner_id must be a positive integer", loc.ID)
		}
		if loc.ParentID != nil {
			if *loc.ParentID <= 0 || !locationSet[*loc.ParentID] {
				return fmt.Sprintf("location %d: parent_id %d is not in the import", loc.ID, *loc.ParentID)
			}
			parentOf[loc.ID] = *loc.ParentID
		}
	}
	// Cycle/depth check with memoisation: each location is walked
	// once, so a deep hierarchy is linear, not quadratic.
	const (
		unvisited = 0
		visiting  = 1
		done      = 2
	)
	state := map[int64]int{}
	depthOf := map[int64]int{}
	for _, loc := range doc.Locations {
		if state[loc.ID] == done {
			continue
		}
		var path []int64
		cur := loc.ID
		for {
			if state[cur] == visiting {
				return fmt.Sprintf("location %d: parent chain contains a cycle", loc.ID)
			}
			if state[cur] == done {
				break
			}
			state[cur] = visiting
			path = append(path, cur)
			parent, ok := parentOf[cur]
			if !ok {
				break
			}
			cur = parent
		}
		depth := depthOf[cur]
		if state[cur] != done {
			depth = -1 // cur is the root at the end of path
		}
		for i := len(path) - 1; i >= 0; i-- {
			depth++
			if depth > 100 {
				// Same bound checkParent enforces for API writes;
				// import previously allowed 10000-deep hierarchies
				// that then could not be edited and could overflow
				// recursive clients.
				return fmt.Sprintf("location %d: parent chain too deep (max 100)", loc.ID)
			}
			depthOf[path[i]] = depth
			state[path[i]] = done
		}
	}

	tagIDs := make([]int64, len(doc.Tags))
	for i, t := range doc.Tags {
		tagIDs[i] = t.ID
	}
	if _, msg := seenIDs("tag", tagIDs); msg != "" {
		return msg
	}
	tagNames := map[string]bool{}
	for i := range doc.Tags {
		doc.Tags[i].Name = strings.TrimSpace(doc.Tags[i].Name)
		name := doc.Tags[i].Name
		if name == "" || len([]rune(name)) > 100 {
			return fmt.Sprintf("tag %d: name must be 1-100 characters", doc.Tags[i].ID)
		}
		if doc.Tags[i].Count < 0 {
			return fmt.Sprintf("tag %d: count must not be negative", doc.Tags[i].ID)
		}
		key := db.FoldName(name)
		if tagNames[key] {
			return "duplicate tag name " + strconv.Quote(name)
		}
		tagNames[key] = true
	}

	itemIDs := make([]int64, len(doc.Items))
	for i, it := range doc.Items {
		if it == nil {
			return "items must not contain null"
		}
		itemIDs[i] = it.ID
	}
	itemSet, msg := seenIDs("item", itemIDs)
	if msg != "" {
		return msg
	}
	for _, it := range doc.Items {
		if it.ActiveLoan != nil {
			return fmt.Sprintf("item %d: active_loan is derived from loans and must be null in an import", it.ID)
		}
		in := models.ItemInput{Title: it.Title, Creator: it.Creator, CategoryID: it.CategoryID,
			Format: it.Format, Platform: it.Platform, Condition: it.Condition, LocationID: it.LocationID,
			Barcode: it.Barcode, ISBN: it.ISBN, PurchasePriceCents: it.PurchasePriceCents,
			PurchaseDate: it.PurchaseDate, PurchaseSource: it.PurchaseSource, Notes: it.Notes,
			Rating: it.Rating, Tags: it.Tags}
		if msg := validateItem(&in); msg != "" {
			return fmt.Sprintf("item %d: %s", it.ID, msg)
		}
		it.Title, it.Creator, it.Format, it.Platform = in.Title, in.Creator, in.Format, in.Platform
		it.Condition, it.Barcode, it.ISBN = in.Condition, in.Barcode, in.ISBN
		it.PurchaseDate, it.PurchaseSource, it.Tags = in.PurchaseDate, in.PurchaseSource, in.Tags
		if it.CategoryID != nil && !categorySet[*it.CategoryID] {
			return fmt.Sprintf("item %d: category_id %d is not in the import", it.ID, *it.CategoryID)
		}
		if it.LocationID != nil && !locationSet[*it.LocationID] {
			return fmt.Sprintf("item %d: location_id %d is not in the import", it.ID, *it.LocationID)
		}
		it.Visibility = strings.ToLower(strings.TrimSpace(it.Visibility))
		if it.Visibility == "" {
			it.Visibility = "shared" // pre-household export
		}
		if it.Visibility != "shared" && it.Visibility != "private" {
			return fmt.Sprintf("item %d: visibility must be shared or private", it.ID)
		}
		if it.OwnerID != nil && *it.OwnerID <= 0 {
			return fmt.Sprintf("item %d: owner_id must be a positive integer", it.ID)
		}
		if msg := checkTimestamp("item", it.ID, "created_at", &it.CreatedAt); msg != "" {
			return msg
		}
		if msg := checkTimestamp("item", it.ID, "updated_at", &it.UpdatedAt); msg != "" {
			return msg
		}
		if it.CreatedAt != "" && it.UpdatedAt != "" && it.UpdatedAt < it.CreatedAt {
			return fmt.Sprintf("item %d: updated_at is before created_at", it.ID)
		}
	}

	// The tags section and the tags named on items share one total
	// cap: item tags not in the section are created on import, so
	// counting only the section let an import mint tags past it.
	{
		allTags := make(map[string]bool, len(tagNames))
		for k := range tagNames {
			allTags[k] = true
		}
		for _, it := range doc.Items {
			for _, name := range it.Tags {
				allTags[db.FoldName(strings.TrimSpace(name))] = true
			}
		}
		if len(allTags) > maxTotalTags {
			return fmt.Sprintf("too many tags in total (max %d including item tags)", maxTotalTags)
		}
	}

	loanIDs := make([]int64, len(doc.Loans))
	for i, ln := range doc.Loans {
		loanIDs[i] = ln.ID
	}
	if _, msg := seenIDs("loan", loanIDs); msg != "" {
		return msg
	}
	activeByItem := map[int64]bool{}
	for i := range doc.Loans {
		ln := &doc.Loans[i]
		ln.Borrower = strings.TrimSpace(ln.Borrower)
		if ln.Borrower == "" || len([]rune(ln.Borrower)) > 200 {
			return fmt.Sprintf("loan %d: borrower is required (max 200 characters)", ln.ID)
		}
		if msg := checkLen("notes", ln.Notes, 2000); msg != "" {
			return fmt.Sprintf("loan %d: %s", ln.ID, msg)
		}
		if !itemSet[ln.ItemID] {
			return fmt.Sprintf("loan %d: item_id %d is not in the import", ln.ID, ln.ItemID)
		}
		for _, f := range []struct {
			name string
			v    **string
		}{{"due_at", &ln.DueAt}, {"returned_at", &ln.ReturnedAt}} {
			if *f.v != nil {
				trimmed := strings.TrimSpace(**f.v)
				if trimmed == "" {
					*f.v = nil
				} else if !validDate(trimmed) {
					return fmt.Sprintf("loan %d: %s must be YYYY-MM-DD or RFC3339", ln.ID, f.name)
				} else {
					trimmed = normalizeTimestamp(trimmed)
					*f.v = &trimmed
				}
			}
		}
		if msg := checkTimestamp("loan", ln.ID, "loaned_at", &ln.LoanedAt); msg != "" {
			return msg
		}
		if ln.ReturnedAt != nil && ln.LoanedAt != "" && *ln.ReturnedAt < ln.LoanedAt {
			return fmt.Sprintf("loan %d: returned_at is before loaned_at", ln.ID)
		}
		if ln.DueAt != nil && ln.LoanedAt != "" && *ln.DueAt < ln.LoanedAt {
			return fmt.Sprintf("loan %d: due_at is before loaned_at", ln.ID)
		}
		if ln.ReturnedAt == nil {
			if activeByItem[ln.ItemID] {
				return fmt.Sprintf("item %d has more than one active loan", ln.ItemID)
			}
			activeByItem[ln.ItemID] = true
		}
	}

	// Photo metadata is validated even though the files are not
	// restored by JSON import: it is part of the document, subject
	// to the same row cap as everything else, and a malformed entry
	// indicates a corrupt/typo'd document.
	photoIDs := make([]int64, len(doc.Photos))
	for i, ph := range doc.Photos {
		photoIDs[i] = ph.ID
	}
	if _, msg := seenIDs("photo", photoIDs); msg != "" {
		return msg
	}
	photoFiles := map[string]bool{}
	photosPerItem := map[int64]int{}
	for i := range doc.Photos {
		ph := &doc.Photos[i]
		if !itemSet[ph.ItemID] {
			return fmt.Sprintf("photo %d: item_id %d is not in the import", ph.ID, ph.ItemID)
		}
		photosPerItem[ph.ItemID]++
		if photosPerItem[ph.ItemID] > maxPhotosPerItm {
			return fmt.Sprintf("item %d has more than %d photos", ph.ItemID, maxPhotosPerItm)
		}
		if ph.Filename == "" || len(ph.Filename) > 255 ||
			ph.Filename != filepath.Base(ph.Filename) ||
			strings.ContainsAny(ph.Filename, `/\`) ||
			ph.Filename == "." || ph.Filename == ".." {
			return fmt.Sprintf("photo %d: filename must be a plain file name", ph.ID)
		}
		if photoFiles[ph.Filename] {
			return "duplicate photo filename " + strconv.Quote(ph.Filename)
		}
		photoFiles[ph.Filename] = true
		ext, ok := photoTypes[ph.Mime]
		if !ok {
			return fmt.Sprintf("photo %d: mime must be image/jpeg, image/png, image/gif or image/webp", ph.ID)
		}
		if !strings.HasSuffix(strings.ToLower(ph.Filename), ext) {
			return fmt.Sprintf("photo %d: filename extension does not match mime %s", ph.ID, ph.Mime)
		}
		if ph.Size <= 0 || ph.Size > maxPhotoBytes {
			return fmt.Sprintf("photo %d: size must be between 1 and %d", ph.ID, maxPhotoBytes)
		}
		if msg := checkTimestamp("photo", ph.ID, "created_at", &ph.CreatedAt); msg != "" {
			return msg
		}
	}
	return ""
}

func (s *Server) importData(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	release := s.acquireHeavy(r.Context(), w, "import")
	if release == nil {
		return
	}
	defer release()
	// Imports can be larger than ordinary requests.
	var doc ExportDoc
	if !decodeJSONLimit(w, r, &doc, maxImportBytes) {
		return
	}
	if doc.Version != 1 {
		writeErr(w, 400, "validation", "version must be 1")
		return
	}
	if msg := validateImport(&doc); msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}

	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	// Photo rows are cleared by import; remember the files so they
	// can be removed from disk once the transaction commits.
	prows, err := tx.QueryContext(ctx, `SELECT filename FROM photos`)
	if err != nil {
		s.fail(w, err)
		return
	}
	var oldPhotoFiles []string
	for prows.Next() {
		var f string
		if err := prows.Scan(&f); err != nil {
			prows.Close()
			s.fail(w, err)
			return
		}
		oldPhotoFiles = append(oldPhotoFiles, f)
	}
	prows.Close()
	if err := prows.Err(); err != nil {
		s.fail(w, err)
		return
	}
	// Constraint failures are the document's fault (400); anything
	// else is a server/database failure and must be reported as
	// such, not mislabelled as bad input.
	failImport := func(what string, err error) {
		if errors.Is(err, errTagQuota) {
			writeErr(w, http.StatusInsufficientStorage, "quota_exceeded",
				fmt.Sprintf("tag limit reached (%d tags); existing data was left unchanged", s.tagCap()))
			return
		}
		if isConstraintErr(err) {
			s.logger().Warn("import rejected by constraint", "stage", what, "err", err)
			writeErr(w, 400, "validation", what+" import failed; existing data was left unchanged")
			return
		}
		s.logger().Error("import failed", "stage", what, "err", err)
		writeErr(w, 500, "internal", "internal server error")
	}
	// Drop the FTS triggers for the bulk delete/load (recreated
	// below, then the index is rebuilt once) instead of maintaining
	// the index row by row and then rebuilding it anyway. DDL is
	// transactional in SQLite, so a rollback restores them.
	triggerSQL, err := captureFTSTriggers(ctx, tx)
	if err != nil {
		s.fail(w, err)
		return
	}
	// Full literal statements: no SQL text is assembled from parts.
	dropStmts := []string{
		`DROP TRIGGER IF EXISTS items_fts_ai`,
		`DROP TRIGGER IF EXISTS items_fts_ad`,
		`DROP TRIGGER IF EXISTS items_fts_au`,
	}
	// Delta-sync triggers would record one change per imported row;
	// drop them too and leave a single reset marker (below) so sync
	// clients take a fresh snapshot instead of replaying the import.
	for _, stmt := range db.SyncTriggerSQL {
		name := strings.Fields(stmt)[2]
		dropStmts = append(dropStmts, "DROP TRIGGER IF EXISTS "+name)
	}
	for _, stmt := range dropStmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			s.fail(w, err)
			return
		}
	}
	// Defer FK checks to commit so location parent ordering is forgiving.
	if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys = ON`); err != nil {
		s.fail(w, err)
		return
	}
	for _, stmt := range []string{
		`DELETE FROM loans`, `DELETE FROM item_tags`, `DELETE FROM photos`,
		`DELETE FROM items`, `DELETE FROM tags`, `DELETE FROM locations`, `DELETE FROM categories`,
		// Stored idempotency responses may reference replaced
		// inventory; clear completed ones. In-flight claims
		// (status=0) are preserved: deleting them let a concurrent
		// duplicate of a still-running create execute a second
		// time, and deleted this import's own claim.
		`DELETE FROM idempotency_keys WHERE status <> 0`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			s.fail(w, err)
			return
		}
	}
	ts := now()
	// Preload household user ids once: importOwner previously ran
	// one query per location and per item (up to 200k queries).
	ownerSet := map[int64]bool{}
	{
		orows, err := tx.QueryContext(ctx, `SELECT id FROM household_users WHERE revoked_at=''`)
		if err != nil {
			s.fail(w, err)
			return
		}
		for orows.Next() {
			var id int64
			if err := orows.Scan(&id); err != nil {
				orows.Close()
				s.fail(w, err)
				return
			}
			ownerSet[id] = true
		}
		orows.Close()
		if err := orows.Err(); err != nil {
			s.fail(w, err)
			return
		}
	}
	mapOwner := func(owner *int64) *int64 {
		if owner == nil || !ownerSet[*owner] {
			return nil
		}
		return owner
	}
	prepare := func(query string) (*sql.Stmt, error) {
		return tx.PrepareContext(ctx, query)
	}
	insertCategory, err := prepare(`INSERT INTO categories(id,name,name_fold,icon,color,created_at) VALUES(?,?,?,?,?,?)`)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer insertCategory.Close()
	for _, c := range doc.Categories {
		created := c.CreatedAt
		if created == "" {
			created = ts
		}
		if _, err := insertCategory.ExecContext(ctx,
			c.ID, c.Name, db.FoldName(c.Name), c.Icon, c.Color, created); err != nil {
			failImport("category", err)
			return
		}
	}
	insertLocation, err := prepare(`INSERT INTO locations(id,name,parent_id,notes) VALUES(?,?,?,?)`)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer insertLocation.Close()
	insertLocVis, err := prepare(`INSERT INTO location_visibility(location_id,owner_id,visibility) VALUES(?,?,?)`)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer insertLocVis.Close()
	insertItemVis, err := prepare(`INSERT INTO item_visibility(item_id,owner_id,visibility) VALUES(?,?,?)`)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer insertItemVis.Close()
	for _, loc := range doc.Locations {
		if _, err := insertLocation.ExecContext(ctx,
			loc.ID, loc.Name, nullableInt(loc.ParentID), loc.Notes); err != nil {
			failImport("location", err)
			return
		}
		if _, err := insertLocVis.ExecContext(ctx, loc.ID, nullableInt(mapOwner(loc.OwnerID)), loc.Visibility); err != nil {
			failImport("location visibility", err)
			return
		}
	}
	// Tags first (preserving IDs, including ones no item uses) so
	// the tag writer below reuses them by folded name.
	insertTag, err := prepare(`INSERT INTO tags(id,name,name_fold) VALUES(?,?,?)`)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer insertTag.Close()
	for _, t := range doc.Tags {
		if _, err := insertTag.ExecContext(ctx, t.ID, t.Name, db.FoldName(t.Name)); err != nil {
			failImport("tag", err)
			return
		}
	}
	insertItem, err := prepare(`INSERT INTO items(id,title,creator,category_id,format,platform,condition,
		location_id,barcode,isbn,purchase_price_cents,purchase_date,purchase_source,notes,rating,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer insertItem.Close()
	tw, err := newTagWriter(ctx, tx, s.tagCap())
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tw.close()
	if err := tw.preload(tx); err != nil {
		s.fail(w, err)
		return
	}
	for _, it := range doc.Items {
		created, updated := it.CreatedAt, it.UpdatedAt
		if created == "" {
			created = ts
		}
		if updated == "" {
			updated = created
		}
		if _, err := insertItem.ExecContext(ctx,
			it.ID, it.Title, it.Creator, nullableInt(it.CategoryID), it.Format, it.Platform,
			it.Condition, nullableInt(it.LocationID), it.Barcode, it.ISBN,
			nullableInt(it.PurchasePriceCents), it.PurchaseDate, it.PurchaseSource, it.Notes,
			nullableRating(it.Rating), created, updated); err != nil {
			failImport("item", err)
			return
		}
		if _, err := insertItemVis.ExecContext(ctx, it.ID, nullableInt(mapOwner(it.OwnerID)), it.Visibility); err != nil {
			failImport("item visibility", err)
			return
		}
		if err := tw.setNew(it.ID, it.Tags); err != nil {
			failImport("item tags", err)
			return
		}
	}
	insertLoan, err := prepare(`INSERT INTO loans(id,item_id,borrower,loaned_at,due_at,returned_at,notes)
		VALUES(?,?,?,?,?,?,?)`)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer insertLoan.Close()
	for _, ln := range doc.Loans {
		var due, ret any
		if ln.DueAt != nil {
			due = *ln.DueAt
		}
		if ln.ReturnedAt != nil {
			ret = *ln.ReturnedAt
		}
		loaned := ln.LoanedAt
		if loaned == "" {
			loaned = ts
		}
		if _, err := insertLoan.ExecContext(ctx,
			ln.ID, ln.ItemID, ln.Borrower, loaned, due, ret, ln.Notes); err != nil {
			failImport("loan", err)
			return
		}
	}
	for _, stmt := range triggerSQL {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			s.fail(w, err)
			return
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO items_fts(items_fts) VALUES('rebuild')`); err != nil {
		s.fail(w, err)
		return
	}
	for _, stmt := range db.SyncTriggerSQL {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			s.fail(w, err)
			return
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sync_changes`); err != nil {
		s.fail(w, err)
		return
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO sync_changes(entity,entity_id,action,changed_at) VALUES('reset',0,'reset',?)`, ts); err != nil {
		s.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		failImport("import", err)
		return
	}
	s.removePhotoFiles(oldPhotoFiles)
	// Clear any pre-existing orphan photo files too (age-guarded so
	// an in-flight upload is never deleted). WithoutCancel: the
	// import has committed, so cleanup should finish even if the
	// client disconnects, while keeping the request's values.
	if _, err := s.CleanupOrphanPhotos(context.WithoutCancel(ctx), time.Hour); err != nil {
		s.logger().Warn("orphan photo cleanup after import failed", "err", err)
	}
	writeJSON(w, 200, map[string]any{
		"imported": map[string]int{
			"categories": len(doc.Categories), "locations": len(doc.Locations),
			"tags": len(doc.Tags), "items": len(doc.Items), "loans": len(doc.Loans),
		},
		"note": "photo files are not part of JSON import; existing photo records and files were cleared",
	})
}

// captureFTSTriggers returns the current FTS trigger definitions so
// import can drop and faithfully recreate them, falling back to the
// canonical definitions if any are missing.
func captureFTSTriggers(ctx context.Context, tx *sql.Tx) ([]string, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type='trigger'
		 AND name IN ('items_fts_ai','items_fts_ad','items_fts_au') AND sql IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var stmt string
		if err := rows.Scan(&stmt); err != nil {
			return nil, err
		}
		out = append(out, stmt)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) != 3 {
		return db.FTSTriggerSQL, nil
	}
	return out, nil
}

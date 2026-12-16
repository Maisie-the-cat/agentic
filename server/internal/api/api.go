// Package api implements the /api/v1 HTTP API.
package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"net"
	"net/http"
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
	maxPhotoDim     = 20_000
	maxOffset       = 1_000_000
)

var errNotFound = errors.New("not found")

type Server struct {
	DB       *sql.DB
	DataDir  string
	Version  string
	EnvToken string // AGENTIC_TOKEN; if set it overrides the stored hash
	Log      *slog.Logger

	mu      sync.Mutex
	limiter *authLimiter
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
)

func (l *authLimiter) limited(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(ip, now)
	return len(l.failures[ip]) >= authFailLimit
}

func (l *authLimiter) recordFailure(ip string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.failures) > 4096 { // bound memory under address churn
		for k := range l.failures {
			l.prune(k, now)
			if len(l.failures[k]) == 0 {
				delete(l.failures, k)
			}
		}
	}
	l.prune(ip, now)
	l.failures[ip] = append(l.failures[ip], now)
}

func (l *authLimiter) recordSuccess(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failures, ip)
}

func (l *authLimiter) prune(ip string, now time.Time) {
	cutoff := now.Add(-authFailWindow)
	kept := l.failures[ip][:0]
	for _, t := range l.failures[ip] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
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

func clientIP(r *http.Request) string {
	// X-Forwarded-For is deliberately ignored: there is no trusted
	// proxy in front of this server, so it would be spoofable.
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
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
	// Methodless patterns catch the right path with the wrong method
	// so clients get 405 (with Allow) instead of a misleading 404.
	for path, allow := range map[string]string{
		"/api/v1/health":            "GET",
		"/api/v1/items":             "GET, POST",
		"/api/v1/items/{id}":        "GET, PUT, DELETE",
		"/api/v1/items/{id}/photos": "POST",
		"/api/v1/items/{id}/loan":   "POST",
		"/api/v1/photos/{id}":       "GET, DELETE",
		"/api/v1/categories":        "GET, POST",
		"/api/v1/categories/{id}":   "PUT, DELETE",
		"/api/v1/locations":         "GET, POST",
		"/api/v1/locations/{id}":    "PUT, DELETE",
		"/api/v1/tags":              "GET, POST",
		"/api/v1/tags/{id}":         "DELETE",
		"/api/v1/loans":             "GET",
		"/api/v1/loans/{id}/return": "POST",
		"/api/v1/stats":             "GET",
		"/api/v1/export":            "GET",
		"/api/v1/import":            "POST",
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
			gzipOK: r.Method != http.MethodHead && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip")}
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
		if r.URL.Path != "/api/v1/health" {
			ip := clientIP(r)
			limiter := s.authLimiter()
			if limiter.limited(ip, start) {
				sw.Header().Set("Retry-After", "60")
				writeErr(sw, http.StatusTooManyRequests, "rate_limited", "too many failed authentication attempts; retry later")
				return
			}
			ok, err := s.authorized(r)
			if err != nil {
				s.logger().Error("auth check failed", "err", err, "request_id", reqID)
				writeErr(sw, http.StatusInternalServerError, "internal", "internal server error")
				return
			}
			if !ok {
				limiter.recordFailure(ip, time.Now())
				sw.Header().Set("WWW-Authenticate", `Bearer realm="agentic"`)
				writeErr(sw, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token")
				return
			}
			limiter.recordSuccess(ip)
		}
		next.ServeHTTP(sw, r)
	})
}

// authorized reports whether the bearer token is valid. The stored
// hash is read on every request so `agentic token` rotation takes
// effect without restarting the server.
func (s *Server) authorized(r *http.Request) (bool, error) {
	h := r.Header.Get("Authorization")
	if len(h) < 8 || !strings.EqualFold(h[:7], "Bearer ") {
		return false, nil
	}
	token := strings.TrimSpace(h[7:])
	if token == "" || strings.ContainsAny(token, " \t") {
		return false, nil
	}
	if s.EnvToken != "" {
		return auth.Verify(token, auth.Hash(s.EnvToken)), nil
	}
	hash, err := db.GetSetting(s.DB, db.TokenHashKey)
	if err != nil {
		return false, err
	}
	if hash == "" {
		return false, nil
	}
	return auth.Verify(token, hash), nil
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
	if err := dec.Decode(v); err != nil {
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

// querier is satisfied by *sql.DB and *sql.Tx.
type querier interface {
	QueryRow(query string, args ...any) *sql.Row
}

func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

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
	if in.PurchasePriceCents != nil && *in.PurchasePriceCents < 0 {
		return "purchase_price_cents must be >= 0"
	}
	if !validDate(in.PurchaseDate) {
		return "purchase_date must be YYYY-MM-DD or RFC3339"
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

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.DB.PingContext(ctx); err != nil {
		s.logger().Error("health check: database unreachable", "err", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "error", "version": s.Version})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": s.Version})
}

// --- items ---

const itemCols = `items.id, items.title, items.creator, items.category_id,
	COALESCE(c.name,''), items.format, items.platform, items.condition,
	items.location_id, COALESCE(l.name,''), items.barcode, items.isbn,
	items.purchase_price_cents, items.purchase_date, items.purchase_source,
	items.notes, items.rating, items.created_at, items.updated_at`

const itemFrom = ` FROM items
	LEFT JOIN categories c ON c.id = items.category_id
	LEFT JOIN locations l ON l.id = items.location_id`

func scanItem(row interface{ Scan(...any) error }) (*models.Item, error) {
	var it models.Item
	var catID, locID, price sql.NullInt64
	var rating sql.NullInt64
	err := row.Scan(&it.ID, &it.Title, &it.Creator, &catID, &it.CategoryName,
		&it.Format, &it.Platform, &it.Condition, &locID, &it.LocationName,
		&it.Barcode, &it.ISBN, &price, &it.PurchaseDate, &it.PurchaseSource,
		&it.Notes, &rating, &it.CreatedAt, &it.UpdatedAt)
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
	it.Tags = []string{}
	it.PhotoIDs = []int64{}
	return &it, nil
}

// enrich fills tags, photo_ids and active_loan for one item.
func (s *Server) enrich(it *models.Item) error {
	return s.enrichBatch([]*models.Item{it})
}

// enrichBatch fills tags, photo_ids and active_loan for many items in
// three queries total (not three per item).
func (s *Server) enrichBatch(items []*models.Item) error {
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

	rows, err := s.DB.Query(`SELECT it.item_id, t.name FROM item_tags it
		JOIN tags t ON t.id=it.tag_id
		WHERE it.item_id IN (SELECT value FROM json_each(?))
		ORDER BY it.item_id, t.name COLLATE NOCASE`, string(idsJSON))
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

	prows, err := s.DB.Query(`SELECT item_id, id FROM photos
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

	lrows, err := s.DB.Query(`SELECT loans.id,loans.item_id,items.title,loans.borrower,
		loans.loaned_at,loans.due_at,loans.returned_at,loans.notes
		FROM loans JOIN items ON items.id=loans.item_id
		WHERE loans.item_id IN (SELECT value FROM json_each(?))
		AND loans.returned_at IS NULL
		ORDER BY loans.id`, string(idsJSON))
	if err != nil {
		return err
	}
	defer lrows.Close()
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
	return lrows.Err()
}

func (s *Server) fetchItem(id int64) (*models.Item, error) {
	it, err := scanItem(s.DB.QueryRow(`SELECT `+itemCols+itemFrom+` WHERE items.id=?`, id))
	if err == sql.ErrNoRows {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := s.enrich(it); err != nil {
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
			WHERE it.item_id=items.id AND t.name=? COLLATE NOCASE)`)
		args = append(args, v)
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
	var total int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM items`+join+whereSQL, args...).Scan(&total); err != nil {
		s.fail(w, err)
		return
	}
	rows, err := s.DB.Query(`SELECT `+itemCols+itemFrom+join+whereSQL+
		` ORDER BY `+order+` LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		s.fail(w, err)
		return
	}
	items := []*models.Item{}
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			rows.Close()
			s.fail(w, err)
			return
		}
		items = append(items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.enrichBatch(items); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "total": total})
}

// checkRefs verifies category/location exist; returns error message
// or "". Pass the transaction so the check and the write are atomic
// against a concurrent category/location delete.
func checkRefs(q querier, in *models.ItemInput) (string, error) {
	for _, ref := range []struct {
		id    *int64
		table string
		field string
	}{{in.CategoryID, "categories", "category_id"}, {in.LocationID, "locations", "location_id"}} {
		if ref.id == nil {
			continue
		}
		var n int
		if err := q.QueryRow(`SELECT COUNT(*) FROM `+ref.table+` WHERE id=?`, *ref.id).Scan(&n); err != nil {
			return "", err
		}
		if n == 0 {
			return ref.field + " does not exist", nil
		}
	}
	return "", nil
}

func setTags(tx *sql.Tx, itemID int64, names []string) error {
	if _, err := tx.Exec(`DELETE FROM item_tags WHERE item_id=?`, itemID); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, name := range names {
		name = strings.TrimSpace(name)
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		if _, err := tx.Exec(`INSERT INTO tags(name) VALUES(?) ON CONFLICT(name) DO NOTHING`, name); err != nil {
			return err
		}
		var tagID int64
		if err := tx.QueryRow(`SELECT id FROM tags WHERE name=? COLLATE NOCASE`, name).Scan(&tagID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO item_tags(item_id,tag_id) VALUES(?,?)`, itemID, tagID); err != nil {
			return err
		}
	}
	return nil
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
	tx, err := s.DB.Begin()
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	if msg, err := checkRefs(tx, &in); err != nil {
		s.fail(w, err)
		return
	} else if msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	ts := now()
	res, err := tx.Exec(`INSERT INTO items(title,creator,category_id,format,platform,condition,
		location_id,barcode,isbn,purchase_price_cents,purchase_date,purchase_source,notes,rating,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		in.Title, in.Creator, nullableInt(in.CategoryID), in.Format, in.Platform, in.Condition,
		nullableInt(in.LocationID), in.Barcode, in.ISBN, nullableInt(in.PurchasePriceCents),
		in.PurchaseDate, in.PurchaseSource, in.Notes, nullableRating(in.Rating), ts, ts)
	if err != nil {
		if isFKErr(err) {
			writeErr(w, 400, "validation", "category_id or location_id does not exist")
			return
		}
		s.fail(w, err)
		return
	}
	id, _ := res.LastInsertId()
	if err := setTags(tx, id, in.Tags); err != nil {
		s.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	it, err := s.fetchItem(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, 201, it)
}

func (s *Server) getItemHandler(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	it, err := s.fetchItem(id)
	if err != nil {
		s.fail(w, err)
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
	tx, err := s.DB.Begin()
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	if msg, err := checkRefs(tx, &in); err != nil {
		s.fail(w, err)
		return
	} else if msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	res, err := tx.Exec(`UPDATE items SET title=?,creator=?,category_id=?,format=?,platform=?,
		condition=?,location_id=?,barcode=?,isbn=?,purchase_price_cents=?,purchase_date=?,
		purchase_source=?,notes=?,rating=?,updated_at=? WHERE id=?`,
		in.Title, in.Creator, nullableInt(in.CategoryID), in.Format, in.Platform, in.Condition,
		nullableInt(in.LocationID), in.Barcode, in.ISBN, nullableInt(in.PurchasePriceCents),
		in.PurchaseDate, in.PurchaseSource, in.Notes, nullableRating(in.Rating), now(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if err := setTags(tx, id, in.Tags); err != nil {
		s.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	it, err := s.fetchItem(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, 200, it)
}

func (s *Server) deleteItem(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	tx, err := s.DB.Begin()
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT filename FROM photos WHERE item_id=?`, id)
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
	res, err := tx.Exec(`DELETE FROM items WHERE id=?`, id)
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
	rows, err := s.DB.Query(`SELECT id,name,icon,color,created_at FROM categories ORDER BY name COLLATE NOCASE`)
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
	ts := now()
	res, err := s.DB.Exec(`INSERT INTO categories(name,icon,color,created_at) VALUES(?,?,?,?)`,
		in.Name, in.Icon, in.Color, ts)
	if err != nil {
		if isUniqueErr(err) {
			writeErr(w, 409, "conflict", "category name already exists")
			return
		}
		s.fail(w, err)
		return
	}
	id, _ := res.LastInsertId()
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
	tx, err := s.DB.Begin()
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE categories SET name=?,icon=?,color=? WHERE id=?`, in.Name, in.Icon, in.Color, id)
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
	var c models.Category
	err = tx.QueryRow(`SELECT id,name,icon,color,created_at FROM categories WHERE id=?`, id).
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
	tx, err := s.DB.Begin()
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	var inUse int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM items WHERE category_id=?`, id).Scan(&inUse); err != nil {
		s.fail(w, err)
		return
	}
	if inUse > 0 && !force {
		writeErr(w, 409, "conflict", fmt.Sprintf("category is used by %d item(s); retry with ?force=true to clear it on those items", inUse))
		return
	}
	if _, err := tx.Exec(`UPDATE items SET category_id=NULL WHERE category_id=?`, id); err != nil {
		s.fail(w, err)
		return
	}
	res, err := tx.Exec(`DELETE FROM categories WHERE id=?`, id)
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
	Name     string `json:"name"`
	ParentID *int64 `json:"parent_id"`
	Notes    string `json:"notes"`
}

// checkParent validates existence and rejects cycles. selfID 0 on create.
func checkParent(q querier, selfID int64, parentID *int64) (string, error) {
	if parentID == nil {
		return "", nil
	}
	if *parentID <= 0 {
		return "parent_id must be a positive integer", nil
	}
	if *parentID == selfID {
		return "parent_id must not be the location itself", nil
	}
	cur := *parentID
	for depth := 0; depth < 100; depth++ {
		var parent sql.NullInt64
		err := q.QueryRow(`SELECT parent_id FROM locations WHERE id=?`, cur).Scan(&parent)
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
	rows, err := s.DB.Query(`SELECT id,name,parent_id,notes FROM locations ORDER BY name COLLATE NOCASE`)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer rows.Close()
	out := []models.Location{}
	for rows.Next() {
		var loc models.Location
		var parent sql.NullInt64
		if err := rows.Scan(&loc.ID, &loc.Name, &parent, &loc.Notes); err != nil {
			s.fail(w, err)
			return
		}
		if parent.Valid {
			loc.ParentID = &parent.Int64
		}
		out = append(out, loc)
	}
	if err := rows.Err(); err != nil {
		s.fail(w, err)
		return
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
	tx, err := s.DB.Begin()
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	if msg, err := checkParent(tx, 0, in.ParentID); err != nil {
		s.fail(w, err)
		return
	} else if msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	res, err := tx.Exec(`INSERT INTO locations(name,parent_id,notes) VALUES(?,?,?)`,
		in.Name, nullableInt(in.ParentID), in.Notes)
	if err != nil {
		s.fail(w, err)
		return
	}
	id, _ := res.LastInsertId()
	if err := tx.Commit(); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, 201, models.Location{ID: id, Name: in.Name, ParentID: in.ParentID, Notes: in.Notes})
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
	tx, err := s.DB.Begin()
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	if msg, err := checkParent(tx, id, in.ParentID); err != nil {
		s.fail(w, err)
		return
	} else if msg != "" {
		writeErr(w, 400, "validation", msg)
		return
	}
	res, err := tx.Exec(`UPDATE locations SET name=?,parent_id=?,notes=? WHERE id=?`,
		in.Name, nullableInt(in.ParentID), in.Notes, id)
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
	writeJSON(w, 200, models.Location{ID: id, Name: in.Name, ParentID: in.ParentID, Notes: in.Notes})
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
	tx, err := s.DB.Begin()
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	var items, children int
	if err := tx.QueryRow(`SELECT (SELECT COUNT(*) FROM items WHERE location_id=?),
		(SELECT COUNT(*) FROM locations WHERE parent_id=?)`, id, id).Scan(&items, &children); err != nil {
		s.fail(w, err)
		return
	}
	if (items > 0 || children > 0) && !force {
		writeErr(w, 409, "conflict", fmt.Sprintf("location is used by %d item(s) and %d child location(s); retry with ?force=true to clear it", items, children))
		return
	}
	if _, err := tx.Exec(`UPDATE items SET location_id=NULL WHERE location_id=?`, id); err != nil {
		s.fail(w, err)
		return
	}
	if _, err := tx.Exec(`UPDATE locations SET parent_id=NULL WHERE parent_id=?`, id); err != nil {
		s.fail(w, err)
		return
	}
	res, err := tx.Exec(`DELETE FROM locations WHERE id=?`, id)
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
	rows, err := s.DB.Query(`SELECT t.id,t.name,COUNT(it.item_id) FROM tags t LEFT JOIN item_tags it ON it.tag_id=t.id GROUP BY t.id ORDER BY t.name COLLATE NOCASE`)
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
	tx, err := s.DB.Begin()
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO tags(name) VALUES(?) ON CONFLICT(name) DO NOTHING`, in.Name)
	if err != nil {
		s.fail(w, err)
		return
	}
	var t models.Tag
	if err := tx.QueryRow(`SELECT t.id,t.name,COUNT(it.item_id) FROM tags t
		LEFT JOIN item_tags it ON it.tag_id=t.id WHERE t.name=? COLLATE NOCASE GROUP BY t.id`,
		in.Name).Scan(&t.ID, &t.Name, &t.Count); err != nil {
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
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	res, err := s.DB.Exec(`DELETE FROM tags WHERE id=?`, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, 404, "not_found", "resource not found")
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

func (s *Server) uploadPhoto(w http.ResponseWriter, r *http.Request) {
	itemID, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var n int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM items WHERE id=?`, itemID).Scan(&n); err != nil {
		s.fail(w, err)
		return
	}
	if n == 0 {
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
	var existing int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM photos WHERE item_id=?`, itemID).Scan(&existing); err != nil {
		s.fail(w, err)
		return
	}
	if existing >= maxPhotosPerItm {
		writeErr(w, 409, "conflict", fmt.Sprintf("item already has the maximum of %d photos", maxPhotosPerItm))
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
	ts := now()
	res, err := s.DB.Exec(`INSERT INTO photos(item_id,filename,mime,size,created_at) VALUES(?,?,?,?,?)`,
		itemID, filename, mime, len(data), ts)
	if err != nil {
		_ = os.Remove(path)
		if isFKErr(err) { // item deleted while uploading
			writeErr(w, 404, "not_found", "resource not found")
			return
		}
		s.fail(w, err)
		return
	}
	id, _ := res.LastInsertId()
	writeJSON(w, 201, models.Photo{ID: id, ItemID: itemID, Filename: filename, Mime: mime, Size: int64(len(data)), CreatedAt: ts})
}

func (s *Server) servePhoto(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	var filename, mime string
	var size int64
	err := s.DB.QueryRow(`SELECT filename,mime,size FROM photos WHERE id=?`, id).Scan(&filename, &mime, &size)
	if err == sql.ErrNoRows {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if err != nil {
		s.fail(w, err)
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
	// Filenames are random and content never changes under a name,
	// so clients may cache immutably; ETag covers revalidation.
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Disposition", `inline; filename="`+base+`"`)
	w.Header().Set("ETag", fmt.Sprintf(`"%s-%d"`, base, size))
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	http.ServeContent(w, r, base, info.ModTime(), f)
}

func (s *Server) deletePhoto(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	tx, err := s.DB.Begin()
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	var filename string
	err = tx.QueryRow(`SELECT filename FROM photos WHERE id=?`, id).Scan(&filename)
	if err == sql.ErrNoRows {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if _, err := tx.Exec(`DELETE FROM photos WHERE id=?`, id); err != nil {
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
	tx, err := s.DB.Begin()
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	var title string
	err = tx.QueryRow(`SELECT title FROM items WHERE id=?`, itemID).Scan(&title)
	if err == sql.ErrNoRows {
		writeErr(w, 404, "not_found", "resource not found")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	var activeBorrower string
	err = tx.QueryRow(`SELECT borrower FROM loans WHERE item_id=? AND returned_at IS NULL
		ORDER BY id DESC LIMIT 1`, itemID).Scan(&activeBorrower)
	if err != nil && err != sql.ErrNoRows {
		s.fail(w, err)
		return
	}
	if err == nil {
		writeErr(w, 409, "conflict", "item is already on loan to "+activeBorrower)
		return
	}
	ts := now()
	var due any
	if in.DueAt != nil {
		due = *in.DueAt
	}
	res, err := tx.Exec(`INSERT INTO loans(item_id,borrower,loaned_at,due_at,notes) VALUES(?,?,?,?,?)`,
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
	ts := now()
	res, err := s.DB.Exec(`UPDATE loans SET returned_at=? WHERE id=? AND returned_at IS NULL`, ts, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var count int
		if err := s.DB.QueryRow(`SELECT COUNT(*) FROM loans WHERE id=?`, id).Scan(&count); err != nil {
			s.fail(w, err)
			return
		}
		if count == 0 {
			writeErr(w, 404, "not_found", "resource not found")
		} else {
			writeErr(w, 409, "conflict", "loan has already been returned")
		}
		return
	}
	ln, err := s.fetchLoan(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, 200, ln)
}

func (s *Server) fetchLoan(id int64) (*models.Loan, error) {
	var ln models.Loan
	var due, ret sql.NullString
	err := s.DB.QueryRow(`SELECT loans.id,loans.item_id,items.title,loans.borrower,loans.loaned_at,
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
	where := ""
	switch r.URL.Query().Get("active") {
	case "":
	case "false":
		where = " WHERE loans.returned_at IS NOT NULL"
	case "true":
		where = " WHERE loans.returned_at IS NULL"
	default:
		writeErr(w, 400, "validation", "active must be true or false")
		return
	}
	// Optional pagination; without limit the full list is returned
	// (the historical contract).
	limit, offset := -1, 0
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
	rows, err := s.DB.Query(`SELECT loans.id,loans.item_id,items.title,loans.borrower,loans.loaned_at,
		loans.due_at,loans.returned_at,loans.notes FROM loans JOIN items ON items.id=loans.item_id`+
		where+` ORDER BY loans.loaned_at DESC, loans.id DESC LIMIT ? OFFSET ?`, limit, offset)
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
	writeJSON(w, 200, out)
}

// --- stats ---

func (s *Server) stats(w http.ResponseWriter, r *http.Request) {
	var total, activeLoans int
	var totalValue sql.NullInt64
	if err := s.DB.QueryRow(`SELECT COUNT(*), COALESCE(SUM(purchase_price_cents),0) FROM items`).
		Scan(&total, &totalValue); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM loans WHERE returned_at IS NULL`).Scan(&activeLoans); err != nil {
		s.fail(w, err)
		return
	}
	by := func(query string) ([]map[string]any, error) {
		rows, err := s.DB.Query(query)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []map[string]any{}
		for rows.Next() {
			var id sql.NullInt64
			var name string
			var count int
			if err := rows.Scan(&id, &name, &count); err != nil {
				return nil, err
			}
			entry := map[string]any{"name": name, "count": count}
			if id.Valid {
				entry["id"] = id.Int64
			} else {
				entry["id"] = nil
			}
			out = append(out, entry)
		}
		return out, rows.Err()
	}
	byCategory, err := by(`SELECT c.id, COALESCE(c.name,'Uncategorised'), COUNT(items.id)
		FROM items LEFT JOIN categories c ON c.id=items.category_id
		GROUP BY c.id ORDER BY COUNT(items.id) DESC, COALESCE(c.name,'Uncategorised') COLLATE NOCASE`)
	if err != nil {
		s.fail(w, err)
		return
	}
	byLocation, err := by(`SELECT l.id, COALESCE(l.name,'No location'), COUNT(items.id)
		FROM items LEFT JOIN locations l ON l.id=items.location_id
		GROUP BY l.id ORDER BY COUNT(items.id) DESC, COALESCE(l.name,'No location') COLLATE NOCASE`)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{
		"total_items":       total,
		"by_category":       byCategory,
		"by_location":       byLocation,
		"total_value_cents": totalValue.Int64,
		"active_loans":      activeLoans,
	})
}

// --- export / import ---

// ExportDoc is the JSON export/import format. Import replaces all
// inventory data (categories, locations, tags, items, loans) in one
// transaction, preserving IDs. Photo metadata is exported for
// reference but photo files are not embedded, so import ignores the
// photos field; use `agentic backup` for a complete copy.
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

func (s *Server) buildExport() (*ExportDoc, error) {
	doc := &ExportDoc{Version: 1, ExportedAt: now(),
		Categories: []models.Category{}, Locations: []models.Location{},
		Tags: []models.Tag{}, Items: []*models.Item{}, Loans: []models.Loan{}, Photos: []models.Photo{}}

	rows, err := s.DB.Query(`SELECT id,name,icon,color,created_at FROM categories ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c models.Category
		if err := rows.Scan(&c.ID, &c.Name, &c.Icon, &c.Color, &c.CreatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		doc.Categories = append(doc.Categories, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	lrows, err := s.DB.Query(`SELECT id,name,parent_id,notes FROM locations ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for lrows.Next() {
		var loc models.Location
		var parent sql.NullInt64
		if err := lrows.Scan(&loc.ID, &loc.Name, &parent, &loc.Notes); err != nil {
			lrows.Close()
			return nil, err
		}
		if parent.Valid {
			loc.ParentID = &parent.Int64
		}
		doc.Locations = append(doc.Locations, loc)
	}
	lrows.Close()
	if err := lrows.Err(); err != nil {
		return nil, err
	}

	trows, err := s.DB.Query(`SELECT t.id,t.name,COUNT(it.item_id) FROM tags t
		LEFT JOIN item_tags it ON it.tag_id=t.id GROUP BY t.id ORDER BY t.id`)
	if err != nil {
		return nil, err
	}
	for trows.Next() {
		var t models.Tag
		if err := trows.Scan(&t.ID, &t.Name, &t.Count); err != nil {
			trows.Close()
			return nil, err
		}
		doc.Tags = append(doc.Tags, t)
	}
	trows.Close()
	if err := trows.Err(); err != nil {
		return nil, err
	}

	irows, err := s.DB.Query(`SELECT ` + itemCols + itemFrom + ` ORDER BY items.id`)
	if err != nil {
		return nil, err
	}
	for irows.Next() {
		it, err := scanItem(irows)
		if err != nil {
			irows.Close()
			return nil, err
		}
		doc.Items = append(doc.Items, it)
	}
	irows.Close()
	if err := irows.Err(); err != nil {
		return nil, err
	}
	if err := s.enrichBatch(doc.Items); err != nil {
		return nil, err
	}
	for _, it := range doc.Items {
		// Active loan is derivable from loans; keep export canonical.
		it.ActiveLoan = nil
	}

	loanRows, err := s.DB.Query(`SELECT id,item_id,borrower,loaned_at,due_at,returned_at,notes FROM loans ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for loanRows.Next() {
		var ln models.Loan
		var due, ret sql.NullString
		if err := loanRows.Scan(&ln.ID, &ln.ItemID, &ln.Borrower, &ln.LoanedAt, &due, &ret, &ln.Notes); err != nil {
			loanRows.Close()
			return nil, err
		}
		if due.Valid {
			ln.DueAt = &due.String
		}
		if ret.Valid {
			ln.ReturnedAt = &ret.String
		}
		doc.Loans = append(doc.Loans, ln)
	}
	loanRows.Close()
	if err := loanRows.Err(); err != nil {
		return nil, err
	}

	prows, err := s.DB.Query(`SELECT id,item_id,filename,mime,size,created_at FROM photos ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for prows.Next() {
		var p models.Photo
		if err := prows.Scan(&p.ID, &p.ItemID, &p.Filename, &p.Mime, &p.Size, &p.CreatedAt); err != nil {
			prows.Close()
			return nil, err
		}
		doc.Photos = append(doc.Photos, p)
	}
	prows.Close()
	return doc, prows.Err()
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
	format := r.URL.Query().Get("format")
	if format == "" {
		format = "json"
	}
	if format != "json" && format != "csv" {
		writeErr(w, 400, "validation", "format must be json or csv")
		return
	}
	doc, err := s.buildExport()
	if err != nil {
		s.fail(w, err)
		return
	}
	switch format {
	case "json":
		w.Header().Set("Content-Disposition", `attachment; filename="agentic-export.json"`)
		writeJSON(w, 200, doc)
	case "csv":
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="agentic-items.csv"`)
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"id", "title", "creator", "category", "format", "platform", "condition",
			"location", "barcode", "isbn", "purchase_price_cents", "purchase_date", "purchase_source",
			"rating", "tags", "notes", "created_at", "updated_at"})
		for _, it := range doc.Items {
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
			_ = cw.Write(row)
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			s.logger().Error("csv export failed mid-stream", "err", err)
		}
	}
}

// validateImport checks the whole document before anything is
// deleted, so a bad import leaves the existing inventory untouched
// and reports the actual problem instead of a raw SQLite error.
// It also normalises fields in place (trims, empty dates to nil).
func validateImport(doc *ExportDoc) string {
	const maxRows = 100_000
	for _, c := range []struct {
		name string
		n    int
	}{{"categories", len(doc.Categories)}, {"locations", len(doc.Locations)},
		{"tags", len(doc.Tags)}, {"items", len(doc.Items)}, {"loans", len(doc.Loans)}} {
		if c.n > maxRows {
			return fmt.Sprintf("too many %s (max %d)", c.name, maxRows)
		}
	}
	seenIDs := func(kind string, ids []int64) (map[int64]bool, string) {
		set := map[int64]bool{}
		for _, id := range ids {
			if id < 0 {
				return nil, fmt.Sprintf("%s id %d must not be negative", kind, id)
			}
			if id > 0 {
				if set[id] {
					return nil, fmt.Sprintf("duplicate %s id %d", kind, id)
				}
				set[id] = true
			}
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
		key := strings.ToLower(c.Name)
		if catNames[key] {
			return "duplicate category name " + strconv.Quote(c.Name)
		}
		catNames[key] = true
		if c.CreatedAt != "" && !validDate(c.CreatedAt) {
			return fmt.Sprintf("category %d: created_at is not a valid date", c.ID)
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
		if loc.ParentID != nil {
			if *loc.ParentID <= 0 || !locationSet[*loc.ParentID] {
				return fmt.Sprintf("location %d: parent_id %d is not in the import", loc.ID, *loc.ParentID)
			}
			if loc.ID > 0 {
				parentOf[loc.ID] = *loc.ParentID
			}
		}
	}
	for id := range parentOf {
		visited := map[int64]bool{}
		for cur := id; ; {
			if visited[cur] {
				return fmt.Sprintf("location %d: parent chain contains a cycle", id)
			}
			visited[cur] = true
			parent, ok := parentOf[cur]
			if !ok {
				break
			}
			cur = parent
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
		key := strings.ToLower(name)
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
		for _, f := range []struct{ name, v string }{
			{"created_at", it.CreatedAt}, {"updated_at", it.UpdatedAt}} {
			if f.v != "" && !validDate(f.v) {
				return fmt.Sprintf("item %d: %s is not a valid date", it.ID, f.name)
			}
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
					*f.v = &trimmed
				}
			}
		}
		if ln.LoanedAt != "" && !validDate(ln.LoanedAt) {
			return fmt.Sprintf("loan %d: loaned_at must be YYYY-MM-DD or RFC3339", ln.ID)
		}
		if ln.ReturnedAt == nil {
			if activeByItem[ln.ItemID] {
				return fmt.Sprintf("item %d has more than one active loan", ln.ItemID)
			}
			activeByItem[ln.ItemID] = true
		}
	}
	return ""
}

func (s *Server) importData(w http.ResponseWriter, r *http.Request) {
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

	tx, err := s.DB.Begin()
	if err != nil {
		s.fail(w, err)
		return
	}
	defer tx.Rollback()
	// Photo rows are cleared by import; remember the files so they
	// can be removed from disk once the transaction commits.
	prows, err := tx.Query(`SELECT filename FROM photos`)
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
	// Defer FK checks to commit so location parent ordering is forgiving.
	if _, err := tx.Exec(`PRAGMA defer_foreign_keys = ON`); err != nil {
		s.fail(w, err)
		return
	}
	for _, stmt := range []string{
		`DELETE FROM loans`, `DELETE FROM item_tags`, `DELETE FROM photos`,
		`DELETE FROM items`, `DELETE FROM tags`, `DELETE FROM locations`, `DELETE FROM categories`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			s.fail(w, err)
			return
		}
	}
	ts := now()
	failImport := func(what string, err error) {
		s.logger().Error("import failed", "stage", what, "err", err)
		writeErr(w, 400, "validation", what+" import failed; existing data was left unchanged")
	}
	for _, c := range doc.Categories {
		created := c.CreatedAt
		if created == "" {
			created = ts
		}
		if _, err := tx.Exec(`INSERT INTO categories(id,name,icon,color,created_at) VALUES(?,?,?,?,?)`,
			nullID(c.ID), c.Name, c.Icon, c.Color, created); err != nil {
			failImport("category", err)
			return
		}
	}
	for _, loc := range doc.Locations {
		if _, err := tx.Exec(`INSERT INTO locations(id,name,parent_id,notes) VALUES(?,?,?,?)`,
			nullID(loc.ID), loc.Name, nullableInt(loc.ParentID), loc.Notes); err != nil {
			failImport("location", err)
			return
		}
	}
	// Tags first (preserving IDs, including ones no item uses) so
	// setTags below reuses them by name.
	for _, t := range doc.Tags {
		if _, err := tx.Exec(`INSERT INTO tags(id,name) VALUES(?,?)`,
			nullID(t.ID), t.Name); err != nil {
			failImport("tag", err)
			return
		}
	}
	for _, it := range doc.Items {
		created, updated := it.CreatedAt, it.UpdatedAt
		if created == "" {
			created = ts
		}
		if updated == "" {
			updated = created
		}
		res, err := tx.Exec(`INSERT INTO items(id,title,creator,category_id,format,platform,condition,
			location_id,barcode,isbn,purchase_price_cents,purchase_date,purchase_source,notes,rating,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			nullID(it.ID), it.Title, it.Creator, nullableInt(it.CategoryID), it.Format, it.Platform,
			it.Condition, nullableInt(it.LocationID), it.Barcode, it.ISBN,
			nullableInt(it.PurchasePriceCents), it.PurchaseDate, it.PurchaseSource, it.Notes,
			nullableRating(it.Rating), created, updated)
		if err != nil {
			failImport("item", err)
			return
		}
		id := it.ID
		if id == 0 {
			id, _ = res.LastInsertId()
		}
		if err := setTags(tx, id, it.Tags); err != nil {
			s.fail(w, err)
			return
		}
	}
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
		if _, err := tx.Exec(`INSERT INTO loans(id,item_id,borrower,loaned_at,due_at,returned_at,notes)
			VALUES(?,?,?,?,?,?,?)`, nullID(ln.ID), ln.ItemID, ln.Borrower, loaned, due, ret, ln.Notes); err != nil {
			failImport("loan", err)
			return
		}
	}
	if _, err := tx.Exec(`INSERT INTO items_fts(items_fts) VALUES('rebuild')`); err != nil {
		s.fail(w, err)
		return
	}
	if _, err := tx.Exec(`INSERT INTO items_fts(items_fts) VALUES('optimize')`); err != nil {
		s.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		failImport("import", err)
		return
	}
	s.removePhotoFiles(oldPhotoFiles)
	writeJSON(w, 200, map[string]any{
		"imported": map[string]int{
			"categories": len(doc.Categories), "locations": len(doc.Locations),
			"tags": len(doc.Tags), "items": len(doc.Items), "loans": len(doc.Loans),
		},
		"note": "photo files are not part of JSON import; existing photo records and files were cleared",
	})
}

func nullID(id int64) any {
	if id <= 0 {
		return nil
	}
	return id
}

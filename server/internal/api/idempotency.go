package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Idempotency-Key support for POST creates.
//
// A client that retries a create after a lost response (the Android
// sync case) sends the same Idempotency-Key; the server replays the
// original response instead of creating a duplicate. Semantics:
//
//   - The key is scoped to method+path, so the same key may be used
//     for different endpoints/item ids.
//   - Reusing a key with a different request body is a 409, not a
//     silent replay of an unrelated operation.
//   - Only successful (2xx) responses are stored; a failed create
//     may be retried with the same key.
//   - A concurrent duplicate waits briefly for the in-flight
//     request and then replays its response; if it does not finish,
//     it gets a 409 telling it to retry.
//   - Keys are retained for 7 days and cleared by import (stored
//     responses may reference inventory the import replaced).
//
// For photo uploads the hash covers the uploaded file bytes rather
// than the raw multipart body, because a retry legitimately uses a
// different multipart boundary.

const (
	idempotencyRetention = 7 * 24 * time.Hour
	idempotencyStale     = 2 * time.Minute // in-flight placeholder takeover
	maxIdempotencyKeyLen = 200
)

func idempotentRoute(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	path := r.URL.Path
	switch path {
	case "/api/v1/items", "/api/v1/categories", "/api/v1/locations",
		"/api/v1/tags", "/api/v1/import":
		return true
	}
	// /api/v1/items/{id}/loan and /api/v1/items/{id}/photos
	if strings.HasPrefix(path, "/api/v1/items/") {
		rest := strings.TrimPrefix(path, "/api/v1/items/")
		id, action, ok := strings.Cut(rest, "/")
		if ok && id != "" && (action == "loan" || action == "photos") {
			if _, err := strconv.ParseInt(id, 10, 64); err == nil {
				return true
			}
		}
	}
	return false
}

func validIdempotencyKey(key string) bool {
	if key == "" || len(key) > maxIdempotencyKeyLen {
		return false
	}
	for _, c := range key {
		if c <= ' ' || c == 0x7f {
			return false
		}
	}
	return true
}

// requestHash hashes the semantically relevant request content.
func requestHash(r *http.Request, body []byte) string {
	content := body
	if strings.HasSuffix(r.URL.Path, "/photos") {
		if fileBytes, ok := multipartFileBytes(r, body); ok {
			content = fileBytes
		}
	}
	sum := sha256.New()
	sum.Write([]byte(r.Method + " " + r.URL.Path + "\n"))
	sum.Write(content)
	return hex.EncodeToString(sum.Sum(nil))
}

func multipartFileBytes(r *http.Request, body []byte) ([]byte, bool) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" {
		return nil, false
	}
	mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	for {
		part, err := mr.NextPart()
		if err != nil {
			return nil, false
		}
		if part.FormName() == "file" {
			data, err := io.ReadAll(io.LimitReader(part, maxPhotoBytes+1))
			part.Close()
			if err != nil {
				return nil, false
			}
			return data, true
		}
		part.Close()
	}
}

type captureWriter struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (w *captureWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *captureWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	w.body.Write(b)
	return w.ResponseWriter.Write(b)
}

func (w *captureWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *Server) idempotency(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		if key == "" || !idempotentRoute(r) {
			next.ServeHTTP(w, r)
			return
		}
		if !validIdempotencyKey(key) {
			writeErr(w, 400, "validation", "Idempotency-Key must be 1-200 printable characters without spaces")
			return
		}
		// Read the body up front (bounded by the largest route
		// limit) so it can be hashed and replayed to the handler.
		limit := int64(maxImportBytes)
		if strings.HasSuffix(r.URL.Path, "/photos") {
			limit = maxPhotoBytes + (1 << 20)
		} else if r.URL.Path != "/api/v1/import" {
			limit = maxJSONBytes
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
		if err != nil {
			s.fail(w, err)
			return
		}
		if int64(len(body)) > limit {
			// Too large to store/replay; hand the handler the full
			// stream so it produces its usual 413.
			r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), r.Body))
			next.ServeHTTP(w, r)
			return
		}
		r.Body.Close()
		hash := requestHash(r, body)
		ctx := r.Context()

		// Claim the key, or replay/wait for the existing claim.
		for attempt := 0; ; attempt++ {
			claimed, replay, err := s.claimIdempotencyKey(ctx, key, r, hash)
			if err != nil {
				s.fail(w, err)
				return
			}
			if replay != nil {
				if replay.hash != hash {
					writeErr(w, 409, "idempotency_conflict", "Idempotency-Key was already used with a different request body")
					return
				}
				if replay.status != 0 {
					if replay.contentType != "" {
						w.Header().Set("Content-Type", replay.contentType)
					}
					w.Header().Set("Idempotency-Replayed", "true")
					w.WriteHeader(replay.status)
					_, _ = w.Write(replay.body)
					return
				}
				// In flight: wait briefly, then look again.
				if attempt >= 50 {
					writeErr(w, 409, "idempotency_conflict", "a request with this Idempotency-Key is still in progress; retry shortly")
					return
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(100 * time.Millisecond):
				}
				continue
			}
			if claimed {
				break
			}
		}

		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		cw := &captureWriter{ResponseWriter: w}
		next.ServeHTTP(cw, r)
		// WithoutCancel: recording/clearing the claim must finish
		// even if the client disconnected after the handler ran
		// (that lost-response case is exactly what idempotency is
		// for), while keeping the request context's values.
		storeCtx := context.WithoutCancel(ctx)
		if cw.status >= 200 && cw.status < 300 {
			// Upsert rather than update: import clears the table
			// (including this placeholder) inside its transaction.
			_, err := s.DB.ExecContext(storeCtx,
				`INSERT INTO idempotency_keys(key,method,path,request_hash,status,content_type,response_body,created_at)
				 VALUES(?,?,?,?,?,?,?,?)
				 ON CONFLICT(key,method,path) DO UPDATE SET
				   request_hash=excluded.request_hash, status=excluded.status,
				   content_type=excluded.content_type, response_body=excluded.response_body,
				   created_at=excluded.created_at`,
				key, r.Method, r.URL.Path, hash, cw.status,
				cw.Header().Get("Content-Type"), cw.body.Bytes(), now())
			if err != nil {
				s.logger().Warn("could not store idempotency response", "err", err)
			}
		} else {
			// Failed creates are not stored; the key may be reused.
			_, _ = s.DB.ExecContext(storeCtx,
				`DELETE FROM idempotency_keys WHERE key=? AND method=? AND path=? AND status=0`,
				key, r.Method, r.URL.Path)
		}
	})
}

type idempotencyRecord struct {
	hash        string
	status      int
	contentType string
	body        []byte
}

// claimIdempotencyKey inserts an in-flight placeholder. It returns
// claimed=true if this request owns the key, or the existing record
// to replay/wait on. A stale placeholder (crashed request) is taken
// over; expired completed records are pruned opportunistically.
func (s *Server) claimIdempotencyKey(ctx context.Context, key string, r *http.Request, hash string) (bool, *idempotencyRecord, error) {
	nowT := time.Now().UTC()
	_, _ = s.DB.ExecContext(ctx, `DELETE FROM idempotency_keys WHERE created_at < ?`,
		nowT.Add(-idempotencyRetention).Format(time.RFC3339))
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO idempotency_keys(key,method,path,request_hash,status,created_at)
		 VALUES(?,?,?,?,0,?) ON CONFLICT(key,method,path) DO NOTHING`,
		key, r.Method, r.URL.Path, hash, nowT.Format(time.RFC3339))
	if err != nil {
		return false, nil, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return true, nil, nil
	}
	var rec idempotencyRecord
	var createdAt string
	err = s.DB.QueryRowContext(ctx,
		`SELECT request_hash,status,content_type,COALESCE(response_body,''),created_at
		 FROM idempotency_keys WHERE key=? AND method=? AND path=?`,
		key, r.Method, r.URL.Path).Scan(&rec.hash, &rec.status, &rec.contentType, &rec.body, &createdAt)
	if err == sql.ErrNoRows {
		// Deleted between insert attempt and lookup (failed create
		// releasing its claim); retry the claim.
		return s.claimIdempotencyKey(ctx, key, r, hash)
	}
	if err != nil {
		return false, nil, err
	}
	if rec.status == 0 {
		if created, perr := time.Parse(time.RFC3339, createdAt); perr == nil && nowT.Sub(created) > idempotencyStale {
			// The original request died mid-flight. Take over only
			// if the placeholder is still the stale one we saw.
			res, err := s.DB.ExecContext(ctx,
				`DELETE FROM idempotency_keys WHERE key=? AND method=? AND path=? AND status=0 AND created_at=?`,
				key, r.Method, r.URL.Path, createdAt)
			if err != nil {
				return false, nil, err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				return s.claimIdempotencyKey(ctx, key, r, hash)
			}
		}
	}
	return false, &rec, nil
}

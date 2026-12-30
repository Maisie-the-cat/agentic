package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Maisie-the-cat/agentic/server/internal/auth"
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
	// Legacy placeholders (no lease, from before owner tokens)
	// may be taken over after this long.
	idempotencyStale = 2 * time.Minute
	// A claimed key is leased to its owner; the owner heartbeats
	// well inside the lease, so takeover only happens for a dead
	// owner, never for a merely slow (>2 minute) request.
	idempotencyLease     = 30 * time.Second
	idempotencyHeartbeat = 10 * time.Second
	idempotencyWait      = 5 * time.Second
	maxIdempotencyKeyLen = 200
	maxIdempotencyKeys   = 100_000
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

// captureWriter buffers the handler response instead of streaming
// it: the stored idempotency response is written to the database
// BEFORE the client sees the response, so a client that received a
// 2xx can always replay it. (The remaining crash window — effect
// committed inside the handler, process dies before the response
// row is stored — cannot be closed without enlisting every handler
// transaction; the owner lease below bounds it: the placeholder
// survives, waiters get 409 rather than duplicating, and takeover
// only happens once the lease has expired with no heartbeat.)
type captureWriter struct {
	http.ResponseWriter
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *captureWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *captureWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *captureWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.body.Write(b)
}

func (w *captureWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// flush sends the buffered response to the real writer.
func (w *captureWriter) flush() {
	dst := w.ResponseWriter.Header()
	for k, vs := range w.Header() {
		dst[k] = append([]string(nil), vs...)
	}
	status := w.status
	if status == 0 {
		status = http.StatusOK
	}
	w.ResponseWriter.WriteHeader(status)
	_, _ = w.ResponseWriter.Write(w.body.Bytes())
}

// maybePruneIdempotency deletes expired records at most once an
// hour per server. Previously every claim attempt — including each
// 100ms waiter poll — issued a DELETE write transaction.
func (s *Server) maybePruneIdempotency(ctx context.Context, nowT time.Time) {
	s.mu.Lock()
	if nowT.Sub(s.lastIdempotencyPrune) < time.Hour {
		s.mu.Unlock()
		return
	}
	s.lastIdempotencyPrune = nowT
	s.mu.Unlock()
	_, _ = s.DB.ExecContext(ctx, `DELETE FROM idempotency_keys WHERE created_at < ? AND status <> 0`,
		nowT.Add(-idempotencyRetention).Format(time.RFC3339))
	// Storage quota: at most maxIdempotencyKeys completed records,
	// newest kept, however fast keys are minted inside retention.
	_, _ = s.DB.ExecContext(ctx, `DELETE FROM idempotency_keys WHERE status <> 0 AND rowid NOT IN
		(SELECT rowid FROM idempotency_keys WHERE status <> 0 ORDER BY created_at DESC, rowid DESC LIMIT ?)`,
		maxIdempotencyKeys)
}

func (s *Server) idempotency(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		// Scope keys to the principal: a replay must never return
		// another household member's response (which may describe
		// their private item).
		if key != "" {
			p := principalFrom(r.Context())
			key = "u" + strconv.FormatInt(p.ID, 10) + ":" + key
		}
		if key == "" || !idempotentRoute(r) {
			next.ServeHTTP(w, r)
			return
		}
		if !validIdempotencyKey(key) {
			writeErr(w, 400, "validation", "Idempotency-Key must be 1-200 printable characters without spaces")
			return
		}
		limit := int64(maxImportBytes)
		heavyKind := ""
		if strings.HasSuffix(r.URL.Path, "/photos") {
			limit = maxPhotoBytes + (1 << 20)
			heavyKind = "upload"
		} else if r.URL.Path == "/api/v1/import" {
			heavyKind = "import"
		} else {
			limit = maxJSONBytes
		}
		// Admission BEFORE buffering: previously every concurrent
		// idempotent import/photo request buffered its whole body
		// (32/11 MiB) before the handler's semaphore, so aggregate
		// memory was unbounded. The handler sees the held kind in
		// the request context and does not acquire a second time.
		if heavyKind != "" {
			release := s.acquireHeavy(r.Context(), w, heavyKind)
			if release == nil {
				return
			}
			defer release()
			r = r.WithContext(withHeavyHeld(r.Context(), heavyKind))
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
		if err != nil {
			s.fail(w, err)
			return
		}
		if int64(len(body)) > limit {
			r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), r.Body))
			next.ServeHTTP(w, r)
			return
		}
		r.Body.Close()
		hash := requestHash(r, body)
		ctx := r.Context()
		owner, err := auth.RandomName(16)
		if err != nil {
			s.fail(w, err)
			return
		}
		s.maybePruneIdempotency(ctx, time.Now().UTC())

		// Claim the key, or replay/wait for the existing claim.
		// Waiters poll with plain SELECTs (no write transaction per
		// poll) and back off; a live owner's heartbeat keeps its
		// lease ahead of now, so it is never taken over mid-flight.
		deadline := time.Now().Add(idempotencyWait)
		poll := 100 * time.Millisecond
		for {
			claimed, replay, err := s.claimIdempotencyKey(ctx, key, r, hash, owner)
			if err != nil {
				s.fail(w, err)
				return
			}
			if claimed {
				break
			}
			if replay == nil {
				continue // row vanished (failed create released it); re-claim
			}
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
			// Poll read-only until the record completes, vanishes,
			// or its lease expires; only then loop back to a claim
			// attempt (a write). No DELETE/INSERT per poll.
			for {
				if time.Now().After(deadline) {
					writeErr(w, 409, "idempotency_conflict", "a request with this Idempotency-Key is still in progress; retry shortly")
					return
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(poll):
				}
				if poll < 500*time.Millisecond {
					poll *= 2
				}
				rec, err := s.lookupIdempotencyKey(ctx, key, r)
				if err != nil {
					s.fail(w, err)
					return
				}
				if rec == nil || rec.status != 0 || rec.leaseExpired(time.Now().UTC()) {
					break
				}
				if rec.hash != hash {
					writeErr(w, 409, "idempotency_conflict", "Idempotency-Key was already used with a different request body")
					return
				}
			}
		}

		// Heartbeat: extend our lease while the handler runs so a
		// long import/photo upload is never taken over. Stops when
		// the handler returns; a crashed process stops heartbeating
		// and its lease expires, allowing takeover.
		stopHeartbeat := make(chan struct{})
		heartbeatDone := make(chan struct{})
		go func() {
			defer close(heartbeatDone)
			ticker := time.NewTicker(idempotencyHeartbeat)
			defer ticker.Stop()
			for {
				select {
				case <-stopHeartbeat:
					return
				case <-ticker.C:
					hbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
					_, _ = s.DB.ExecContext(hbCtx,
						`UPDATE idempotency_keys SET lease_expires_at=?
						 WHERE key=? AND method=? AND path=? AND status=0 AND owner_token=?`,
						time.Now().UTC().Add(idempotencyLease).Format(time.RFC3339),
						key, r.Method, r.URL.Path, owner)
					cancel()
				}
			}
		}()

		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		cw := &captureWriter{ResponseWriter: w}
		// Stop the heartbeat even if the handler panics: a leaked
		// heartbeat kept renewing the lease forever, so the key
		// could never be taken over after a panic.
		func() {
			defer func() {
				close(stopHeartbeat)
				<-heartbeatDone
			}()
			next.ServeHTTP(cw, r)
		}()

		storeCtx := context.WithoutCancel(ctx)
		if cw.status >= 200 && cw.status < 300 {
			if err := s.storeIdempotencyResponse(storeCtx, key, r, hash, owner, cw); err != nil {
				// The effect may have committed but we could not
				// record the response. Do not send the 2xx: keep
				// our placeholder (lease will expire) and tell the
				// client to retry with the same key rather than
				// letting it believe the create is replayable.
				s.logger().Warn("could not store idempotency response", "err", err)
				writeErr(w, 500, "internal", "could not record idempotent response; retry with the same Idempotency-Key")
				return
			}
		} else {
			// Failed creates are not stored; release only OUR claim.
			_, _ = s.DB.ExecContext(storeCtx,
				`DELETE FROM idempotency_keys WHERE key=? AND method=? AND path=? AND status=0 AND owner_token=?`,
				key, r.Method, r.URL.Path, owner)
		}
		cw.flush()
	})
}

// storeIdempotencyResponse records the completed response, but only
// over our own placeholder. If import cleared the table mid-flight
// (no row), insert the completed record. If another owner now holds
// the key (our lease lapsed and it was taken over), never overwrite
// theirs: report an error so the client retries and replays the
// winner instead of believing two different responses.
func (s *Server) storeIdempotencyResponse(ctx context.Context, key string, r *http.Request, hash, owner string, cw *captureWriter) error {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE idempotency_keys SET request_hash=?, status=?, content_type=?,
		   response_body=?, created_at=?, lease_expires_at=''
		 WHERE key=? AND method=? AND path=? AND status=0 AND owner_token=?`,
		hash, cw.status, cw.Header().Get("Content-Type"), cw.body.Bytes(), now(),
		key, r.Method, r.URL.Path, owner)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	// No row of ours: either import cleared it (insert completed
	// record) or another owner holds it (conflict insert does
	// nothing, then we detect the foreign row).
	res, err = s.DB.ExecContext(ctx,
		`INSERT INTO idempotency_keys(key,method,path,request_hash,status,content_type,response_body,created_at,owner_token)
		 VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(key,method,path) DO NOTHING`,
		key, r.Method, r.URL.Path, hash, cw.status,
		cw.Header().Get("Content-Type"), cw.body.Bytes(), now(), owner)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	return errIdempotencyOwnerLost
}

var errIdempotencyOwnerLost = errors.New("idempotency key ownership lost")

type idempotencyRecord struct {
	hash        string
	status      int
	contentType string
	body        []byte
	createdAt   string
	leaseExpiry string
	owner       string
}

// leaseExpired reports whether an in-flight placeholder may be
// taken over: its lease (kept ahead by the owner's heartbeat) has
// passed, or it is a legacy placeholder with no lease older than
// the stale bound.
func (rec *idempotencyRecord) leaseExpired(nowT time.Time) bool {
	if rec.leaseExpiry != "" {
		expiry, err := time.Parse(time.RFC3339, rec.leaseExpiry)
		return err != nil || nowT.After(expiry)
	}
	created, err := time.Parse(time.RFC3339, rec.createdAt)
	return err != nil || nowT.Sub(created) > idempotencyStale
}

func (s *Server) lookupIdempotencyKey(ctx context.Context, key string, r *http.Request) (*idempotencyRecord, error) {
	var rec idempotencyRecord
	err := s.DB.QueryRowContext(ctx,
		`SELECT request_hash,status,content_type,COALESCE(response_body,''),created_at,lease_expires_at,owner_token
		 FROM idempotency_keys WHERE key=? AND method=? AND path=?`,
		key, r.Method, r.URL.Path).Scan(&rec.hash, &rec.status, &rec.contentType, &rec.body, &rec.createdAt, &rec.leaseExpiry, &rec.owner)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

// claimIdempotencyKey inserts an in-flight placeholder owned by
// owner with a lease. claimed=true means this request owns the key;
// otherwise the existing record is returned to replay/wait on (nil
// record means it vanished and the caller should re-claim). A
// placeholder is taken over only when its lease has expired — a
// live owner heartbeats, so long-running requests are safe.
func (s *Server) claimIdempotencyKey(ctx context.Context, key string, r *http.Request, hash, owner string) (bool, *idempotencyRecord, error) {
	nowT := time.Now().UTC()
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO idempotency_keys(key,method,path,request_hash,status,created_at,owner_token,lease_expires_at)
		 VALUES(?,?,?,?,0,?,?,?) ON CONFLICT(key,method,path) DO NOTHING`,
		key, r.Method, r.URL.Path, hash, nowT.Format(time.RFC3339), owner,
		nowT.Add(idempotencyLease).Format(time.RFC3339))
	if err != nil {
		return false, nil, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return true, nil, nil
	}
	rec, err := s.lookupIdempotencyKey(ctx, key, r)
	if err != nil || rec == nil {
		return false, rec, err
	}
	if rec.status == 0 && rec.leaseExpired(nowT) {
		// Take over only the exact expired placeholder we saw
		// (same owner and lease), so a heartbeat racing us wins.
		res, err := s.DB.ExecContext(ctx,
			`DELETE FROM idempotency_keys WHERE key=? AND method=? AND path=? AND status=0 AND owner_token=? AND lease_expires_at=? AND created_at=?`,
			key, r.Method, r.URL.Path, rec.owner, rec.leaseExpiry, rec.createdAt)
		if err != nil {
			return false, nil, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return s.claimIdempotencyKey(ctx, key, r, hash, owner)
		}
		// Lost the takeover race; report current state.
		rec, err = s.lookupIdempotencyKey(ctx, key, r)
		return false, rec, err
	}
	return false, rec, nil
}

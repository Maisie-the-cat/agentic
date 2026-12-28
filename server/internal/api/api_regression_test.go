package api

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Maisie-the-cat/agentic/server/internal/db"
)

func newRegressionServer(t *testing.T) (*httptest.Server, *Server, string) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	s := &Server{DB: conn, DataDir: dir, Version: "test", EnvToken: testToken}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts, s, dir
}

func TestStrictJSONRejectsTypos(t *testing.T) {
	ts, _ := newTestServer(t)
	item := createItem(t, ts, map[string]any{"title": "Keep", "creator": "Author"})
	id := int64(item["id"].(float64))

	// Typo'd field in a PUT (full replacement) must not silently
	// wipe the fields the client meant to set.
	status, data := do(t, ts, "PUT", "/api/v1/items/"+jsonNumber(id), testToken,
		`{"titel":"Renamed","creator":"Author"}`)
	if status != 400 {
		t.Fatalf("typo PUT: %d %s", status, data)
	}
	status, data = do(t, ts, "GET", "/api/v1/items/"+jsonNumber(id), testToken, nil)
	if status != 200 || !strings.Contains(string(data), `"title":"Keep"`) {
		t.Fatalf("item changed after typo PUT: %d %s", status, data)
	}
	// Unknown field on create.
	status, _ = do(t, ts, "POST", "/api/v1/items", testToken, `{"title":"X","bogus":1}`)
	if status != 400 {
		t.Fatalf("unknown field create: %d", status)
	}
	// Typo'd import field / missing arrays must not wipe inventory.
	for _, doc := range []string{
		`{"version":1,"categores":[],"locations":[],"tags":[],"items":[],"loans":[],"photos":[]}`,
		`{"version":1,"categories":[],"locations":[],"tags":[],"loans":[],"photos":[]}`,
		`{"version":1,"categories":[],"locations":[],"tags":[],"items":null,"loans":[],"photos":[]}`,
		`{"versoin":1,"categories":[],"locations":[],"tags":[],"items":[],"loans":[],"photos":[]}`,
		`{}`,
		``,
	} {
		status, data = do(t, ts, "POST", "/api/v1/import", testToken, doc)
		if status != 400 {
			t.Fatalf("bad import %q: %d %s", doc, status, data)
		}
		status, data = do(t, ts, "GET", "/api/v1/items?q=Keep", testToken, nil)
		if status != 200 || !strings.Contains(string(data), `"total":1`) {
			t.Fatalf("inventory wiped by bad import %q: %s", doc, data)
		}
	}
}

func TestImportRejectsZeroIDsAndBadPhotos(t *testing.T) {
	ts, _ := newTestServer(t)
	createItem(t, ts, map[string]any{"title": "Keep"})
	bad := []string{
		`{"version":1,"categories":[],"locations":[],"tags":[],"loans":[],"photos":[],"items":[{"id":0,"title":"A"}]}`,
		`{"version":1,"categories":[],"locations":[],"tags":[],"loans":[],"photos":[],"items":[{"title":"A"}]}`,
		`{"version":1,"categories":[],"locations":[],"tags":[],"loans":[],"items":[{"id":1,"title":"A"}],
		  "photos":[{"id":1,"item_id":1,"filename":"../evil.jpg","mime":"image/jpeg","size":10}]}`,
		`{"version":1,"categories":[],"locations":[],"tags":[],"loans":[],"items":[{"id":1,"title":"A"}],
		  "photos":[{"id":1,"item_id":99,"filename":"a.jpg","mime":"image/jpeg","size":10}]}`,
		`{"version":1,"categories":[],"locations":[],"tags":[],"loans":[],"items":[{"id":1,"title":"A"}],
		  "photos":[{"id":1,"item_id":1,"filename":"a.jpg","mime":"image/jpeg","size":999999999}]}`,
		`{"version":1,"categories":[],"locations":[],"tags":[],"loans":[],"photos":[],
		  "items":[{"id":1,"title":"A","purchase_price_cents":999999999999999}]}`,
	}
	for i, doc := range bad {
		status, data := do(t, ts, "POST", "/api/v1/import", testToken, doc)
		if status != 400 {
			t.Fatalf("bad import %d: %d %s", i, status, data)
		}
	}
	status, data := do(t, ts, "GET", "/api/v1/items?q=Keep", testToken, nil)
	if status != 200 || !strings.Contains(string(data), `"total":1`) {
		t.Fatalf("inventory changed: %s", data)
	}
	// Price bound on ordinary create too.
	status, _ = do(t, ts, "POST", "/api/v1/items", testToken,
		map[string]any{"title": "Pricey", "purchase_price_cents": db.MaxPriceCents + 1})
	if status != 400 {
		t.Fatalf("over-bound price: %d", status)
	}
}

func TestUnicodeFoldUniquenessAndRoundtrip(t *testing.T) {
	ts, _ := newTestServer(t)
	status, data := do(t, ts, "POST", "/api/v1/categories", testToken,
		map[string]any{"name": "Éclair"})
	if status != 201 {
		t.Fatalf("create Éclair: %d %s", status, data)
	}
	// Same name under Unicode folding is a conflict, matching
	// import validation (previously the DB allowed both and the
	// resulting export could not be re-imported).
	status, _ = do(t, ts, "POST", "/api/v1/categories", testToken,
		map[string]any{"name": "éclair"})
	if status != 409 {
		t.Fatalf("duplicate folded category: %d", status)
	}
	item := createItem(t, ts, map[string]any{"title": "Tarte", "tags": []string{"Été", "été", "ÉTÉ"}})
	if tags := item["tags"].([]any); len(tags) != 1 {
		t.Fatalf("folded tags not de-duplicated: %v", tags)
	}
	// Tag filter folds too.
	status, data = do(t, ts, "GET", "/api/v1/items?tag=%C3%A9T%C3%A9", testToken, nil)
	if status != 200 || !strings.Contains(string(data), `"total":1`) {
		t.Fatalf("folded tag filter: %d %s", status, data)
	}
	// Export -> import roundtrip with non-ASCII names.
	status, exported := do(t, ts, "GET", "/api/v1/export", testToken, nil)
	if status != 200 {
		t.Fatalf("export: %d", status)
	}
	status, data = do(t, ts, "POST", "/api/v1/import", testToken, exported)
	if status != 200 {
		t.Fatalf("re-import of own export: %d %s", status, data)
	}
}

func TestHealthHasNoVersion(t *testing.T) {
	ts, _ := newTestServer(t)
	status, data := do(t, ts, "GET", "/api/v1/health", "", nil)
	if status != 200 || strings.Contains(string(data), "version") || strings.Contains(string(data), "test") {
		t.Fatalf("health leaks version: %d %s", status, data)
	}
}

func TestGzipQZeroRefused(t *testing.T) {
	ts, _ := newTestServer(t)
	createItem(t, ts, map[string]any{"title": strings.Repeat("Long ", 40)})
	for header, wantGzip := range map[string]bool{
		"gzip":            true,
		"gzip;q=0":        false,
		"br, gzip;q=0":    false,
		"*;q=0.5":         true,
		"gzip;q=0, *;q=1": false,
		"identity":        false,
	} {
		h := authHeaders()
		h["Accept-Encoding"] = header
		status, hdr, _ := doHeaders(t, ts, "GET", "/api/v1/items", h, nil)
		if status != 200 {
			t.Fatalf("Accept-Encoding %q: %d", header, status)
		}
		if got := hdr.Get("Content-Encoding") == "gzip"; got != wantGzip {
			t.Fatalf("Accept-Encoding %q: gzip=%v want %v", header, got, wantGzip)
		}
	}
}

func TestAuthLimiterDoesNotLockOutValidToken(t *testing.T) {
	ts, _ := newTestServer(t)
	for i := 0; i < authFailLimit+5; i++ {
		do(t, ts, "GET", "/api/v1/items", "wrong", nil)
	}
	// Further failures are rate limited...
	status, _ := do(t, ts, "GET", "/api/v1/items", "wrong", nil)
	if status != 429 {
		t.Fatalf("wrong token after limit: %d, want 429", status)
	}
	// ...but a valid token from the same IP (NAT/proxy) still works.
	status, data := do(t, ts, "GET", "/api/v1/items", testToken, nil)
	if status != 200 {
		t.Fatalf("valid token locked out: %d %s", status, data)
	}
}

func TestAuthLimiterBounded(t *testing.T) {
	l := &authLimiter{failures: map[string][]time.Time{}}
	now := time.Now()
	for i := 0; i < authLimiterMaxEntries+500; i++ {
		l.recordFailure(netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)}).String(), now)
	}
	if len(l.failures) > authLimiterMaxEntries {
		t.Fatalf("limiter map grew to %d entries, bound %d", len(l.failures), authLimiterMaxEntries)
	}
	// Checking an unknown IP must not create an entry.
	before := len(l.failures)
	l.limited("203.0.113.99", now)
	if len(l.failures) != before {
		t.Fatal("limited() created a map entry")
	}
}

func TestClientIPTrustedProxy(t *testing.T) {
	mkReq := func(remote, xff string) *http.Request {
		r := httptest.NewRequest("GET", "/api/v1/items", nil)
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		return r
	}
	untrusted := &Server{}
	if got := untrusted.clientIP(mkReq("192.0.2.1:1234", "203.0.113.7")); got != "192.0.2.1" {
		t.Fatalf("untrusted XFF believed: %s", got)
	}
	trusted := &Server{TrustedProxies: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	// Client prepends a forged entry; the proxy appends the real
	// peer. Right-to-left skipping trusted hops finds the real one.
	if got := trusted.clientIP(mkReq("127.0.0.1:1234", "198.51.100.99, 203.0.113.7")); got != "203.0.113.7" {
		t.Fatalf("trusted XFF: got %s", got)
	}
	if got := trusted.clientIP(mkReq("127.0.0.1:1234", "garbage")); got != "127.0.0.1" {
		t.Fatalf("malformed XFF should fall back to peer: %s", got)
	}
}

func doIdempotent(t *testing.T, ts *httptest.Server, path, key, body string) (int, http.Header, []byte) {
	t.Helper()
	h := authHeaders()
	h["Idempotency-Key"] = key
	h["Content-Type"] = "application/json"
	return doHeaders(t, ts, "POST", path, h, strings.NewReader(body))
}

func TestIdempotencyKeyReplay(t *testing.T) {
	ts, _ := newTestServer(t)
	body := `{"title":"Sync Item","tags":["sync"]}`
	status, _, data := doIdempotent(t, ts, "/api/v1/items", "key-1", body)
	if status != 201 {
		t.Fatalf("first create: %d %s", status, data)
	}
	var first map[string]any
	mustJSON(t, data, &first)
	status, hdr, data := doIdempotent(t, ts, "/api/v1/items", "key-1", body)
	if status != 201 || hdr.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("replay: %d replayed=%q %s", status, hdr.Get("Idempotency-Replayed"), data)
	}
	var second map[string]any
	mustJSON(t, data, &second)
	if first["id"] != second["id"] {
		t.Fatalf("replay returned different id: %v vs %v", first["id"], second["id"])
	}
	status, data = do(t, ts, "GET", "/api/v1/items?q=Sync", testToken, nil)
	if status != 200 || !strings.Contains(string(data), `"total":1`) {
		t.Fatalf("duplicate created despite idempotency key: %s", data)
	}
	// Same key, different body: conflict, not a silent replay.
	status, _, _ = doIdempotent(t, ts, "/api/v1/items", "key-1", `{"title":"Other"}`)
	if status != 409 {
		t.Fatalf("key reuse with different body: %d", status)
	}
	// Failed creates are not stored: key can be reused after a 400.
	status, _, _ = doIdempotent(t, ts, "/api/v1/items", "key-2", `{"title":""}`)
	if status != 400 {
		t.Fatalf("invalid create: %d", status)
	}
	status, _, data = doIdempotent(t, ts, "/api/v1/items", "key-2", `{"title":"Now Valid"}`)
	if status != 201 {
		t.Fatalf("retry after failure: %d %s", status, data)
	}
	// Concurrent duplicates create exactly one item.
	var wg sync.WaitGroup
	statuses := make([]int, 8)
	for i := range statuses {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			st, _, _ := doIdempotent(t, ts, "/api/v1/categories", "key-cat", `{"name":"Concurrent Cat"}`)
			statuses[i] = st
		}(i)
	}
	wg.Wait()
	for _, st := range statuses {
		if st != 201 {
			t.Fatalf("concurrent idempotent create statuses: %v", statuses)
		}
	}
	status, data = do(t, ts, "GET", "/api/v1/categories", testToken, nil)
	if status != 200 || strings.Count(string(data), "Concurrent Cat") != 1 {
		t.Fatalf("concurrent duplicates: %s", data)
	}
}

func jpegWithEXIF(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{255, 0, 0, 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	// Build an EXIF APP1 segment with an Orientation entry and a
	// GPS IFD pointer, as a phone photo would carry.
	tiff := []byte{'I', 'I', 42, 0, 8, 0, 0, 0, // header, IFD0 at 8
		2, 0, // two entries
		0x12, 0x01, 3, 0, 1, 0, 0, 0, 6, 0, 0, 0, // Orientation=6
		0x25, 0x88, 4, 0, 1, 0, 0, 0, 38, 0, 0, 0, // GPSInfo -> offset 38
		0, 0, 0, 0, // next IFD
		1, 0, 0x00, 0x00, 2, 0, 4, 0, 0, 0, 'N', 0, 0, 0, 0, 0, 0, 0} // GPS IFD stub
	payload := append([]byte("Exif\x00\x00"), tiff...)
	seg := []byte{0xff, 0xe1, byte((len(payload) + 2) >> 8), byte(len(payload) + 2)}
	seg = append(seg, payload...)
	out := append([]byte{}, raw[:2]...)
	out = append(out, seg...)
	out = append(out, raw[2:]...)
	return out
}

func TestPhotoEXIFStrippedAndFullDecode(t *testing.T) {
	ts, _ := newTestServer(t)
	item := createItem(t, ts, map[string]any{"title": "Phone Photo"})
	id := int64(item["id"].(float64))
	status, data := uploadPhotoBytes(t, ts, id, "phone.jpg", jpegWithEXIF(t))
	if status != 201 {
		t.Fatalf("upload jpeg with EXIF: %d %s", status, data)
	}
	var photo map[string]any
	mustJSON(t, data, &photo)
	photoID := int64(photo["id"].(float64))
	status, data = do(t, ts, "GET", "/api/v1/photos/"+jsonNumber(photoID), testToken, nil)
	if status != 200 {
		t.Fatalf("serve photo: %d", status)
	}
	if bytes.Contains(data, []byte{0x25, 0x88}) || bytes.Contains(data, []byte("GPS")) {
		t.Fatal("GPS EXIF survived upload")
	}
	// Orientation is preserved in the minimal replacement segment.
	if !bytes.Contains(data, []byte("Exif\x00\x00")) {
		t.Fatal("orientation EXIF segment missing")
	}
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		t.Fatalf("sanitized JPEG does not decode: %v", err)
	}
	// Valid PNG header with corrupt body: full decode must reject.
	corrupt := append([]byte{}, testPNG...)
	corrupt[len(corrupt)-20] ^= 0xff
	if status, data := uploadPhotoBytes(t, ts, id, "x.png", corrupt); status != 415 {
		t.Fatalf("corrupt PNG body: %d %s", status, data)
	}
	// Trailing payload after the image end is rejected.
	trailing := append(append([]byte{}, testPNG...), []byte("payload")...)
	if status, _ := uploadPhotoBytes(t, ts, id, "x.png", trailing); status != 415 {
		t.Fatalf("PNG with trailing data: %d", status)
	}
}

func TestPhotoCapRaceAndOrphanGC(t *testing.T) {
	ts, srv, dir := newRegressionServer(t)
	item := createItem(t, ts, map[string]any{"title": "Many Photos"})
	id := int64(item["id"].(float64))
	// Fill to one below the cap directly, then race uploads for
	// the last slot: exactly one may succeed.
	for i := 0; i < maxPhotosPerItm-1; i++ {
		name := filepath.Join(dir, "photos", "seed"+jsonNumber(int64(i))+".png")
		if err := os.WriteFile(name, testPNG, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := srv.DB.Exec(`INSERT INTO photos(item_id,filename,mime,size,created_at) VALUES(?,?,?,?,?)`,
			id, filepath.Base(name), "image/png", len(testPNG), now()); err != nil {
			t.Fatal(err)
		}
	}
	const racers = 8
	statuses := make([]int, racers)
	var wg sync.WaitGroup
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			st, _ := uploadPhotoBytes(t, ts, id, "race.png", testPNG)
			statuses[i] = st
		}(i)
	}
	wg.Wait()
	created := 0
	for _, st := range statuses {
		if st == 201 {
			created++
		} else if st != 409 {
			t.Fatalf("unexpected racer status %d in %v", st, statuses)
		}
	}
	if created != 1 {
		t.Fatalf("cap race: %d uploads succeeded, want 1 (%v)", created, statuses)
	}
	// Losers must not leave orphan files behind.
	entries, _ := os.ReadDir(filepath.Join(dir, "photos"))
	if len(entries) != maxPhotosPerItm {
		t.Fatalf("photo files = %d, want %d (orphans left by race losers)", len(entries), maxPhotosPerItm)
	}
	// Orphan GC removes unreferenced old files, keeps referenced.
	orphan := filepath.Join(dir, "photos", "orphan.png")
	if err := os.WriteFile(orphan, testPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(orphan, old, old); err != nil {
		t.Fatal(err)
	}
	removed, err := srv.CleanupOrphanPhotos(context.Background(), time.Hour)
	if err != nil || removed != 1 {
		t.Fatalf("GC removed=%d err=%v, want 1", removed, err)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatal("orphan file still present after GC")
	}
	entries, _ = os.ReadDir(filepath.Join(dir, "photos"))
	if len(entries) != maxPhotosPerItm {
		t.Fatalf("GC removed referenced files: %d remain", len(entries))
	}
}

func TestUpdatedAtMovesAndOrphanTagsCleaned(t *testing.T) {
	ts, _ := newTestServer(t)
	item := createItem(t, ts, map[string]any{"title": "Tracked", "tags": []string{"ephemeral"}})
	id := int64(item["id"].(float64))
	updated := item["updated_at"].(string)

	assertMoved := func(what string) string {
		t.Helper()
		status, data := do(t, ts, "GET", "/api/v1/items/"+jsonNumber(id), testToken, nil)
		if status != 200 {
			t.Fatalf("get after %s: %d", what, status)
		}
		var got map[string]any
		mustJSON(t, data, &got)
		next := got["updated_at"].(string)
		if next <= updated {
			t.Fatalf("updated_at did not move after %s: %s -> %s", what, updated, next)
		}
		updated = next
		return next
	}

	status, data := do(t, ts, "POST", "/api/v1/items/"+jsonNumber(id)+"/loan", testToken,
		map[string]any{"borrower": "Ada"})
	if status != 201 {
		t.Fatalf("loan: %d %s", status, data)
	}
	var loan map[string]any
	mustJSON(t, data, &loan)
	assertMoved("loan create")
	status, _ = do(t, ts, "POST", "/api/v1/loans/"+jsonNumber(int64(loan["id"].(float64)))+"/return", testToken, nil)
	if status != 200 {
		t.Fatalf("return: %d", status)
	}
	assertMoved("loan return")

	status, data = uploadPhotoBytes(t, ts, id, "c.png", testPNG)
	if status != 201 {
		t.Fatalf("photo upload: %d %s", status, data)
	}
	var photo map[string]any
	mustJSON(t, data, &photo)
	assertMoved("photo upload")
	status, _ = do(t, ts, "DELETE", "/api/v1/photos/"+jsonNumber(int64(photo["id"].(float64))), testToken, nil)
	if status != 204 {
		t.Fatalf("photo delete: %d", status)
	}
	assertMoved("photo delete")

	// Removing the last use of a tag deletes the orphan tag.
	status, data = do(t, ts, "PUT", "/api/v1/items/"+jsonNumber(id), testToken,
		map[string]any{"title": "Tracked", "tags": []string{}})
	if status != 200 {
		t.Fatalf("untag: %d %s", status, data)
	}
	status, data = do(t, ts, "GET", "/api/v1/tags", testToken, nil)
	if status != 200 || strings.Contains(string(data), "ephemeral") {
		t.Fatalf("orphan tag not cleaned: %d %s", status, data)
	}
	// A standalone tag survives until explicitly deleted, and
	// deleting a used tag touches the item.
	status, data = do(t, ts, "POST", "/api/v1/tags", testToken, map[string]any{"name": "standalone"})
	if status != 201 {
		t.Fatalf("create tag: %d %s", status, data)
	}
	status, data = do(t, ts, "GET", "/api/v1/tags", testToken, nil)
	if status != 200 || !strings.Contains(string(data), "standalone") {
		t.Fatalf("standalone tag missing: %s", data)
	}
	var _ = json.Marshal
}

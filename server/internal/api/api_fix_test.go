package api

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func doHeaders(t *testing.T, ts *httptest.Server, method, path string, headers map[string]string, body io.Reader) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	// Prevent the transport adding its own Accept-Encoding/gzip handling.
	tr := &http.Transport{DisableCompression: true}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, data
}

func authHeaders() map[string]string {
	return map[string]string{"Authorization": "Bearer " + testToken}
}

func TestConcurrentLoansOnlyOneWins(t *testing.T) {
	ts, _ := newTestServer(t)
	item := createItem(t, ts, map[string]any{"title": "Contended"})
	id := int64(item["id"].(float64))
	const n = 16
	statuses := make([]int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			status, _ := do(t, ts, "POST", "/api/v1/items/"+jsonNumber(id)+"/loan", testToken,
				map[string]any{"borrower": "Borrower"})
			statuses[i] = status
		}(i)
	}
	wg.Wait()
	created, conflicts := 0, 0
	for _, st := range statuses {
		switch st {
		case 201:
			created++
		case 409:
			conflicts++
		default:
			t.Fatalf("unexpected status %d in %v", st, statuses)
		}
	}
	if created != 1 || conflicts != n-1 {
		t.Fatalf("created=%d conflicts=%d, want 1/%d", created, conflicts, n-1)
	}
	status, data := do(t, ts, "GET", "/api/v1/loans?active=true", testToken, nil)
	var loans []map[string]any
	mustJSON(t, data, &loans)
	if status != 200 || len(loans) != 1 {
		t.Fatalf("active loans: %d %s", status, data)
	}
	if loans[0]["item_title"] != "Contended" {
		t.Fatalf("loan missing item_title: %v", loans[0])
	}
}

func TestAuthRateLimitAndHeaders(t *testing.T) {
	ts, _ := newTestServer(t)
	status, hdr, _ := doHeaders(t, ts, "GET", "/api/v1/items", nil, nil)
	if status != 401 {
		t.Fatalf("unauthenticated: %d", status)
	}
	if hdr.Get("WWW-Authenticate") == "" || hdr.Get("X-Request-Id") == "" ||
		!strings.Contains(hdr.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatalf("missing security headers: %v", hdr)
	}
	for i := 0; i < authFailLimit; i++ {
		do(t, ts, "GET", "/api/v1/items", "wrong", nil)
	}
	// Further failures are rate limited, but a valid token from the
	// same IP is never locked out by somebody else's failures.
	status, hdr, data := doHeaders(t, ts, "GET", "/api/v1/items",
		map[string]string{"Authorization": "Bearer wrong"}, nil)
	if status != 429 || hdr.Get("Retry-After") == "" || !strings.Contains(string(data), "rate_limited") {
		t.Fatalf("expected 429 after %d failures: %d %s", authFailLimit, status, data)
	}
	status, _, _ = doHeaders(t, ts, "GET", "/api/v1/items", authHeaders(), nil)
	if status != 200 {
		t.Fatalf("valid token locked out by limiter: %d", status)
	}
}

func TestMethodNotAllowed(t *testing.T) {
	ts, _ := newTestServer(t)
	status, hdr, data := doHeaders(t, ts, "PATCH", "/api/v1/items", authHeaders(), nil)
	if status != 405 || !strings.Contains(hdr.Get("Allow"), "GET") ||
		!strings.Contains(string(data), "method_not_allowed") {
		t.Fatalf("PATCH /items: %d allow=%q %s", status, hdr.Get("Allow"), data)
	}
}

func TestPaginationAndParamValidation(t *testing.T) {
	ts, _ := newTestServer(t)
	bad := []string{
		"/api/v1/items?category_id=0",
		"/api/v1/items?category_id=-3",
		"/api/v1/items?location_id=abc",
		"/api/v1/items?offset=1000001",
		"/api/v1/items?offset=-1",
		"/api/v1/items?limit=0",
		"/api/v1/items?sort=random",
		"/api/v1/items?q=" + strings.Repeat("a", 501),
		"/api/v1/loans?limit=0",
		"/api/v1/loans?active=maybe",
		"/api/v1/export?format=xml",
	}
	for _, path := range bad {
		status, data := do(t, ts, "GET", path, testToken, nil)
		if status != 400 {
			t.Fatalf("GET %s: %d %s", path, status, data)
		}
	}
	status, _ := do(t, ts, "DELETE", "/api/v1/categories/1?force=banana", testToken, nil)
	if status != 400 {
		t.Fatalf("force=banana: %d", status)
	}
	// FTS punctuation must not error or broaden the search.
	createItem(t, ts, map[string]any{"title": "Dune"})
	for _, q := range []string{"!!!", "*", "Dune+OR+Nothing"} {
		status, data := do(t, ts, "GET", "/api/v1/items?q="+q, testToken, nil)
		if status != 200 {
			t.Fatalf("q=%s: %d %s", q, status, data)
		}
		if q != "Dune+OR+Nothing" && !strings.Contains(string(data), `"total":0`) {
			t.Fatalf("q=%s should match nothing: %s", q, data)
		}
		if q == "Dune+OR+Nothing" && !strings.Contains(string(data), `"total":0`) {
			t.Fatalf("OR must be treated as a term, not an operator: %s", data)
		}
	}
}

func TestBodyValidationEdges(t *testing.T) {
	ts, _ := newTestServer(t)
	// Trailing JSON value.
	status, _ := do(t, ts, "POST", "/api/v1/items", testToken, `{"title":"x"} {"title":"y"}`)
	if status != 400 {
		t.Fatalf("trailing JSON: %d", status)
	}
	// Oversized JSON body -> 413, not 400.
	big := `{"title":"` + strings.Repeat("a", (1<<20)+10) + `"}`
	status, data := do(t, ts, "POST", "/api/v1/items", testToken, big)
	if status != 413 || !strings.Contains(string(data), "too_large") {
		t.Fatalf("oversized JSON: %d %s", status, data)
	}
	// Invalid category colour.
	status, _ = do(t, ts, "POST", "/api/v1/categories", testToken,
		map[string]any{"name": "Bad", "color": "red;evil"})
	if status != 400 {
		t.Fatalf("bad colour: %d", status)
	}
	// Empty due_at becomes null; category_name always present.
	item := createItem(t, ts, map[string]any{"title": "NoCat"})
	if v, ok := item["category_name"]; !ok || v != "" {
		t.Fatalf("category_name should be present and empty: %v", item)
	}
	id := int64(item["id"].(float64))
	status, data = do(t, ts, "POST", "/api/v1/items/"+jsonNumber(id)+"/loan", testToken,
		map[string]any{"borrower": "Ada", "due_at": ""})
	if status != 201 || !strings.Contains(string(data), `"due_at":null`) ||
		!strings.Contains(string(data), `"item_title":"NoCat"`) {
		t.Fatalf("loan with empty due_at: %d %s", status, data)
	}
}

func uploadPhotoBytes(t *testing.T, ts *httptest.Server, itemID int64, name string, data []byte) (int, []byte) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", name)
	fw.Write(data)
	mw.Close()
	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/items/"+jsonNumber(itemID)+"/photos", &buf)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body
}

var testPNG = []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d,
	0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01, 0x08,
	0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89, 0x00, 0x00, 0x00, 0x0a, 0x49,
	0x44, 0x41, 0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00, 0x05, 0x00, 0x01,
	0x0d, 0x0a, 0x2d, 0xb4, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
	0x42, 0x60, 0x82}

func TestPhotoValidationAndCaching(t *testing.T) {
	ts, _ := newTestServer(t)
	item := createItem(t, ts, map[string]any{"title": "Pics"})
	id := int64(item["id"].(float64))

	// PNG magic bytes only: sniffing passes, decoding must reject.
	if status, data := uploadPhotoBytes(t, ts, id, "x.png", testPNG[:8]); status != 415 {
		t.Fatalf("truncated PNG: %d %s", status, data)
	}
	// Huge declared dimensions (decompression bomb) -> 413.
	bomb := make([]byte, 0, 33)
	bomb = append(bomb, testPNG[:8]...)
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], 100000)
	binary.BigEndian.PutUint32(ihdr[4:8], 100000)
	ihdr[8] = 8
	ihdr[9] = 6
	chunk := append([]byte("IHDR"), ihdr...)
	bomb = append(bomb, 0, 0, 0, 13)
	bomb = append(bomb, chunk...)
	crc := make([]byte, 4)
	binary.BigEndian.PutUint32(crc, crc32.ChecksumIEEE(chunk))
	bomb = append(bomb, crc...)
	if status, data := uploadPhotoBytes(t, ts, id, "bomb.png", bomb); status != 413 {
		t.Fatalf("dimension bomb: %d %s", status, data)
	}
	// Minimal lossless WebP header (1x1) is accepted.
	webp := []byte("RIFF\x15\x00\x00\x00WEBPVP8L\x09\x00\x00\x00\x2f\x00\x00\x00\x00\x00\x00\x00\x00")
	if status, data := uploadPhotoBytes(t, ts, id, "x.webp", webp); status != 201 {
		t.Fatalf("webp upload: %d %s", status, data)
	}
	// ETag / immutable caching + conditional request.
	status, data := uploadPhotoBytes(t, ts, id, "cover.png", testPNG)
	if status != 201 {
		t.Fatalf("png upload: %d %s", status, data)
	}
	var photo map[string]any
	mustJSON(t, data, &photo)
	photoID := int64(photo["id"].(float64))
	status, hdr, _ := doHeaders(t, ts, "GET", "/api/v1/photos/"+jsonNumber(photoID), authHeaders(), nil)
	etag := hdr.Get("ETag")
	if status != 200 || etag == "" || !strings.Contains(hdr.Get("Cache-Control"), "immutable") {
		t.Fatalf("photo headers: %d etag=%q cache=%q", status, etag, hdr.Get("Cache-Control"))
	}
	h := authHeaders()
	h["If-None-Match"] = etag
	status, _, _ = doHeaders(t, ts, "GET", "/api/v1/photos/"+jsonNumber(photoID), h, nil)
	if status != 304 {
		t.Fatalf("If-None-Match: %d", status)
	}
}

func TestGzipJSON(t *testing.T) {
	ts, _ := newTestServer(t)
	createItem(t, ts, map[string]any{"title": strings.Repeat("Long title ", 30)})
	h := authHeaders()
	h["Accept-Encoding"] = "gzip"
	status, hdr, data := doHeaders(t, ts, "GET", "/api/v1/items", h, nil)
	if status != 200 || hdr.Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzip: %d encoding=%q", status, hdr.Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := io.ReadAll(zr)
	if !strings.Contains(string(plain), "Long title") {
		t.Fatalf("gzipped body does not decode to items: %s", plain)
	}
}

func TestImportValidationAndIntegrity(t *testing.T) {
	ts, dir := newTestServer(t)
	item := createItem(t, ts, map[string]any{"title": "KeepMe", "tags": []string{"orig"}})
	id := int64(item["id"].(float64))
	if status, data := uploadPhotoBytes(t, ts, id, "c.png", testPNG); status != 201 {
		t.Fatalf("upload: %d %s", status, data)
	}
	photos, _ := os.ReadDir(filepath.Join(dir, "photos"))
	if len(photos) != 1 {
		t.Fatalf("expected 1 photo file, got %d", len(photos))
	}

	bad := []string{
		// duplicate active loans for one item
		`{"version":1,"categories":[],"locations":[],"tags":[],"items":[{"id":1,"title":"A"}],
		  "loans":[{"id":1,"item_id":1,"borrower":"X"},{"id":2,"item_id":1,"borrower":"Y"}],"photos":[]}`,
		// location cycle
		`{"version":1,"categories":[],"tags":[],"items":[],"loans":[],"photos":[],
		  "locations":[{"id":1,"name":"A","parent_id":2},{"id":2,"name":"B","parent_id":1}]}`,
		// item referencing missing category
		`{"version":1,"categories":[],"locations":[],"tags":[],"loans":[],"photos":[],
		  "items":[{"id":1,"title":"A","category_id":99}]}`,
		// duplicate item ids
		`{"version":1,"categories":[],"locations":[],"tags":[],"loans":[],"photos":[],
		  "items":[{"id":1,"title":"A"},{"id":1,"title":"B"}]}`,
		// duplicate category names (case-insensitive)
		`{"version":1,"locations":[],"tags":[],"items":[],"loans":[],"photos":[],
		  "categories":[{"id":1,"name":"Books"},{"id":2,"name":"books"}]}`,
		// loan for missing item
		`{"version":1,"categories":[],"locations":[],"tags":[],"items":[],"photos":[],
		  "loans":[{"id":1,"item_id":7,"borrower":"X"}]}`,
	}
	for i, doc := range bad {
		status, data := do(t, ts, "POST", "/api/v1/import", testToken, doc)
		if status != 400 {
			t.Fatalf("bad import %d: %d %s", i, status, data)
		}
		// Existing data untouched.
		status, data = do(t, ts, "GET", "/api/v1/items?q=KeepMe", testToken, nil)
		if status != 200 || !strings.Contains(string(data), `"total":1`) {
			t.Fatalf("data changed after bad import %d: %s", i, data)
		}
	}

	// Valid import: orphan tag preserved, photo files removed.
	good := `{"version":1,"categories":[],"locations":[],
		"tags":[{"id":5,"name":"orphan"}],
		"items":[{"id":3,"title":"Imported","tags":["used"]}],
		"loans":[],"photos":[]}`
	status, data := do(t, ts, "POST", "/api/v1/import", testToken, good)
	if status != 200 || !strings.Contains(string(data), `"tags":1`) {
		t.Fatalf("good import: %d %s", status, data)
	}
	status, data = do(t, ts, "GET", "/api/v1/tags", testToken, nil)
	if status != 200 || !strings.Contains(string(data), "orphan") || !strings.Contains(string(data), "used") {
		t.Fatalf("tags after import: %d %s", status, data)
	}
	photos, _ = os.ReadDir(filepath.Join(dir, "photos"))
	if len(photos) != 0 {
		t.Fatalf("photo files should be cleared by import, %d remain", len(photos))
	}
}

func TestCSVFormulaEscapingAndLoansPagination(t *testing.T) {
	ts, _ := newTestServer(t)
	item := createItem(t, ts, map[string]any{"title": "=HYPERLINK(\"http://evil\")"})
	id := int64(item["id"].(float64))
	status, data := do(t, ts, "GET", "/api/v1/export?format=csv", testToken, nil)
	if status != 200 || !strings.Contains(string(data), "'=HYPERLINK") {
		t.Fatalf("csv formula not escaped: %d %s", status, data)
	}
	for _, borrower := range []string{"A", "B"} {
		_, loanData := do(t, ts, "POST", "/api/v1/items/"+jsonNumber(id)+"/loan", testToken,
			map[string]any{"borrower": borrower})
		var loan map[string]any
		mustJSON(t, loanData, &loan)
		do(t, ts, "POST", "/api/v1/loans/"+jsonNumber(int64(loan["id"].(float64)))+"/return", testToken, nil)
	}
	status, data = do(t, ts, "GET", "/api/v1/loans?limit=1&offset=1", testToken, nil)
	var loans []map[string]any
	mustJSON(t, data, &loans)
	if status != 200 || len(loans) != 1 {
		t.Fatalf("loans pagination: %d %s", status, data)
	}
	// Ensure exported JSON is still valid.
	status, data = do(t, ts, "GET", "/api/v1/export", testToken, nil)
	var doc map[string]any
	if status != 200 || json.Unmarshal(data, &doc) != nil {
		t.Fatalf("export json: %d", status)
	}
}

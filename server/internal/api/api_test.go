package api

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Maisie-the-cat/agentic/server/internal/db"
)

const testToken = "test-token-123"

func newTestServer(t *testing.T) (*httptest.Server, string) {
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
	return ts, dir
}

func do(t *testing.T, ts *httptest.Server, method, path, token string, body any) (int, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		switch b := body.(type) {
		case []byte:
			rdr = bytes.NewReader(b)
		case string:
			rdr = strings.NewReader(b)
		default:
			data, err := json.Marshal(b)
			if err != nil {
				t.Fatal(err)
			}
			rdr = bytes.NewReader(data)
		}
	}
	req, err := http.NewRequest(method, ts.URL+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data
}

func mustJSON(t *testing.T, data []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatalf("bad JSON %s: %v", data, err)
	}
}

func createItem(t *testing.T, ts *httptest.Server, body map[string]any) map[string]any {
	t.Helper()
	status, data := do(t, ts, "POST", "/api/v1/items", testToken, body)
	if status != 201 {
		t.Fatalf("create item: %d %s", status, data)
	}
	var item map[string]any
	mustJSON(t, data, &item)
	return item
}

func TestHealthAndAuth(t *testing.T) {
	ts, _ := newTestServer(t)
	status, data := do(t, ts, "GET", "/api/v1/health", "", nil)
	if status != 200 || !strings.Contains(string(data), `"ok"`) {
		t.Fatalf("health: %d %s", status, data)
	}
	for _, token := range []string{"", "wrong"} {
		status, data = do(t, ts, "GET", "/api/v1/items", token, nil)
		if status != 401 || !strings.Contains(string(data), `"unauthorized"`) {
			t.Fatalf("auth token %q: %d %s", token, status, data)
		}
	}
}

func TestItemCRUDAndFTS(t *testing.T) {
	ts, _ := newTestServer(t)
	// Seeded categories exist.
	status, data := do(t, ts, "GET", "/api/v1/categories", testToken, nil)
	if status != 200 || !strings.Contains(string(data), "Books") {
		t.Fatalf("categories: %d %s", status, data)
	}
	item := createItem(t, ts, map[string]any{
		"title": "The Left Hand of Darkness", "creator": "Ursula K. Le Guin",
		"category_id": 1, "isbn": "9780441478125", "rating": 5,
		"purchase_price_cents": 1299, "tags": []string{"sci-fi", "classic"},
	})
	id := int64(item["id"].(float64))
	if item["category_name"] != "Books" || len(item["tags"].([]any)) != 2 {
		t.Fatalf("unexpected item: %v", item)
	}
	createItem(t, ts, map[string]any{"title": "Dune", "creator": "Frank Herbert", "category_id": 1})

	// FTS search by creator prefix and by title.
	for _, q := range []string{"Le+Guin", "Darkness", "9780441478125"} {
		status, data = do(t, ts, "GET", "/api/v1/items?q="+q, testToken, nil)
		var list struct {
			Items []map[string]any `json:"items"`
			Total int              `json:"total"`
		}
		mustJSON(t, data, &list)
		if status != 200 || list.Total != 1 {
			t.Fatalf("search %s: %d %s", q, status, data)
		}
	}
	// Tag filter.
	status, data = do(t, ts, "GET", "/api/v1/items?tag=SCI-FI", testToken, nil)
	if status != 200 || !strings.Contains(string(data), `"total":1`) {
		t.Fatalf("tag filter: %d %s", status, data)
	}
	// Update (full replacement) then verify FTS follows.
	status, data = do(t, ts, "PUT", "/api/v1/items/"+jsonNumber(id), testToken, map[string]any{
		"title": "The Dispossessed", "creator": "Ursula K. Le Guin", "category_id": 1,
	})
	if status != 200 {
		t.Fatalf("update: %d %s", status, data)
	}
	status, data = do(t, ts, "GET", "/api/v1/items?q=Darkness", testToken, nil)
	if status != 200 || !strings.Contains(string(data), `"total":0`) {
		t.Fatalf("FTS after update: %s", data)
	}
	status, _ = do(t, ts, "DELETE", "/api/v1/items/"+jsonNumber(id), testToken, nil)
	if status != 204 {
		t.Fatalf("delete: %d", status)
	}
	status, _ = do(t, ts, "GET", "/api/v1/items/"+jsonNumber(id), testToken, nil)
	if status != 404 {
		t.Fatalf("get after delete: %d", status)
	}
}

func jsonNumber(id int64) string {
	b, _ := json.Marshal(id)
	return string(b)
}

func TestValidation(t *testing.T) {
	ts, _ := newTestServer(t)
	cases := []map[string]any{
		{"title": ""},
		{"title": "x", "rating": 6},
		{"title": "x", "rating": -1},
		{"title": "x", "purchase_price_cents": -5},
		{"title": "x", "purchase_date": "yesterday"},
		{"title": "x", "category_id": 9999},
		{"title": strings.Repeat("a", 501)},
	}
	for i, body := range cases {
		status, data := do(t, ts, "POST", "/api/v1/items", testToken, body)
		if status != 400 || !strings.Contains(string(data), `"validation"`) {
			t.Fatalf("case %d: %d %s", i, status, data)
		}
	}
	status, data := do(t, ts, "POST", "/api/v1/items", testToken, "{not json")
	if status != 400 {
		t.Fatalf("bad json: %d %s", status, data)
	}
}

func TestLoanConflictAndReturn(t *testing.T) {
	ts, _ := newTestServer(t)
	item := createItem(t, ts, map[string]any{"title": "Loanable"})
	id := int64(item["id"].(float64))
	status, data := do(t, ts, "POST", "/api/v1/items/"+jsonNumber(id)+"/loan", testToken,
		map[string]any{"borrower": "Ada", "due_at": "2027-01-01"})
	if status != 201 {
		t.Fatalf("loan: %d %s", status, data)
	}
	var loan map[string]any
	mustJSON(t, data, &loan)
	loanID := int64(loan["id"].(float64))

	status, _ = do(t, ts, "POST", "/api/v1/items/"+jsonNumber(id)+"/loan", testToken,
		map[string]any{"borrower": "Bob"})
	if status != 409 {
		t.Fatalf("second loan should conflict: %d", status)
	}
	// loaned filter + active_loan embedded
	status, data = do(t, ts, "GET", "/api/v1/items?loaned=true", testToken, nil)
	if status != 200 || !strings.Contains(string(data), "Ada") {
		t.Fatalf("loaned list: %d %s", status, data)
	}
	status, data = do(t, ts, "POST", "/api/v1/loans/"+jsonNumber(loanID)+"/return", testToken, nil)
	if status != 200 || !strings.Contains(string(data), "returned_at") {
		t.Fatalf("return: %d %s", status, data)
	}
	status, _ = do(t, ts, "POST", "/api/v1/loans/"+jsonNumber(loanID)+"/return", testToken, nil)
	if status != 409 {
		t.Fatalf("double return: %d", status)
	}
	status, data = do(t, ts, "GET", "/api/v1/loans?active=true", testToken, nil)
	if status != 200 || strings.TrimSpace(string(data)) != "[]" {
		t.Fatalf("active loans: %d %s", status, data)
	}
}

func TestCategoryDeleteConflictAndForce(t *testing.T) {
	ts, _ := newTestServer(t)
	createItem(t, ts, map[string]any{"title": "In Books", "category_id": 1})
	status, _ := do(t, ts, "DELETE", "/api/v1/categories/1", testToken, nil)
	if status != 409 {
		t.Fatalf("delete in-use category: %d", status)
	}
	status, _ = do(t, ts, "DELETE", "/api/v1/categories/1?force=true", testToken, nil)
	if status != 204 {
		t.Fatalf("force delete: %d", status)
	}
	status, data := do(t, ts, "GET", "/api/v1/items", testToken, nil)
	if status != 200 || strings.Contains(string(data), `"category_id":1`) {
		t.Fatalf("items after force: %d %s", status, data)
	}
}

func TestPhotoUploadServeDelete(t *testing.T) {
	ts, _ := newTestServer(t)
	item := createItem(t, ts, map[string]any{"title": "Photogenic"})
	id := int64(item["id"].(float64))

	// Minimal valid PNG (1x1 transparent).
	png := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d,
		0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01, 0x08,
		0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89, 0x00, 0x00, 0x00, 0x0a, 0x49,
		0x44, 0x41, 0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00, 0x05, 0x00, 0x01,
		0x0d, 0x0a, 0x2d, 0xb4, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
		0x42, 0x60, 0x82}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "cover.png")
	fw.Write(png)
	mw.Close()
	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/items/"+jsonNumber(id)+"/photos", &buf)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("upload: %d %s", resp.StatusCode, data)
	}
	var photo map[string]any
	mustJSON(t, data, &photo)
	photoID := int64(photo["id"].(float64))

	status, data := do(t, ts, "GET", "/api/v1/photos/"+jsonNumber(photoID), testToken, nil)
	if status != 200 || !bytes.Equal(data, png) {
		t.Fatalf("serve photo: %d len=%d", status, len(data))
	}
	// Non-image rejected.
	var buf2 bytes.Buffer
	mw2 := multipart.NewWriter(&buf2)
	fw2, _ := mw2.CreateFormFile("file", "x.txt")
	fw2.Write([]byte("hello"))
	mw2.Close()
	req2, _ := http.NewRequest("POST", ts.URL+"/api/v1/items/"+jsonNumber(id)+"/photos", &buf2)
	req2.Header.Set("Authorization", "Bearer "+testToken)
	req2.Header.Set("Content-Type", mw2.FormDataContentType())
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != 415 {
		t.Fatalf("non-image upload: %d", resp2.StatusCode)
	}
	status, _ = do(t, ts, "DELETE", "/api/v1/photos/"+jsonNumber(photoID), testToken, nil)
	if status != 204 {
		t.Fatalf("delete photo: %d", status)
	}
}

func TestExportImportRoundtrip(t *testing.T) {
	ts, _ := newTestServer(t)
	status, data := do(t, ts, "POST", "/api/v1/locations", testToken, map[string]any{"name": "Shelf A"})
	if status != 201 {
		t.Fatalf("location: %d %s", status, data)
	}
	var loc map[string]any
	mustJSON(t, data, &loc)
	item := createItem(t, ts, map[string]any{
		"title": "Roundtrip", "creator": "Someone", "category_id": 2,
		"location_id": loc["id"], "tags": []string{"keep"}, "purchase_price_cents": 500,
	})
	id := int64(item["id"].(float64))
	status, _ = do(t, ts, "POST", "/api/v1/items/"+jsonNumber(id)+"/loan", testToken,
		map[string]any{"borrower": "Ada"})
	if status != 201 {
		t.Fatalf("loan: %d", status)
	}

	status, exported := do(t, ts, "GET", "/api/v1/export?format=json", testToken, nil)
	if status != 200 {
		t.Fatalf("export: %d %s", status, exported)
	}
	status, csvData := do(t, ts, "GET", "/api/v1/export?format=csv", testToken, nil)
	if status != 200 || !strings.Contains(string(csvData), "Roundtrip") {
		t.Fatalf("csv export: %d %s", status, csvData)
	}
	// Stats.
	status, data = do(t, ts, "GET", "/api/v1/stats", testToken, nil)
	if status != 200 || !strings.Contains(string(data), `"total_items":1`) ||
		!strings.Contains(string(data), `"active_loans":1`) ||
		!strings.Contains(string(data), `"total_value_cents":500`) {
		t.Fatalf("stats: %d %s", status, data)
	}

	// Wipe via importing an empty doc, then re-import the export.
	empty := `{"version":1,"categories":[],"locations":[],"tags":[],"items":[],"loans":[],"photos":[]}`
	status, data = do(t, ts, "POST", "/api/v1/import", testToken, empty)
	if status != 200 {
		t.Fatalf("import empty: %d %s", status, data)
	}
	status, data = do(t, ts, "GET", "/api/v1/items", testToken, nil)
	if status != 200 || !strings.Contains(string(data), `"total":0`) {
		t.Fatalf("after empty import: %s", data)
	}
	status, data = do(t, ts, "POST", "/api/v1/import", testToken, exported)
	if status != 200 {
		t.Fatalf("re-import: %d %s", status, data)
	}
	status, data = do(t, ts, "GET", "/api/v1/items?q=Roundtrip", testToken, nil)
	if status != 200 || !strings.Contains(string(data), `"total":1`) ||
		!strings.Contains(string(data), "Shelf A") || !strings.Contains(string(data), "keep") {
		t.Fatalf("after roundtrip: %d %s", status, data)
	}
	status, data = do(t, ts, "GET", "/api/v1/loans?active=true", testToken, nil)
	if status != 200 || !strings.Contains(string(data), "Ada") {
		t.Fatalf("loans after roundtrip: %d %s", status, data)
	}
}

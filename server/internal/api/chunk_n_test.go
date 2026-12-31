package api

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Maisie-the-cat/agentic/server/internal/db"
	"github.com/Maisie-the-cat/agentic/server/internal/models"
)

// Chunk N: total item/loan/tag/photo caps, quota-bypass and race
// fixes, and the web-session cap.

func newCappedServer(t *testing.T, mutate func(*Server)) (*httptest.Server, *sql.DB) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	s := &Server{DB: conn, DataDir: dir, Version: "test", EnvToken: testToken}
	if mutate != nil {
		mutate(s)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts, conn
}

func TestTotalCapDefaults(t *testing.T) {
	// The caps match the import/export row cap so an at-cap server
	// still exports a row-wise re-importable document.
	if maxTotalItems != 100_000 || maxTotalLoans != 100_000 ||
		maxTotalTags != 100_000 || maxTotalPhotos != 100_000 {
		t.Fatalf("caps = %d/%d/%d/%d, want 100000 each",
			maxTotalItems, maxTotalLoans, maxTotalTags, maxTotalPhotos)
	}
	if maxTotalItems != maxImportRows || maxTotalLoans != maxImportRows {
		t.Fatal("item/loan caps must align with the import row cap")
	}
	s := &Server{}
	if s.itemCap() != maxTotalItems || s.loanCap() != maxTotalLoans ||
		s.tagCap() != maxTotalTags || s.photoCap() != maxTotalPhotos {
		t.Fatal("zero-value Server must use the default caps")
	}
}

func TestItemCap(t *testing.T) {
	ts, _ := newCappedServer(t, func(s *Server) { s.MaxTotalItems = 2 })
	createItem(t, ts, map[string]any{"title": "One"})
	two := createItem(t, ts, map[string]any{"title": "Two"})
	status, data := do(t, ts, "POST", "/api/v1/items", testToken,
		map[string]any{"title": "Three"})
	if status != http.StatusInsufficientStorage ||
		!strings.Contains(string(data), `"quota_exceeded"`) ||
		!strings.Contains(string(data), "item limit reached (2 items)") {
		t.Fatalf("over-cap create: %d %s, want 507 quota_exceeded", status, data)
	}
	// Existing items stay editable and deletable at the cap.
	id := int64(two["id"].(float64))
	path := "/api/v1/items/" + strconv.FormatInt(id, 10)
	if status, data := do(t, ts, "PUT", path, testToken,
		map[string]any{"title": "Two (renamed)"}); status != 200 {
		t.Fatalf("update at cap: %d %s", status, data)
	}
	if status, data := do(t, ts, "DELETE", path, testToken, nil); status != 204 {
		t.Fatalf("delete at cap: %d %s", status, data)
	}
	createItem(t, ts, map[string]any{"title": "Three"})
}

func TestItemCapConcurrentCreates(t *testing.T) {
	ts, _ := newCappedServer(t, func(s *Server) { s.MaxTotalItems = 5 })
	const n = 20
	statuses := make([]int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			status, _ := do(t, ts, "POST", "/api/v1/items", testToken,
				map[string]any{"title": fmt.Sprintf("Item %d", i)})
			statuses[i] = status
		}(i)
	}
	wg.Wait()
	created, refused := 0, 0
	for _, status := range statuses {
		switch status {
		case 201:
			created++
		case http.StatusInsufficientStorage:
			refused++
		default:
			t.Fatalf("unexpected status %d in %v", status, statuses)
		}
	}
	if created != 5 || refused != n-5 {
		t.Fatalf("created %d refused %d, want 5/%d", created, refused, n-5)
	}
}

func TestLoanCap(t *testing.T) {
	ts, _ := newCappedServer(t, func(s *Server) { s.MaxTotalLoans = 1 })
	one := createItem(t, ts, map[string]any{"title": "One"})
	two := createItem(t, ts, map[string]any{"title": "Two"})
	oneID := int64(one["id"].(float64))
	twoID := int64(two["id"].(float64))
	loanPath := func(id int64) string {
		return "/api/v1/items/" + strconv.FormatInt(id, 10) + "/loan"
	}
	status, data := do(t, ts, "POST", loanPath(oneID), testToken,
		map[string]any{"borrower": "Ada"})
	if status != 201 {
		t.Fatalf("first loan: %d %s", status, data)
	}
	var loan map[string]any
	mustJSON(t, data, &loan)
	loanID := int64(loan["id"].(float64))
	// Returning never needs cap headroom.
	if status, data := do(t, ts, "POST",
		"/api/v1/loans/"+strconv.FormatInt(loanID, 10)+"/return",
		testToken, nil); status != 200 {
		t.Fatalf("return at cap: %d %s", status, data)
	}
	// History counts towards the cap.
	status, data = do(t, ts, "POST", loanPath(twoID), testToken,
		map[string]any{"borrower": "Bo"})
	if status != http.StatusInsufficientStorage ||
		!strings.Contains(string(data), "loan limit reached (1 loans)") {
		t.Fatalf("over-cap loan: %d %s, want 507 quota_exceeded", status, data)
	}
	// Deleting the item with the old loan frees the slot.
	if status, data := do(t, ts, "DELETE",
		"/api/v1/items/"+strconv.FormatInt(oneID, 10), testToken, nil); status != 204 {
		t.Fatalf("delete loaned item: %d %s", status, data)
	}
	if status, data := do(t, ts, "POST", loanPath(twoID), testToken,
		map[string]any{"borrower": "Bo"}); status != 201 {
		t.Fatalf("loan after freeing slot: %d %s", status, data)
	}
}

func TestTagCapViaItems(t *testing.T) {
	ts, _ := newCappedServer(t, func(s *Server) { s.MaxTotalTags = 2 })
	item := createItem(t, ts, map[string]any{
		"title": "Tagged", "tags": []string{"alpha", "beta"}})
	id := int64(item["id"].(float64))
	path := "/api/v1/items/" + strconv.FormatInt(id, 10)

	// A new tag through item create must not bypass the cap, and
	// the refused item must not be created either.
	status, data := do(t, ts, "POST", "/api/v1/items", testToken,
		map[string]any{"title": "Sneaky", "tags": []string{"gamma"}})
	if status != http.StatusInsufficientStorage ||
		!strings.Contains(string(data), "tag limit reached (2 tags)") {
		t.Fatalf("tag bypass via create: %d %s, want 507", status, data)
	}
	_, data = do(t, ts, "GET", "/api/v1/items", testToken, nil)
	var list struct {
		Total int `json:"total"`
	}
	mustJSON(t, data, &list)
	if list.Total != 1 {
		t.Fatalf("refused create left an item behind: total %d", list.Total)
	}
	// Reusing an existing tag at the cap is fine.
	createItem(t, ts, map[string]any{"title": "Reuse", "tags": []string{"alpha"}})
	// POST /tags: existing tag still returns 200, a new one is 507.
	if status, data := do(t, ts, "POST", "/api/v1/tags", testToken,
		map[string]any{"name": "ALPHA"}); status != 200 {
		t.Fatalf("existing tag at cap: %d %s", status, data)
	}
	if status, data := do(t, ts, "POST", "/api/v1/tags", testToken,
		map[string]any{"name": "gamma"}); status != http.StatusInsufficientStorage {
		t.Fatalf("new tag at cap: %d %s, want 507", status, data)
	}
	// Swapping beta for gamma on the only item using beta is
	// net-zero (beta is orphan-collected) and must succeed.
	if status, data := do(t, ts, "PUT", path, testToken,
		map[string]any{"title": "Tagged", "tags": []string{"alpha", "gamma"}}); status != 200 {
		t.Fatalf("tag swap at cap: %d %s", status, data)
	}
	// Growing the tag set past the cap is refused and changes nothing.
	status, data = do(t, ts, "PUT", path, testToken,
		map[string]any{"title": "Tagged", "tags": []string{"alpha", "gamma", "delta"}})
	if status != http.StatusInsufficientStorage {
		t.Fatalf("tag growth past cap: %d %s, want 507", status, data)
	}
	_, data = do(t, ts, "GET", path, testToken, nil)
	var after map[string]any
	mustJSON(t, data, &after)
	if tags := after["tags"].([]any); len(tags) != 2 {
		t.Fatalf("refused update changed tags: %v", tags)
	}
}

func TestImportTotalTagCap(t *testing.T) {
	doc := &ExportDoc{Version: 1, Categories: []models.Category{},
		Locations: []models.Location{}, Tags: []models.Tag{},
		Items: []*models.Item{}, Loans: []models.Loan{}, Photos: []models.Photo{}}
	for i := 1; i <= maxTotalTags; i++ {
		doc.Tags = append(doc.Tags, models.Tag{
			ID: int64(i), Name: fmt.Sprintf("tag-%d", i)})
	}
	doc.Items = []*models.Item{{ID: 1, Title: "X", Tags: []string{"one-too-many"}}}
	if msg := validateImport(doc); !strings.Contains(msg, "too many tags in total") {
		t.Fatalf("import tag total: %q", msg)
	}
	// An item tag already in the section does not double-count.
	doc.Items[0].Tags = []string{"TAG-1"}
	if msg := validateImport(doc); msg != "" {
		t.Fatalf("import at tag cap: %q", msg)
	}
}

func TestPhotoTotalCap(t *testing.T) {
	ts, _ := newCappedServer(t, func(s *Server) { s.MaxTotalPhotos = 1 })
	item := createItem(t, ts, map[string]any{"title": "Photogenic"})
	id := int64(item["id"].(float64))
	status, data := uploadPhotoBytes(t, ts, id, "a.png", testPNG)
	if status != 201 {
		t.Fatalf("first upload: %d %s", status, data)
	}
	var photo map[string]any
	mustJSON(t, data, &photo)
	photoID := int64(photo["id"].(float64))
	status, data = uploadPhotoBytes(t, ts, id, "b.png", testPNG)
	if status != http.StatusInsufficientStorage ||
		!strings.Contains(string(data), "photo limit reached (1 photos)") {
		t.Fatalf("over-cap upload: %d %s, want 507", status, data)
	}
	if status, data := do(t, ts, "DELETE",
		"/api/v1/photos/"+strconv.FormatInt(photoID, 10), testToken, nil); status != 204 {
		t.Fatalf("delete photo at cap: %d %s", status, data)
	}
	if status, data := uploadPhotoBytes(t, ts, id, "c.png", testPNG); status != 201 {
		t.Fatalf("upload after freeing slot: %d %s", status, data)
	}
}

func TestWebSessionCap(t *testing.T) {
	ts, conn := newCappedServer(t, nil)
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	var first, last *http.Cookie
	for i := 0; i < maxWebSessionsPerUser+5; i++ {
		resp, err := client.PostForm(ts.URL+"/ui/login",
			url.Values{"token": {testToken}})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 303 {
			t.Fatalf("login %d: %d", i, resp.StatusCode)
		}
		for _, c := range resp.Cookies() {
			if c.Name == webSessionCookie {
				if first == nil {
					first = c
				}
				last = c
			}
		}
	}
	var n int
	if err := conn.QueryRow(
		`SELECT COUNT(*) FROM web_sessions WHERE user_id=0`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != maxWebSessionsPerUser {
		t.Fatalf("stored sessions = %d, want cap %d", n, maxWebSessionsPerUser)
	}
	get := func(cookie *http.Cookie) int {
		req, _ := http.NewRequest("GET", ts.URL+"/ui", nil)
		req.AddCookie(cookie)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if status := get(first); status != 303 {
		t.Fatalf("oldest session should be signed out: %d", status)
	}
	if status := get(last); status != 200 {
		t.Fatalf("newest session should work: %d", status)
	}
}

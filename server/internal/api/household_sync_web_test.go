package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func createHouseholdUser(t *testing.T, ts *httptest.Server, name, role string) (int64, string) {
	t.Helper()
	status, data := do(t, ts, "POST", "/api/v1/household/users", testToken,
		map[string]any{"name": name, "role": role})
	if status != 201 {
		t.Fatalf("create household user %s: %d %s", name, status, data)
	}
	var u struct {
		ID    int64  `json:"id"`
		Token string `json:"token"`
	}
	mustJSON(t, data, &u)
	if u.ID == 0 || u.Token == "" {
		t.Fatalf("household user response missing id/token: %s", data)
	}
	return u.ID, u.Token
}

func TestHouseholdVisibilityEnforcement(t *testing.T) {
	ts, _ := newTestServer(t)
	adaID, ada := createHouseholdUser(t, ts, "Ada", "member")
	_, bob := createHouseholdUser(t, ts, "Bob", "member")
	_, ro := createHouseholdUser(t, ts, "Reader", "readonly")

	// /me identifies each principal; admin is id 0.
	status, data := do(t, ts, "GET", "/api/v1/me", ada, nil)
	if status != 200 || !strings.Contains(string(data), `"name":"Ada"`) {
		t.Fatalf("me: %d %s", status, data)
	}
	// Members cannot manage users or export/import.
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/v1/household/users"},
		{"GET", "/api/v1/export"},
		{"POST", "/api/v1/import"},
		{"GET", "/api/v1/crash-reports"},
	} {
		if status, _ := do(t, ts, tc.method, tc.path, ada, nil); status != 403 {
			t.Fatalf("member %s %s: %d, want 403", tc.method, tc.path, status)
		}
	}
	// Read-only token cannot write.
	if status, data := do(t, ts, "POST", "/api/v1/items", ro, map[string]any{"title": "Nope"}); status != 403 {
		t.Fatalf("readonly create: %d %s, want 403", status, data)
	}

	// Ada's private location + private item in it; a shared item too.
	status, data = do(t, ts, "POST", "/api/v1/locations", ada,
		map[string]any{"name": "Ada drawer", "visibility": "private"})
	if status != 201 {
		t.Fatalf("ada private location: %d %s", status, data)
	}
	var loc struct {
		ID         int64  `json:"id"`
		Visibility string `json:"visibility"`
		OwnerID    *int64 `json:"owner_id"`
	}
	mustJSON(t, data, &loc)
	if loc.Visibility != "private" || loc.OwnerID == nil || *loc.OwnerID != adaID {
		t.Fatalf("location visibility/owner: %+v", loc)
	}
	status, data = do(t, ts, "POST", "/api/v1/items", ada, map[string]any{
		"title": "Ada secret diary", "location_id": loc.ID, "visibility": "private",
		"purchase_price_cents": 500,
	})
	if status != 201 {
		t.Fatalf("ada private item: %d %s", status, data)
	}
	var secret map[string]any
	mustJSON(t, data, &secret)
	secretID := int64(secret["id"].(float64))
	shared := createItem(t, ts, map[string]any{"title": "Shared kettle", "purchase_price_cents": 1000})
	sharedID := int64(shared["id"].(float64))

	// Bob: list/get/locations/stats must not reveal Ada's private data.
	status, data = do(t, ts, "GET", "/api/v1/items", bob, nil)
	if status != 200 || strings.Contains(string(data), "secret diary") || !strings.Contains(string(data), "Shared kettle") {
		t.Fatalf("bob items: %d %s", status, data)
	}
	if status, _ := do(t, ts, "GET", "/api/v1/items/"+strconv.FormatInt(secretID, 10), bob, nil); status != 404 {
		t.Fatalf("bob get private item: %d, want 404", status)
	}
	_, data = do(t, ts, "GET", "/api/v1/locations", bob, nil)
	if strings.Contains(string(data), "Ada drawer") {
		t.Fatalf("bob locations leak: %s", data)
	}
	_, data = do(t, ts, "GET", "/api/v1/stats", bob, nil)
	var bobStats struct {
		TotalItems      int   `json:"total_items"`
		TotalValueCents int64 `json:"total_value_cents"`
	}
	mustJSON(t, data, &bobStats)
	if bobStats.TotalItems != 1 || bobStats.TotalValueCents != 1000 {
		t.Fatalf("bob stats leak private item: %+v (%s)", bobStats, data)
	}
	// Bob cannot put an item in Ada's private location, nor steal the
	// shared item by making it private (owned by admin).
	if status, _ := do(t, ts, "POST", "/api/v1/items", bob,
		map[string]any{"title": "Sneaky", "location_id": loc.ID}); status != 400 {
		t.Fatalf("bob item in ada location: %d, want 400", status)
	}
	if status, data := do(t, ts, "PUT", "/api/v1/items/"+strconv.FormatInt(sharedID, 10), bob,
		map[string]any{"title": "Shared kettle", "visibility": "private"}); status != 403 {
		t.Fatalf("bob steal shared item: %d %s, want 403", status, data)
	}
	// But Bob can edit shared fields.
	if status, data := do(t, ts, "PUT", "/api/v1/items/"+strconv.FormatInt(sharedID, 10), bob,
		map[string]any{"title": "Shared kettle (descaled)"}); status != 200 {
		t.Fatalf("bob edit shared item: %d %s", status, data)
	}
	// Admin sees everything.
	_, data = do(t, ts, "GET", "/api/v1/items", testToken, nil)
	if !strings.Contains(string(data), "secret diary") {
		t.Fatalf("admin items missing private: %s", data)
	}

	// Revoke Ada: token stops working. Delete Ada: private item
	// becomes admin-only, still not visible to Bob.
	status, data = do(t, ts, "PUT", "/api/v1/household/users/"+strconv.FormatInt(adaID, 10), testToken,
		map[string]any{"name": "Ada", "role": "member", "revoked": true})
	if status != 200 {
		t.Fatalf("revoke ada: %d %s", status, data)
	}
	if status, _ := do(t, ts, "GET", "/api/v1/items", ada, nil); status != 401 {
		t.Fatalf("revoked token: %d, want 401", status)
	}
	if status, _ := do(t, ts, "DELETE", "/api/v1/household/users/"+strconv.FormatInt(adaID, 10), testToken, nil); status != 204 {
		t.Fatalf("delete ada: %d", status)
	}
	if status, _ := do(t, ts, "GET", "/api/v1/items/"+strconv.FormatInt(secretID, 10), bob, nil); status != 404 {
		t.Fatalf("bob get orphaned private item: %d, want 404", status)
	}
	if status, _ := do(t, ts, "GET", "/api/v1/items/"+strconv.FormatInt(secretID, 10), testToken, nil); status != 200 {
		t.Fatalf("admin get orphaned private item: %d, want 200", status)
	}
}

type syncResp struct {
	Mode          string `json:"mode"`
	ResetRequired bool   `json:"reset_required"`
	NextCursor    string `json:"next_cursor"`
	HasMore       bool   `json:"has_more"`
	Snapshot      *struct {
		Items []map[string]any `json:"items"`
	} `json:"snapshot"`
	Changes []struct {
		Seq    int64          `json:"seq"`
		Entity string         `json:"entity"`
		ID     int64          `json:"id"`
		Action string         `json:"action"`
		Data   map[string]any `json:"data"`
	} `json:"changes"`
	Tombstones []struct {
		Entity string `json:"entity"`
		ID     int64  `json:"id"`
	} `json:"tombstones"`
}

func getSync(t *testing.T, ts *httptest.Server, token, path string) (int, http.Header, syncResp) {
	t.Helper()
	req, _ := http.NewRequest("GET", ts.URL+path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var out syncResp
	if resp.StatusCode == 200 {
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("sync JSON: %v (%s)", err, body)
		}
	}
	return resp.StatusCode, resp.Header, out
}

func TestDeltaSync(t *testing.T) {
	ts, _ := newTestServer(t)
	_, bob := createHouseholdUser(t, ts, "Bob", "member")
	a := createItem(t, ts, map[string]any{"title": "Alpha"})
	aID := int64(a["id"].(float64))

	// Snapshot first.
	status, hdr, snap := getSync(t, ts, testToken, "/api/v1/sync")
	if status != 200 || snap.Mode != "snapshot" || snap.Snapshot == nil || len(snap.Snapshot.Items) != 1 {
		t.Fatalf("snapshot: %d %+v", status, snap)
	}
	if hdr.Get("ETag") == "" || snap.NextCursor == "" {
		t.Fatalf("snapshot missing ETag/cursor: %v %q", hdr, snap.NextCursor)
	}
	cursor := snap.NextCursor

	// No changes: empty delta, ETag revalidation gives 304.
	status, hdr, delta := getSync(t, ts, testToken, "/api/v1/sync?since="+url.QueryEscape(cursor))
	if status != 200 || delta.Mode != "delta" || len(delta.Changes) != 0 || delta.HasMore {
		t.Fatalf("empty delta: %d %+v", status, delta)
	}
	req, _ := http.NewRequest("GET", ts.URL+"/api/v1/sync?since="+url.QueryEscape(cursor), nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("If-None-Match", hdr.Get("ETag"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 304 {
		t.Fatalf("sync If-None-Match: %d, want 304", resp.StatusCode)
	}

	// Create + update + delete: delta carries upserts and a tombstone.
	b := createItem(t, ts, map[string]any{"title": "Beta"})
	bID := int64(b["id"].(float64))
	if status, data := do(t, ts, "PUT", "/api/v1/items/"+strconv.FormatInt(aID, 10), testToken,
		map[string]any{"title": "Alpha revised"}); status != 200 {
		t.Fatalf("update alpha: %d %s", status, data)
	}
	if status, _ := do(t, ts, "DELETE", "/api/v1/items/"+strconv.FormatInt(bID, 10), testToken, nil); status != 204 {
		t.Fatalf("delete beta: %d", status)
	}
	_, _, delta = getSync(t, ts, testToken, "/api/v1/sync?since="+url.QueryEscape(cursor))
	seen := map[string]string{}
	for _, c := range delta.Changes {
		if c.Entity == "item" {
			seen[strconv.FormatInt(c.ID, 10)] = c.Action
			if c.Action == "upsert" && c.Data == nil {
				t.Fatalf("upsert without data: %+v", c)
			}
			if c.Action == "delete" && c.Data != nil {
				t.Fatalf("tombstone with data: %+v", c)
			}
		}
	}
	if seen[strconv.FormatInt(aID, 10)] != "upsert" || seen[strconv.FormatInt(bID, 10)] != "delete" {
		t.Fatalf("delta actions: %v (%+v)", seen, delta.Changes)
	}
	if len(delta.Tombstones) != 1 || delta.Tombstones[0].ID != bID {
		t.Fatalf("tombstones: %+v", delta.Tombstones)
	}

	// Paging: limit=1 walks with has_more and advancing cursors.
	_, _, page := getSync(t, ts, testToken, "/api/v1/sync?since="+url.QueryEscape(cursor)+"&limit=1")
	if !page.HasMore || page.NextCursor == cursor {
		t.Fatalf("paged delta: %+v", page)
	}

	// Bad cursor is a 400; a future cursor resets to a snapshot.
	if status, _ := do(t, ts, "GET", "/api/v1/sync?since=not-a-cursor!!", testToken, nil); status != 400 {
		t.Fatalf("bad cursor: %d, want 400", status)
	}
	_, _, reset := getSync(t, ts, testToken, "/api/v1/sync?since=999999999")
	if reset.Mode != "snapshot" || !reset.ResetRequired {
		t.Fatalf("future cursor: %+v, want snapshot reset", reset)
	}

	// Privacy transition: admin makes Alpha private (admin-owned);
	// Bob's delta must evict it via a delete tombstone, and Bob's
	// snapshot must not contain it.
	_, _, bobSnap := getSync(t, ts, bob, "/api/v1/sync")
	bobCursor := bobSnap.NextCursor
	if status, data := do(t, ts, "PUT", "/api/v1/items/"+strconv.FormatInt(aID, 10), testToken,
		map[string]any{"title": "Alpha revised", "visibility": "private"}); status != 200 {
		t.Fatalf("make alpha private: %d %s", status, data)
	}
	_, _, bobDelta := getSync(t, ts, bob, "/api/v1/sync?since="+url.QueryEscape(bobCursor))
	found := false
	for _, c := range bobDelta.Changes {
		if c.Entity == "item" && c.ID == aID {
			found = true
			if c.Action != "delete" || c.Data != nil {
				t.Fatalf("bob privacy transition: %+v, want delete tombstone", c)
			}
		}
	}
	if !found {
		t.Fatalf("bob delta missing eviction for alpha: %+v", bobDelta.Changes)
	}
	_, _, bobSnap2 := getSync(t, ts, bob, "/api/v1/sync")
	for _, it := range bobSnap2.Snapshot.Items {
		if int64(it["id"].(float64)) == aID {
			t.Fatalf("bob snapshot contains private alpha")
		}
	}
}

func TestStatsExtensionsAndETag(t *testing.T) {
	ts, _ := newTestServer(t)
	createItem(t, ts, map[string]any{
		"title": "Dune", "creator": "Frank Herbert", "format": "Paperback",
		"condition": "Good", "rating": 5, "purchase_price_cents": 1299,
		"purchase_date": "2024-03-01", "tags": []string{"sci-fi"},
	})
	createItem(t, ts, map[string]any{"title": "Unpriced thing"})
	req, _ := http.NewRequest("GET", ts.URL+"/api/v1/stats", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("stats: %d %s", resp.StatusCode, body)
	}
	var stats map[string]any
	mustJSON(t, body, &stats)
	for _, key := range []string{"total_items", "by_category", "by_location", "total_value_cents",
		"active_loans", "by_tag", "by_format", "by_platform", "by_condition", "by_purchase_year",
		"top_creators", "ratings", "value", "completeness", "visibility", "added", "added_by_month", "loans"} {
		if _, ok := stats[key]; !ok {
			t.Fatalf("stats missing %q: %s", key, body)
		}
	}
	if stats["total_items"].(float64) != 2 {
		t.Fatalf("total_items: %v", stats["total_items"])
	}
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("stats missing ETag")
	}
	req2, _ := http.NewRequest("GET", ts.URL+"/api/v1/stats", nil)
	req2.Header.Set("Authorization", "Bearer "+testToken)
	req2.Header.Set("If-None-Match", etag)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != 304 {
		t.Fatalf("stats If-None-Match: %d, want 304", resp2.StatusCode)
	}
	// Backup status shape.
	status, data := do(t, ts, "GET", "/api/v1/backup-status", testToken, nil)
	if status != 200 || !strings.Contains(string(data), "export_reminder_due") {
		t.Fatalf("backup-status: %d %s", status, data)
	}
}

func TestWebUI(t *testing.T) {
	ts, _ := newTestServer(t)
	_, bob := createHouseholdUser(t, ts, "Bob", "member")
	createItem(t, ts, map[string]any{"title": "Shared <b>kettle</b>"})
	status, data := do(t, ts, "POST", "/api/v1/items", testToken,
		map[string]any{"title": "Admin secret", "visibility": "private"})
	if status != 201 {
		t.Fatalf("admin private item: %d %s", status, data)
	}

	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	// Unauthenticated: redirect to login.
	resp, err := client.Get(ts.URL + "/ui")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 303 || resp.Header.Get("Location") != "/ui/login" {
		t.Fatalf("unauth /ui: %d -> %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	// Wrong token: 401, no cookie.
	resp, err = client.PostForm(ts.URL+"/ui/login", url.Values{"token": {"wrong"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("wrong login: %d", resp.StatusCode)
	}
	// Bob signs in: sees shared (escaped), not admin-private.
	resp, err = client.PostForm(ts.URL+"/ui/login", url.Values{"token": {bob}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 303 {
		t.Fatalf("bob login: %d", resp.StatusCode)
	}
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == webSessionCookie {
			cookie = c
		}
	}
	if cookie == nil || !cookie.HttpOnly {
		t.Fatalf("session cookie missing/not HttpOnly: %v", resp.Cookies())
	}
	get := func(path string) (int, string) {
		req, _ := http.NewRequest("GET", ts.URL+path, nil)
		req.AddCookie(cookie)
		r, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, string(b)
	}
	status, body := get("/ui")
	if status != 200 || !strings.Contains(body, "Shared &lt;b&gt;kettle&lt;/b&gt;") ||
		strings.Contains(body, "Admin secret") {
		t.Fatalf("bob web home: %d %s", status, body)
	}
	if status, body := get("/ui/stats"); status != 200 || !strings.Contains(body, "Stats") {
		t.Fatalf("web stats: %d %s", status, body)
	}
	if status, body := get("/ui/loans"); status != 200 || !strings.Contains(body, "Loans") {
		t.Fatalf("web loans: %d %s", status, body)
	}
	// Logout invalidates the session server-side.
	req, _ := http.NewRequest("POST", ts.URL+"/ui/logout", nil)
	req.AddCookie(cookie)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if status, _ := get("/ui"); status != 303 {
		t.Fatalf("after logout /ui: %d, want redirect to login", status)
	}
}

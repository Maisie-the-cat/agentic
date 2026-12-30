// SPDX-License-Identifier: GPL-3.0-only
package api

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Maisie-the-cat/agentic/server/internal/db"
)

func crashBody(stack string) map[string]any {
	return map[string]any{
		"client_report_id": "11111111-2222-3333-4444-555555555555",
		"occurred_at":      time.Now().UTC().Add(-time.Hour).Format(time.RFC3339),
		"app_version":      "0.1.0",
		"android_version":  "15 (SDK 35)",
		"device_model":     "Pixel 8",
		"exception_type":   "java.lang.IllegalStateException",
		"stack_trace":      stack,
	}
}

func TestCrashReportAuthAndCRUD(t *testing.T) {
	ts, _ := newTestServer(t)
	body := crashBody("java.lang.IllegalStateException: boom\n\tat com.agentic.inventory.MainActivity.onCreate(MainActivity.kt:42)")

	// Every crash-report endpoint requires auth, like the rest.
	for _, tc := range []struct{ method, path string }{
		{"POST", "/api/v1/crash-reports"},
		{"GET", "/api/v1/crash-reports"},
		{"GET", "/api/v1/crash-reports/1"},
		{"DELETE", "/api/v1/crash-reports/1"},
	} {
		for _, token := range []string{"", "wrong"} {
			status, data := do(t, ts, tc.method, tc.path, token, body)
			if status != 401 {
				t.Fatalf("%s %s token %q: %d %s", tc.method, tc.path, token, status, data)
			}
		}
	}

	status, data := do(t, ts, "POST", "/api/v1/crash-reports", testToken, body)
	if status != 201 {
		t.Fatalf("create: %d %s", status, data)
	}
	var created map[string]any
	mustJSON(t, data, &created)
	id := int64(created["id"].(float64))
	if created["app_version"] != "0.1.0" || created["device_model"] != "Pixel 8" ||
		!strings.Contains(created["stack_trace"].(string), "IllegalStateException") {
		t.Fatalf("unexpected report: %v", created)
	}

	// A retried upload with the same client_report_id replays the
	// original (200, same id) instead of duplicating.
	status, data = do(t, ts, "POST", "/api/v1/crash-reports", testToken, body)
	if status != 200 {
		t.Fatalf("replay: %d %s", status, data)
	}
	var replay map[string]any
	mustJSON(t, data, &replay)
	if int64(replay["id"].(float64)) != id {
		t.Fatalf("replay id %v, want %d", replay["id"], id)
	}

	// List is summaries only: no stack_trace shipped.
	status, data = do(t, ts, "GET", "/api/v1/crash-reports", testToken, nil)
	if status != 200 || strings.Contains(string(data), "stack_trace") {
		t.Fatalf("list: %d %s", status, data)
	}
	var list struct {
		Reports []map[string]any `json:"crash_reports"`
		Total   int              `json:"total"`
	}
	mustJSON(t, data, &list)
	if list.Total != 1 || len(list.Reports) != 1 ||
		list.Reports[0]["exception_type"] != "java.lang.IllegalStateException" {
		t.Fatalf("list content: %s", data)
	}

	status, data = do(t, ts, "GET", fmt.Sprintf("/api/v1/crash-reports/%d", id), testToken, nil)
	if status != 200 || !strings.Contains(string(data), "MainActivity.kt:42") {
		t.Fatalf("get: %d %s", status, data)
	}

	status, _ = do(t, ts, "DELETE", fmt.Sprintf("/api/v1/crash-reports/%d", id), testToken, nil)
	if status != 204 {
		t.Fatalf("delete: %d", status)
	}
	status, _ = do(t, ts, "GET", fmt.Sprintf("/api/v1/crash-reports/%d", id), testToken, nil)
	if status != 404 {
		t.Fatalf("get after delete: %d", status)
	}
	status, _ = do(t, ts, "DELETE", fmt.Sprintf("/api/v1/crash-reports/%d", id), testToken, nil)
	if status != 404 {
		t.Fatalf("delete after delete: %d", status)
	}
	// Non-numeric id is 404, matching the rest of the API.
	status, _ = do(t, ts, "GET", "/api/v1/crash-reports/abc", testToken, nil)
	if status != 404 {
		t.Fatalf("get abc: %d", status)
	}
	// Wrong method on the right path is 405.
	status, _ = do(t, ts, "PUT", "/api/v1/crash-reports", testToken, body)
	if status != 405 {
		t.Fatalf("PUT list: %d", status)
	}
}

func TestCrashReportScrubbedServerSide(t *testing.T) {
	ts, _ := newTestServer(t)
	secretToken := strings.Repeat("a1", 24) // 48 hex, token-shaped
	stack := strings.Join([]string{
		"java.io.IOException: failed for Authorization: Bearer " + secretToken,
		"url http://samuel:hunter2pass@192.168.1.10:8471/api/v1/items?token=abc123secret&x=1",
		`body {"token": "jsonsecret", "password": "jsonpass", "title": "Dune"}`,
		"config token=kvsecret password: colonpass api_key=keysecret",
		"at /home/samuel/projects/agentic/Main.kt:10 and /Users/samuel/dev/Main.kt:11",
		`C:\Users\samuel\dev\Main.kt:12`,
		"file /storage/emulated/0/Download/private-notes.txt",
		"contact samuel.example+tag@example.co.uk about it",
		"jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.signaturepart",
		"bare " + secretToken,
		"\tat com.agentic.inventory.MainActivity.onCreate(MainActivity.kt:42)",
	}, "\n")
	body := crashBody(stack)
	body["device_model"] = "Pixel 8 token=devicesecret"
	status, data := do(t, ts, "POST", "/api/v1/crash-reports", testToken, body)
	if status != 201 {
		t.Fatalf("create: %d %s", status, data)
	}
	for _, leaked := range []string{
		secretToken, "hunter2pass", "abc123secret", "jsonsecret",
		"jsonpass", "kvsecret", "colonpass", "keysecret",
		"/home/samuel", "/Users/samuel", `C:\Users\samuel`,
		"private-notes", "samuel.example+tag@example.co.uk",
		"eyJhbGciOiJIUzI1NiJ9", "devicesecret",
	} {
		if strings.Contains(string(data), leaked) {
			t.Fatalf("stored report leaks %q:\n%s", leaked, data)
		}
	}
	// Diagnostics survive scrubbing.
	for _, kept := range []string{
		"MainActivity.kt:42", "192.168.1.10:8471", `Dune`,
		"[redacted]", "[redacted-email]",
	} {
		if !strings.Contains(string(data), kept) {
			t.Fatalf("scrubbed report lost %q:\n%s", kept, data)
		}
	}
	// And what is stored (fetched back) is equally clean.
	var created map[string]any
	mustJSON(t, data, &created)
	status, data = do(t, ts, "GET",
		fmt.Sprintf("/api/v1/crash-reports/%d", int64(created["id"].(float64))),
		testToken, nil)
	if status != 200 || strings.Contains(string(data), secretToken) {
		t.Fatalf("get stored: %d %s", status, data)
	}
}

func TestCrashReportValidationAndCaps(t *testing.T) {
	ts, _ := newTestServer(t)

	// Unknown field: strict JSON, like every endpoint.
	status, data := do(t, ts, "POST", "/api/v1/crash-reports", testToken,
		`{"occurred_at":"`+time.Now().UTC().Format(time.RFC3339)+
			`","stack_trace":"x","borrower":"Ada"}`)
	if status != 400 || !strings.Contains(string(data), "bad_json") {
		t.Fatalf("unknown field: %d %s", status, data)
	}
	// Missing stack trace / bad timestamp / future timestamp.
	for name, mutate := range map[string]func(map[string]any){
		"no stack":      func(b map[string]any) { b["stack_trace"] = "  " },
		"no occurred":   func(b map[string]any) { delete(b, "occurred_at") },
		"bad occurred":  func(b map[string]any) { b["occurred_at"] = "yesterday" },
		"future":        func(b map[string]any) { b["occurred_at"] = time.Now().Add(72 * time.Hour).UTC().Format(time.RFC3339) },
		"ancient":       func(b map[string]any) { b["occurred_at"] = "1999-01-01T00:00:00Z" },
		"long device":   func(b map[string]any) { b["device_model"] = strings.Repeat("x", 201) },
		"bad client id": func(b map[string]any) { b["client_report_id"] = "has space" },
		"long stack": func(b map[string]any) {
			b["stack_trace"] = strings.Repeat("x", maxStackTraceRunes+1)
		},
	} {
		body := crashBody("boom")
		mutate(body)
		status, data = do(t, ts, "POST", "/api/v1/crash-reports", testToken, body)
		if status != 400 || !strings.Contains(string(data), "validation") {
			t.Fatalf("%s: %d %s", name, status, data)
		}
	}
	// Body over the 128 KiB cap is 413, not 400.
	big := crashBody(strings.Repeat("x", maxCrashReportBytes))
	status, data = do(t, ts, "POST", "/api/v1/crash-reports", testToken, big)
	if status != 413 || !strings.Contains(string(data), "too_large") {
		t.Fatalf("oversize: %d %s", status, data)
	}
	// Nothing invalid was stored.
	status, data = do(t, ts, "GET", "/api/v1/crash-reports", testToken, nil)
	if status != 200 || !strings.Contains(string(data), `"total":0`) {
		t.Fatalf("list after invalid posts: %d %s", status, data)
	}
}

func TestCrashReportRetentionPrune(t *testing.T) {
	dir := t.TempDir()
	conn, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	srv := &Server{DB: conn, DataDir: dir, Version: "test", EnvToken: testToken}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	nowT := time.Now().UTC()
	seed := func(clientID string, created time.Time) {
		t.Helper()
		if _, err := conn.Exec(
			`INSERT INTO crash_reports(client_report_id, occurred_at, created_at,
			   app_version, android_version, device_model, exception_type, stack_trace)
			 VALUES(?,?,?,?,?,?,?,?)`,
			clientID, created.Format(time.RFC3339), created.Format(time.RFC3339),
			"0.1.0", "15", "Pixel 8", "E", "boom"); err != nil {
			t.Fatal(err)
		}
	}
	// One report past the 90-day retention, plus more fresh
	// reports than the keep cap. Seeded directly: posting this
	// many through the API would (correctly) trip the upload
	// rate limit.
	seed("expired", nowT.Add(-crashReportRetention-time.Hour))
	for i := 0; i < maxCrashReportsKept+5; i++ {
		seed(fmt.Sprintf("fresh-%d", i), nowT.Add(-time.Duration(i)*time.Minute))
	}

	// Listing prunes opportunistically.
	status, data := do(t, ts, "GET", "/api/v1/crash-reports?limit=1", testToken, nil)
	if status != 200 {
		t.Fatalf("list: %d %s", status, data)
	}
	var list struct {
		Total int `json:"total"`
	}
	mustJSON(t, data, &list)
	if list.Total != maxCrashReportsKept {
		t.Fatalf("total after prune=%d, want %d", list.Total, maxCrashReportsKept)
	}
	var expired, oldestKept, newest int
	if err := conn.QueryRow(
		`SELECT COUNT(*) FROM crash_reports WHERE client_report_id='expired'`).
		Scan(&expired); err != nil || expired != 0 {
		t.Fatalf("expired report kept: %d err=%v", expired, err)
	}
	// The five oldest fresh reports are the ones dropped by the cap.
	if err := conn.QueryRow(
		`SELECT COUNT(*) FROM crash_reports WHERE client_report_id IN
		   ('fresh-500','fresh-501','fresh-502','fresh-503','fresh-504')`).
		Scan(&oldestKept); err != nil || oldestKept != 0 {
		t.Fatalf("over-cap oldest kept: %d err=%v", oldestKept, err)
	}
	if err := conn.QueryRow(
		`SELECT COUNT(*) FROM crash_reports WHERE client_report_id='fresh-0'`).
		Scan(&newest); err != nil || newest != 1 {
		t.Fatalf("newest dropped: %d err=%v", newest, err)
	}

	// Pruning again is a no-op, and a report exactly at the
	// retention boundary survives (cutoff is strictly older-than).
	seed("boundary", nowT.Add(-crashReportRetention))
	if err := pruneCrashReports(context.Background(), conn, nowT); err != nil {
		t.Fatal(err)
	}
	var boundary int
	if err := conn.QueryRow(
		`SELECT COUNT(*) FROM crash_reports WHERE client_report_id='boundary'`).
		Scan(&boundary); err != nil {
		t.Fatal(err)
	}
	// Boundary row is older than every fresh row, so the count cap
	// (already full) drops it even though age alone would keep it.
	if boundary != 0 {
		t.Fatal("boundary row survived a full cap")
	}
}

func TestCrashUploadLimiter(t *testing.T) {
	limiter := &crashUploadLimiter{}
	nowT := time.Now()
	for i := 0; i < crashUploadLimit; i++ {
		if ok, _ := limiter.allow("192.168.1.5", nowT); !ok {
			t.Fatalf("upload %d refused within limit", i)
		}
	}
	ok, retry := limiter.allow("192.168.1.5", nowT)
	if ok || retry <= 0 || retry > crashUploadWindow {
		t.Fatalf("over limit: ok=%v retry=%v", ok, retry)
	}
	// Another address is unaffected, and the window slides.
	if ok, _ := limiter.allow("192.168.1.6", nowT); !ok {
		t.Fatal("other IP refused")
	}
	if ok, _ := limiter.allow("192.168.1.5", nowT.Add(crashUploadWindow+time.Second)); !ok {
		t.Fatal("still refused after window")
	}
}

func TestScrubCrashTextKeepsOrdinaryTraces(t *testing.T) {
	trace := "java.lang.NullPointerException: item 42 was null\n" +
		"\tat com.agentic.inventory.data.repository.InventoryRepository.sync(InventoryRepository.kt:123)\n" +
		"Caused by: java.io.IOException: timeout after 10000ms"
	if got := scrubCrashText(trace); got != trace {
		t.Fatalf("ordinary trace altered:\n%s", got)
	}
}

// CamelCase/compound keys (authToken, userPassword) and multiword
// passphrase values must not slip past the scrubber just because
// they lack underscores or contain spaces.
func TestScrubCrashTextCamelCaseAndMultiword(t *testing.T) {
	in := strings.Join([]string{
		`authToken=camelone userPassword=cameltwo apiKey=camelthree`,
		`{"authToken": "jsonone", "userPassword": "correct horse battery", "title": "Dune"}`,
		`password: correct horse battery staple`,
		`user password: another secret phrase api_key=nextfield title=Dune`,
		`auth token=spacedkey myDbPassword=dbpass clientSecret=shhh sessionId=sess1`,
		`password: correct horse api-key=kebabsecret`,
		`password: correct horse title=Dune`,
	}, "\n")
	got := scrubCrashText(in)
	for _, leaked := range []string{
		"camelone", "cameltwo", "camelthree", "jsonone",
		"correct", "horse", "battery", "staple", "another",
		"phrase", "nextfield", "spacedkey", "dbpass", "shhh", "sess1", "kebabsecret",
	} {
		if strings.Contains(got, leaked) {
			t.Fatalf("scrubbed text leaks %q:\n%s", leaked, got)
		}
	}
	// Neighbouring non-secret fields survive, including after a
	// multiword passphrase.
	if !strings.Contains(got, "Dune") {
		t.Fatalf("scrubbed text lost neighbouring field:\n%s", got)
	}
	// Lookalike ordinary fields are not secrets.
	ordinary := "tokenizer=enabled passwords=3 secretary=Ada monkey=banana author=Ada"
	if got := scrubCrashText(ordinary); got != ordinary {
		t.Fatalf("ordinary fields altered: %q", got)
	}
}

// Invalid uploads and replays store nothing new, so they are
// refunded: neither may exhaust the upload quota.
func TestCrashUploadLimiterRefundInvalidAndReplay(t *testing.T) {
	ts, _ := newTestServer(t)
	// More invalid uploads than the hourly limit, then a valid
	// one must still be accepted.
	for i := 0; i < crashUploadLimit+5; i++ {
		body := crashBody("")
		body["client_report_id"] = fmt.Sprintf("invalid-%d", i)
		if status, data := do(t, ts, "POST", "/api/v1/crash-reports", testToken, body); status != 400 {
			t.Fatalf("invalid upload %d: %d %s", i, status, data)
		}
	}
	body := crashBody("boom")
	if status, data := do(t, ts, "POST", "/api/v1/crash-reports", testToken, body); status != 201 {
		t.Fatalf("valid upload after invalid ones: %d %s", status, data)
	}
	// Replays of that report likewise do not count.
	for i := 0; i < crashUploadLimit+5; i++ {
		if status, data := do(t, ts, "POST", "/api/v1/crash-reports", testToken, body); status != 200 {
			t.Fatalf("replay %d: %d %s", i, status, data)
		}
	}
	body["client_report_id"] = "another-report-id-1234"
	if status, data := do(t, ts, "POST", "/api/v1/crash-reports", testToken, body); status != 201 {
		t.Fatalf("new upload after replays: %d %s", status, data)
	}
}

// A report past retention is pruned on GET by id, not only on
// create/list.
func TestCrashReportGetPrunesExpired(t *testing.T) {
	dir := t.TempDir()
	conn, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	srv := &Server{DB: conn, DataDir: dir, Version: "test", EnvToken: testToken}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	expired := time.Now().UTC().Add(-crashReportRetention - time.Hour)
	res, err := conn.Exec(
		`INSERT INTO crash_reports(client_report_id, occurred_at, created_at,
		   app_version, android_version, device_model, exception_type, stack_trace)
		 VALUES(?,?,?,?,?,?,?,?)`,
		"expired-get", expired.Format(time.RFC3339), expired.Format(time.RFC3339),
		"0.1.0", "15", "Pixel 8", "E", "boom")
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	status, data := do(t, ts, "GET", fmt.Sprintf("/api/v1/crash-reports/%d", id), testToken, nil)
	if status != 404 {
		t.Fatalf("get expired report: %d %s, want 404 after prune", status, data)
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM crash_reports`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("expired report still stored: n=%d err=%v", n, err)
	}
}

func TestScrubCrashSteamKey(t *testing.T) {
	in := "GET https://api.steampowered.com/?key=0123456789abcdef0123456789abcdef&steamid=76561198000000000 monkey=banana"
	out := scrubCrashText(in)
	if strings.Contains(out, "0123456789abcdef") || strings.Contains(out, "76561198000000000") {
		t.Fatalf("steam key/id survived scrubbing: %s", out)
	}
	if !strings.Contains(out, "monkey=banana") {
		t.Fatalf("monkey= over-redacted: %s", out)
	}
}

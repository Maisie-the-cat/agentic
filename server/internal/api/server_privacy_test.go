// SPDX-License-Identifier: GPL-3.0-only
package api

import (
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Maisie-the-cat/agentic/server/internal/db"
)

// Chunk C: server privacy. Location-delete counts, crash-report
// replay and backup-status errors must not leak other members'
// private data or filesystem paths.

func TestLocationDeleteCountsHiddenFromMembers(t *testing.T) {
	ts, _ := newTestServer(t)
	_, ada := createHouseholdUser(t, ts, "Ada", "member")
	_, bob := createHouseholdUser(t, ts, "Bob", "member")
	status, data := do(t, ts, "POST", "/api/v1/locations", testToken,
		map[string]any{"name": "Shared shelf"})
	if status != 201 {
		t.Fatalf("create location: %d %s", status, data)
	}
	var loc struct {
		ID int64 `json:"id"`
	}
	mustJSON(t, data, &loc)
	// Ada's private item in the shared location.
	status, data = do(t, ts, "POST", "/api/v1/items", ada, map[string]any{
		"title": "Ada secret", "location_id": loc.ID, "visibility": "private"})
	if status != 201 {
		t.Fatalf("ada private item: %d %s", status, data)
	}
	path := "/api/v1/locations/" + strconv.FormatInt(loc.ID, 10)
	status, data = do(t, ts, "DELETE", path, bob, nil)
	if status != 409 || strings.Contains(string(data), "1 item") {
		t.Fatalf("bob delete must 409 without counts: %d %s", status, data)
	}
	status, data = do(t, ts, "DELETE", path, testToken, nil)
	if status != 409 || !strings.Contains(string(data), "1 item") {
		t.Fatalf("admin delete must 409 with counts: %d %s", status, data)
	}
}

func TestCrashReplayScopedToPrincipal(t *testing.T) {
	ts, _ := newTestServer(t)
	_, ada := createHouseholdUser(t, ts, "Ada", "member")
	_, bob := createHouseholdUser(t, ts, "Bob", "member")
	body := crashBody("ada boom")
	status, data := do(t, ts, "POST", "/api/v1/crash-reports", ada, body)
	if status != 201 {
		t.Fatalf("ada create: %d %s", status, data)
	}
	var adaReport map[string]any
	mustJSON(t, data, &adaReport)
	// Same principal replay returns the original.
	status, data = do(t, ts, "POST", "/api/v1/crash-reports", ada, body)
	if status != 200 || !strings.Contains(string(data), "ada boom") {
		t.Fatalf("ada replay: %d %s", status, data)
	}
	// Another principal with the same client id gets their own
	// report, never Ada's.
	bobBody := crashBody("bob boom")
	status, data = do(t, ts, "POST", "/api/v1/crash-reports", bob, bobBody)
	if status != 201 || !strings.Contains(string(data), "bob boom") ||
		strings.Contains(string(data), "ada boom") {
		t.Fatalf("bob same-id upload must be his own: %d %s", status, data)
	}
	var bobReport map[string]any
	mustJSON(t, data, &bobReport)
	if bobReport["id"] == adaReport["id"] {
		t.Fatalf("bob report id equals ada's: %v", bobReport["id"])
	}
	// Short guessable ids are rejected.
	short := crashBody("boom")
	short["client_report_id"] = "abc123"
	if status, data := do(t, ts, "POST", "/api/v1/crash-reports", ada, short); status != 400 {
		t.Fatalf("short client_report_id: %d %s, want 400", status, data)
	}
}

func TestBackupStatusErrorsAdminOnly(t *testing.T) {
	dir := t.TempDir()
	conn, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	for k, v := range map[string]string{
		"last_backup_path":        "/home/samuel/backups/x.db",
		"last_backup_error":       "open /home/samuel/backups/x.db: denied",
		"last_restore_test_error": "read /home/samuel/backups/y.db: denied",
	} {
		if err := db.SetSetting(conn, k, v); err != nil {
			t.Fatal(err)
		}
	}
	s := &Server{DB: conn, DataDir: dir, Version: "test", EnvToken: testToken}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	_, bob := createHouseholdUser(t, ts, "Bob", "member")
	status, data := do(t, ts, "GET", "/api/v1/backup-status", bob, nil)
	if status != 200 || strings.Contains(string(data), "/home/samuel") {
		t.Fatalf("member backup-status leaks paths: %d %s", status, data)
	}
	status, data = do(t, ts, "GET", "/api/v1/backup-status", testToken, nil)
	if status != 200 || !strings.Contains(string(data), "/home/samuel/backups/x.db") {
		t.Fatalf("admin backup-status missing path/error: %d %s", status, data)
	}
}

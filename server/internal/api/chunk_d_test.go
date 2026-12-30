package api

import (
	"strconv"
	"strings"
	"testing"
)

// Chunk D: re-saving an item with unchanged tags/visibility must not
// churn the sync log (previously delete+reinsert per tag plus a
// visibility upsert and tag upserts, each firing a sync trigger).
func TestSyncChurnUnchangedTagsVisibility(t *testing.T) {
	ts, _ := newTestServer(t)
	item := createItem(t, ts, map[string]any{
		"title": "Dune", "tags": []string{"sci-fi", "classic"}, "visibility": "shared",
	})
	id := int64(item["id"].(float64))
	_, data := do(t, ts, "GET", "/api/v1/sync", testToken, nil)
	var snap struct {
		NextCursor string `json:"next_cursor"`
	}
	mustJSON(t, data, &snap)
	status, data := do(t, ts, "PUT", "/api/v1/items/"+strconv.FormatInt(id, 10), testToken,
		map[string]any{"title": "Dune", "tags": []string{"sci-fi", "classic"}, "visibility": "shared"})
	if status != 200 {
		t.Fatalf("put: %d %s", status, data)
	}
	_, data = do(t, ts, "GET", "/api/v1/sync?since="+snap.NextCursor, testToken, nil)
	var delta struct {
		Changes []struct {
			Entity string `json:"entity"`
		} `json:"changes"`
	}
	mustJSON(t, data, &delta)
	// A fully identical re-save is a no-op: no item update, no
	// tag churn, no sync changes at all (chunk M).
	if len(delta.Changes) != 0 {
		t.Fatalf("sync churn: %d changes (%s), want 0", len(delta.Changes), data)
	}
}

// Chunk D: deleting a household user touches their items so ETags move.
func TestHouseholdDeleteMovesItemETag(t *testing.T) {
	ts, _ := newTestServer(t)
	adaID, ada := createHouseholdUser(t, ts, "Ada", "member")
	status, data := do(t, ts, "POST", "/api/v1/items", ada,
		map[string]any{"title": "Ada diary", "visibility": "private"})
	if status != 201 {
		t.Fatalf("create: %d %s", status, data)
	}
	var item struct {
		ID        int64  `json:"id"`
		UpdatedAt string `json:"updated_at"`
	}
	mustJSON(t, data, &item)
	status, data = do(t, ts, "DELETE", "/api/v1/household/users/"+strconv.FormatInt(adaID, 10), testToken, nil)
	if status != 204 {
		t.Fatalf("delete user: %d %s", status, data)
	}
	status, data = do(t, ts, "GET", "/api/v1/items/"+strconv.FormatInt(item.ID, 10), testToken, nil)
	if status != 200 {
		t.Fatalf("get after delete: %d %s", status, data)
	}
	var after struct {
		UpdatedAt string `json:"updated_at"`
		OwnerID   *int64 `json:"owner_id"`
	}
	mustJSON(t, data, &after)
	if after.UpdatedAt == item.UpdatedAt {
		t.Fatalf("updated_at/ETag did not move on household deletion: %s", after.UpdatedAt)
	}
	if after.OwnerID != nil {
		t.Fatalf("owner not cleared: %v", after.OwnerID)
	}
	if !strings.Contains(string(data), `"visibility":"private"`) {
		t.Fatalf("private item became shared on user deletion: %s", data)
	}
}

// SPDX-License-Identifier: GPL-3.0-only
package api

import (
	"strconv"
	"strings"
	"testing"
)

// Chunk H: household PUT omission must not un-revoke/promote,
// private-only tags/categories must not leak, and a member saving
// a location with a redacted parent must not clear that parent.

func TestHouseholdPutOmissionKeepsRevokedAndRole(t *testing.T) {
	ts, _ := newTestServer(t)
	id, token := createHouseholdUser(t, ts, "Reader", "readonly")
	path := "/api/v1/household/users/" + strconv.FormatInt(id, 10)
	status, data := do(t, ts, "PUT", path, testToken, map[string]any{
		"name": "Reader", "role": "readonly", "revoked": true})
	if status != 200 {
		t.Fatalf("revoke: %d %s", status, data)
	}
	if status, _ := do(t, ts, "GET", "/api/v1/me", token, nil); status != 401 {
		t.Fatalf("revoked token: %d, want 401", status)
	}
	// Rename only: revoked and role omitted.
	status, data = do(t, ts, "PUT", path, testToken, map[string]any{"name": "Reader Two"})
	if status != 200 || !strings.Contains(string(data), `"role":"readonly"`) ||
		!strings.Contains(string(data), `"revoked_at":"20`) {
		t.Fatalf("omission PUT changed role/revoked: %d %s", status, data)
	}
	if status, _ := do(t, ts, "GET", "/api/v1/me", token, nil); status != 401 {
		t.Fatalf("token resurrected by omission PUT: %d", status)
	}
	// Explicit un-revoke still works, role still readonly.
	status, data = do(t, ts, "PUT", path, testToken, map[string]any{"revoked": false})
	if status != 200 || !strings.Contains(string(data), `"role":"readonly"`) {
		t.Fatalf("explicit un-revoke: %d %s", status, data)
	}
	if status, _ := do(t, ts, "GET", "/api/v1/me", token, nil); status != 200 {
		t.Fatalf("explicitly un-revoked token: %d", status)
	}
}

func TestPrivateOnlyTagAndCategoryHidden(t *testing.T) {
	ts, _ := newTestServer(t)
	_, ada := createHouseholdUser(t, ts, "Ada", "member")
	_, bob := createHouseholdUser(t, ts, "Bob", "member")
	status, data := do(t, ts, "POST", "/api/v1/categories", ada,
		map[string]any{"name": "Ada Secret Cat"})
	if status != 201 {
		t.Fatalf("category: %d %s", status, data)
	}
	var cat struct {
		ID int64 `json:"id"`
	}
	mustJSON(t, data, &cat)
	status, data = do(t, ts, "POST", "/api/v1/items", ada, map[string]any{
		"title": "Ada secret", "category_id": cat.ID, "visibility": "private",
		"tags": []string{"ada-secret-tag"}})
	if status != 201 {
		t.Fatalf("ada private item: %d %s", status, data)
	}
	for _, tc := range []struct{ path, want string }{
		{"/api/v1/categories", "Ada Secret Cat"},
		{"/api/v1/tags", "ada-secret-tag"},
		{"/api/v1/sync", "Ada Secret Cat"},
	} {
		path := tc.path
		status, data = do(t, ts, "GET", path, bob, nil)
		if status != 200 || strings.Contains(string(data), "Ada Secret Cat") ||
			strings.Contains(string(data), "ada-secret-tag") {
			t.Fatalf("bob %s leaks private taxonomy: %d %s", path, status, data)
		}
		status, data = do(t, ts, "GET", path, ada, nil)
		if status != 200 || !strings.Contains(string(data), tc.want) {
			t.Fatalf("ada %s missing own taxonomy: %d %s", path, status, data)
		}
	}
}

func TestMemberPutPreservesRedactedParent(t *testing.T) {
	ts, _ := newTestServer(t)
	_, ada := createHouseholdUser(t, ts, "Ada", "member")
	_, bob := createHouseholdUser(t, ts, "Bob", "member")
	status, data := do(t, ts, "POST", "/api/v1/locations", ada, map[string]any{
		"name": "Ada private parent", "visibility": "private"})
	if status != 201 {
		t.Fatalf("parent: %d %s", status, data)
	}
	var parent struct {
		ID int64 `json:"id"`
	}
	mustJSON(t, data, &parent)
	status, data = do(t, ts, "POST", "/api/v1/locations", testToken, map[string]any{
		"name": "Shared child", "parent_id": parent.ID})
	if status != 201 {
		t.Fatalf("child: %d %s", status, data)
	}
	var child struct {
		ID int64 `json:"id"`
	}
	mustJSON(t, data, &child)
	path := "/api/v1/locations/" + strconv.FormatInt(child.ID, 10)
	// Bob sees parent_id redacted to null and saves it back.
	status, data = do(t, ts, "PUT", path, bob, map[string]any{
		"name": "Shared child renamed", "parent_id": nil, "notes": ""})
	if status != 200 || strings.Contains(string(data), strconv.FormatInt(parent.ID, 10)) {
		t.Fatalf("bob PUT: %d %s", status, data)
	}
	status, data = do(t, ts, "GET", "/api/v1/locations", testToken, nil)
	if status != 200 || !strings.Contains(string(data),
		`"parent_id":`+strconv.FormatInt(parent.ID, 10)) {
		t.Fatalf("admin list lost preserved parent: %d %s", status, data)
	}
}

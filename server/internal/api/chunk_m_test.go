package api

import (
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Maisie-the-cat/agentic/server/internal/db"
	"github.com/Maisie-the-cat/agentic/server/internal/models"
)

// Chunk M: a second VP8X chunk must not bypass the dimension guard.
func TestWebPSecondVP8XRejected(t *testing.T) {
	chunk := func(fourCC string, payload []byte) []byte {
		out := []byte(fourCC)
		var sz [4]byte
		binary.LittleEndian.PutUint32(sz[:], uint32(len(payload)))
		out = append(out, sz[:]...)
		out = append(out, payload...)
		if len(payload)%2 == 1 {
			out = append(out, 0)
		}
		return out
	}
	vp8x := func(w, h int) []byte {
		p := make([]byte, 10)
		p[4], p[5], p[6] = byte(w-1), byte((w-1)>>8), byte((w-1)>>16)
		p[7], p[8], p[9] = byte(h-1), byte((h-1)>>8), byte((h-1)>>16)
		return chunk("VP8X", p)
	}
	vp8 := chunk("VP8 ", []byte{0, 0, 0, 0x9d, 0x01, 0x2a, 1, 0, 1, 0})
	build := func(parts ...[]byte) []byte {
		body := []byte("WEBP")
		for _, part := range parts {
			body = append(body, part...)
		}
		out := []byte("RIFF")
		var sz [4]byte
		binary.LittleEndian.PutUint32(sz[:], uint32(len(body)))
		out = append(out, sz[:]...)
		return append(out, body...)
	}
	if _, err := sanitizeWebP(build(vp8x(1, 1), vp8)); err != nil {
		t.Fatalf("valid VP8X+VP8 rejected: %v", err)
	}
	if _, err := sanitizeWebP(build(vp8x(1, 1), vp8, vp8x(16000, 16000))); err == nil {
		t.Fatal("second VP8X with huge canvas accepted")
	}
	if _, err := sanitizeWebP(build(vp8, vp8x(1, 1))); err == nil {
		t.Fatal("misplaced VP8X accepted")
	}
}

func TestFailClosedVisibilityAndETagScope(t *testing.T) {
	member := principal{ID: 7, Role: "member"}
	if canSee(member, "bogus", nil) {
		t.Fatal("unknown visibility must fail closed")
	}
	if !canSee(member, "shared", nil) {
		t.Fatal("shared must be visible")
	}
	adminETag := itemETag(principal{Admin: true}, "2026-01-01T00:00:00Z")
	if got := parseItemIfMatch(member, adminETag); got == "2026-01-01T00:00:00Z" {
		t.Fatal("another principal's ETag parsed as matching")
	}
	if got := parseItemIfMatch(member, itemETag(member, "2026-01-01T00:00:00Z")); got != "2026-01-01T00:00:00Z" {
		t.Fatalf("own ETag parse = %q", got)
	}
}

func TestCrashScrubChunkM(t *testing.T) {
	in := strings.Join([]string{
		"Authorization: Token abc123secret",
		"Proxy-Authorization: Custom xyzsecret",
		"otp=123456 pin: 9876",
		"card 4111 1111 1111 1111 end",
		`path \\fileserver\private-share\notes.txt`,
		`"authorization": "Token jsonsecret"`,
	}, "\n")
	out := scrubCrashText(in)
	for _, leaked := range []string{"abc123secret", "xyzsecret", "123456", "9876",
		"4111", "fileserver", "private-share", "jsonsecret"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("scrub leaked %q in %q", leaked, out)
		}
	}
}

func TestImportDepthAndDates(t *testing.T) {
	empty := func() *ExportDoc {
		return &ExportDoc{Version: 1, Categories: []models.Category{},
			Locations: []models.Location{}, Tags: []models.Tag{},
			Items: []*models.Item{}, Loans: []models.Loan{}, Photos: []models.Photo{}}
	}
	doc := empty()
	for i := int64(1); i <= 150; i++ {
		loc := models.Location{ID: i, Name: fmt.Sprintf("L%d", i)}
		if i > 1 {
			parent := i - 1
			loc.ParentID = &parent
		}
		doc.Locations = append(doc.Locations, loc)
	}
	if msg := validateImport(doc); !strings.Contains(msg, "too deep") {
		t.Fatalf("deep hierarchy: %q", msg)
	}
	doc = empty()
	doc.Items = []*models.Item{{ID: 1, Title: "X",
		CreatedAt: "2026-01-02T00:00:00Z", UpdatedAt: "2026-01-01T00:00:00Z"}}
	if msg := validateImport(doc); !strings.Contains(msg, "before created_at") {
		t.Fatalf("updated<created: %q", msg)
	}
	doc = empty()
	doc.Items = []*models.Item{{ID: 1, Title: "X",
		CreatedAt: "2999-01-01T00:00:00Z", UpdatedAt: "2999-01-01T00:00:00Z"}}
	if msg := validateImport(doc); !strings.Contains(msg, "future") {
		t.Fatalf("future created_at: %q", msg)
	}
	// Offset timestamps normalise to UTC.
	doc = empty()
	doc.Items = []*models.Item{{ID: 1, Title: "X",
		CreatedAt: "2026-01-01T05:00:00+05:00", UpdatedAt: "2026-01-01T05:00:00+05:00"}}
	if msg := validateImport(doc); msg != "" {
		t.Fatalf("offset import: %q", msg)
	}
	if doc.Items[0].CreatedAt != "2026-01-01T00:00:00Z" {
		t.Fatalf("not normalised: %q", doc.Items[0].CreatedAt)
	}
}

func TestItemETagPrincipalScoped(t *testing.T) {
	ts, _ := newTestServer(t)
	_, member := createHouseholdUser(t, ts, "Mia", "member")
	item := createItem(t, ts, map[string]any{"title": "Shared"})
	id := int64(item["id"].(float64))
	path := "/api/v1/items/" + strconv.FormatInt(id, 10)
	_, hdr, _ := doHeaders(t, ts, "GET", path, authHeaders(), nil)
	adminETag := hdr.Get("ETag")
	if adminETag == "" {
		t.Fatal("missing ETag")
	}
	h := map[string]string{"Authorization": "Bearer " + member, "If-None-Match": adminETag}
	status, hdr, _ := doHeaders(t, ts, "GET", path, h, nil)
	if status != 200 {
		t.Fatalf("member with admin ETag: %d, want 200", status)
	}
	if hdr.Get("ETag") == adminETag {
		t.Fatal("member ETag equals admin ETag")
	}
	h["If-None-Match"] = "*"
	status, _, _ = doHeaders(t, ts, "GET", path, h, nil)
	if status != 200 {
		t.Fatalf("If-None-Match *: %d, want 200", status)
	}
}

func TestCategoryIconChangeDoesNotTouchItems(t *testing.T) {
	ts, _ := newTestServer(t)
	item := createItem(t, ts, map[string]any{"title": "Book", "category_id": 1})
	id := int64(item["id"].(float64))
	before := item["updated_at"].(string)
	status, data := do(t, ts, "PUT", "/api/v1/categories/1", testToken,
		map[string]any{"name": "Books", "icon": "new-icon", "color": "#4e79a7"})
	if status != 200 {
		t.Fatalf("category put: %d %s", status, data)
	}
	_, data = do(t, ts, "GET", "/api/v1/items/"+strconv.FormatInt(id, 10), testToken, nil)
	var after map[string]any
	mustJSON(t, data, &after)
	if after["updated_at"] != before {
		t.Fatalf("icon-only change touched item: %v -> %v", before, after["updated_at"])
	}
}

func TestPhotoStorageQuota(t *testing.T) {
	dir := t.TempDir()
	conn, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	s := &Server{DB: conn, DataDir: dir, Version: "test", EnvToken: testToken,
		MaxPhotoTotalBytes: int64(len(testPNG))}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	item := createItem(t, ts, map[string]any{"title": "Quota"})
	id := int64(item["id"].(float64))
	if status, data := uploadPhotoBytes(t, ts, id, "a.png", testPNG); status != 201 {
		t.Fatalf("first upload: %d %s", status, data)
	}
	if status, data := uploadPhotoBytes(t, ts, id, "b.png", testPNG); status != http.StatusInsufficientStorage {
		t.Fatalf("over-quota upload: %d %s, want 507", status, data)
	}
}

func TestWebLoginHostSpoof(t *testing.T) {
	r, _ := http.NewRequest("POST", "http://localhost/ui/login", nil)
	r.RemoteAddr = "192.168.1.5:1234"
	r.Host = "localhost"
	if webLoginAllowed(r) {
		t.Fatal("LAN peer with Host: localhost must not be allowed")
	}
	r.RemoteAddr = "127.0.0.1:1234"
	if !webLoginAllowed(r) {
		t.Fatal("loopback peer should be allowed")
	}
}

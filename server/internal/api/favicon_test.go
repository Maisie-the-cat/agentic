package api

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"
)

// The favicon routes must work without a token or web session
// (browsers ask before login) and serve the embedded icon bytes.
func TestFaviconRoutesArePublic(t *testing.T) {
	ts, _ := newTestServer(t)
	for _, tc := range []struct {
		path        string
		contentType string
		magic       []byte
	}{
		{"/favicon.ico", "image/x-icon", []byte{0, 0, 1, 0}},
		{"/favicon.png", "image/png", []byte("\x89PNG\r\n\x1a\n")},
		{"/apple-touch-icon.png", "image/png", []byte("\x89PNG\r\n\x1a\n")},
	} {
		resp, err := http.Get(ts.URL + tc.path)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.path, err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatalf("GET %s read: %v", tc.path, err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status %d, want 200 (body %q)",
				tc.path, resp.StatusCode, body)
		}
		if ct := resp.Header.Get("Content-Type"); ct != tc.contentType {
			t.Errorf("GET %s: Content-Type %q, want %q",
				tc.path, ct, tc.contentType)
		}
		if !bytes.HasPrefix(body, tc.magic) {
			t.Errorf("GET %s: body does not start with %q magic",
				tc.path, tc.contentType)
		}
		if len(body) < 100 {
			t.Errorf("GET %s: body only %d bytes, icon missing?",
				tc.path, len(body))
		}
	}

	// Wrong method on an icon path is a 405, not a 404/401.
	resp, err := http.Post(ts.URL+"/favicon.ico", "text/plain", nil)
	if err != nil {
		t.Fatalf("POST /favicon.ico: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST /favicon.ico: status %d, want 405", resp.StatusCode)
	}
}

// The web UI head must reference the icon so browsers pick it up
// on the login page too.
func TestWebHeadReferencesFavicon(t *testing.T) {
	ts, _ := newTestServer(t)
	resp, err := http.Get(ts.URL + "/ui/login")
	if err != nil {
		t.Fatalf("GET /ui/login: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read login page: %v", err)
	}
	for _, want := range []string{
		`rel="icon" href="/favicon.ico"`,
		`rel="apple-touch-icon" href="/apple-touch-icon.png"`,
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("login page missing %s", want)
		}
	}
}

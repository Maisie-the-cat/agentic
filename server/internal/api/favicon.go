package api

import (
	_ "embed"
	"net/http"
	"strconv"
)

// App icon for the web UI, generated from the master artwork in
// assets/icon/ by tools/generate-icons.py and embedded so the
// single server binary serves it with no extra files. These routes
// are public (exempt from bearer auth in middleware): browsers
// request them before/without a session, and the icon is not
// sensitive.

//go:embed assets/favicon.ico
var faviconICO []byte

//go:embed assets/favicon-32.png
var faviconPNG []byte

//go:embed assets/apple-touch-icon.png
var appleTouchIconPNG []byte

func serveIcon(w http.ResponseWriter, contentType string, body []byte) {
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Length", strconv.Itoa(len(body)))
	// Overrides the middleware no-store: the icon changes rarely
	// and a day of staleness after an update is harmless.
	h.Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (s *Server) favicon(w http.ResponseWriter, r *http.Request) {
	serveIcon(w, "image/x-icon", faviconICO)
}

func (s *Server) faviconPNGHandler(w http.ResponseWriter, r *http.Request) {
	serveIcon(w, "image/png", faviconPNG)
}

func (s *Server) appleTouchIcon(w http.ResponseWriter, r *http.Request) {
	serveIcon(w, "image/png", appleTouchIconPNG)
}

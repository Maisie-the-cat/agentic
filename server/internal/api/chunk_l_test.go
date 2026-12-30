package api

import (
	"net/http"
	"testing"
)

func TestWebLoginAllowedProxy(t *testing.T) {
	mk := func(remote, proto string) *http.Request {
		r, _ := http.NewRequest("POST", "http://example.com/ui/login", nil)
		r.RemoteAddr = remote
		if proto != "" {
			r.Header.Set("X-Forwarded-Proto", proto)
		}
		return r
	}
	if !webLoginAllowed(mk("127.0.0.1:1234", "https")) {
		t.Fatal("loopback TLS proxy should be allowed")
	}
	if webLoginAllowed(mk("192.168.1.5:1234", "https")) {
		t.Fatal("LAN client must not spoof X-Forwarded-Proto")
	}
	if webLoginAllowed(mk("127.0.0.1:1234", "http")) {
		t.Fatal("loopback proxy reporting http must not allow login for public host")
	}
}

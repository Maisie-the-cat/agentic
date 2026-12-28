package config

import (
	"net"
	"testing"
)

func TestFromEnvOverrides(t *testing.T) {
	t.Setenv("AGENTIC_ADDR", "0.0.0.0:9000")
	t.Setenv("AGENTIC_DATA_DIR", "/tmp/agentic-data")
	t.Setenv("AGENTIC_TOKEN", "  abc  ")
	cfg := FromEnv()
	if cfg.Addr != "0.0.0.0:9000" || cfg.DataDir != "/tmp/agentic-data" || cfg.TokenEnv != "abc" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if !cfg.TokenEnvWeak() {
		t.Fatal("short token should be flagged weak")
	}
}

func TestLoopbackAndValidation(t *testing.T) {
	for ip, want := range map[string]bool{
		"127.0.0.1":   true,
		"127.0.0.2":   true, // a hostname may resolve here
		"::1":         true,
		"0.0.0.0":     false, // wildcard includes the LAN
		"::":          false,
		"192.168.1.5": false,
	} {
		addr := &net.TCPAddr{IP: net.ParseIP(ip), Port: 8471}
		if got := IsLoopbackAddr(addr); got != want {
			t.Fatalf("IsLoopbackAddr(%s) = %v, want %v", ip, got, want)
		}
	}
	if IsLoopbackAddr(nil) {
		t.Fatal("nil bound address must not count as loopback")
	}
	if err := (Config{Addr: "not-an-addr"}).ValidateAddr(); err == nil {
		t.Fatal("invalid addr should fail validation")
	}
	if err := (Config{DataDir: " "}).ValidateDataDir(); err == nil {
		t.Fatal("blank data dir should fail validation")
	}
	if (Config{TokenEnv: "0123456789abcdef"}).TokenEnvWeak() {
		t.Fatal("16-char token should not be flagged weak")
	}
}

func TestParseTrustedProxies(t *testing.T) {
	prefixes, err := ParseTrustedProxies("127.0.0.1, 10.0.0.0/8, ::1")
	if err != nil || len(prefixes) != 3 {
		t.Fatalf("parse: %v %v", prefixes, err)
	}
	if got, err := ParseTrustedProxies(""); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
	if _, err := ParseTrustedProxies("not-an-ip"); err == nil {
		t.Fatal("invalid proxy should error")
	}
	if _, err := ParseTrustedProxies("10.0.0.0/99"); err == nil {
		t.Fatal("invalid CIDR should error")
	}
}

func TestMDNSEnabledTriState(t *testing.T) {
	// Auto is decided from the bound listener address, so a
	// hostname that resolved to loopback never advertises even
	// though its configured string did not look like loopback.
	cases := []struct {
		boundIP string // "" means no listener yet
		mdns    string
		want    bool
		wantErr bool
	}{
		{"127.0.0.1", "", false, false},  // loopback default never advertises
		{"127.0.0.2", "", false, false},  // hostname resolved to loopback
		{"::1", "", false, false},        // IPv6 loopback
		{"0.0.0.0", "", true, false},     // wildcard includes the LAN
		{"192.168.1.5", "", true, false}, // specific LAN bind
		{"", "", false, false},           // unbound: auto stays off
		{"127.0.0.1", "true", true, false},
		{"0.0.0.0", "false", false, false},
		{"0.0.0.0", "off", false, false},
		{"0.0.0.0", "maybe", false, true},
		{"", "maybe", false, true}, // setting validates before binding
	}
	for _, c := range cases {
		var bound net.Addr
		if c.boundIP != "" {
			bound = &net.TCPAddr{IP: net.ParseIP(c.boundIP), Port: 8471}
		}
		got, err := (Config{MDNS: c.mdns}).MDNSEnabled(bound)
		if c.wantErr != (err != nil) || (!c.wantErr && got != c.want) {
			t.Fatalf("MDNSEnabled(bound=%q mdns=%q) = %v, %v; want %v err=%v",
				c.boundIP, c.mdns, got, err, c.want, c.wantErr)
		}
	}
	t.Setenv("AGENTIC_MDNS", "false")
	t.Setenv("AGENTIC_MDNS_NAME", "Library server")
	cfg := FromEnv()
	if cfg.MDNS != "false" || cfg.MDNSName != "Library server" {
		t.Fatalf("env mdns config = %+v", cfg)
	}
}

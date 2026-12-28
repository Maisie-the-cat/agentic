package config

import "testing"

func TestFromEnvOverrides(t *testing.T) {
	t.Setenv("AGENTIC_ADDR", "0.0.0.0:9000")
	t.Setenv("AGENTIC_DATA_DIR", "/tmp/agentic-data")
	t.Setenv("AGENTIC_TOKEN", "  abc  ")
	cfg := FromEnv()
	if cfg.Addr != "0.0.0.0:9000" || cfg.DataDir != "/tmp/agentic-data" || cfg.TokenEnv != "abc" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if cfg.AddrIsLoopback() {
		t.Fatal("0.0.0.0 must not count as loopback")
	}
	if !cfg.TokenEnvWeak() {
		t.Fatal("short token should be flagged weak")
	}
}

func TestLoopbackAndValidation(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:8471":   true,
		"localhost:8471":   true,
		"[::1]:8471":       true,
		"0.0.0.0:8471":     false,
		":8471":            false,
		"192.168.1.5:8471": false,
	} {
		if got := (Config{Addr: addr}).AddrIsLoopback(); got != want {
			t.Fatalf("AddrIsLoopback(%q) = %v, want %v", addr, got, want)
		}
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
	cases := []struct {
		addr, mdns string
		want       bool
		wantErr    bool
	}{
		{"127.0.0.1:8471", "", false, false},  // loopback default never advertises
		{"0.0.0.0:8471", "", true, false},     // LAN bind advertises
		{"192.168.1.5:8471", "", true, false}, // specific LAN bind
		{"127.0.0.1:8471", "true", true, false},
		{"0.0.0.0:8471", "false", false, false},
		{"0.0.0.0:8471", "off", false, false},
		{"0.0.0.0:8471", "maybe", false, true},
	}
	for _, c := range cases {
		got, err := (Config{Addr: c.addr, MDNS: c.mdns}).MDNSEnabled()
		if c.wantErr != (err != nil) || (!c.wantErr && got != c.want) {
			t.Fatalf("MDNSEnabled(addr=%q mdns=%q) = %v, %v; want %v err=%v",
				c.addr, c.mdns, got, err, c.want, c.wantErr)
		}
	}
	t.Setenv("AGENTIC_MDNS", "false")
	t.Setenv("AGENTIC_MDNS_NAME", "Library server")
	cfg := FromEnv()
	if cfg.MDNS != "false" || cfg.MDNSName != "Library server" {
		t.Fatalf("env mdns config = %+v", cfg)
	}
}

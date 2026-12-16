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

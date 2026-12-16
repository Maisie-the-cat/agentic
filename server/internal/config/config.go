// Package config resolves runtime configuration.
package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// DefaultAddr binds loopback only; LAN access is an explicit opt-in
// via --addr 0.0.0.0:8471.
const DefaultAddr = "127.0.0.1:8471"

type Config struct {
	Addr     string
	DataDir  string
	TokenEnv string // AGENTIC_TOKEN override; empty means use stored hash
}

// DefaultDataDir returns the per-OS data directory.
func DefaultDataDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "agentic")
	case "windows":
		if appData := os.Getenv("APPDATA"); appData != "" {
			return filepath.Join(appData, "agentic")
		}
		return filepath.Join(home, "agentic")
	default: // linux and other unix
		if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
			return filepath.Join(xdg, "agentic")
		}
		return filepath.Join(home, ".local", "share", "agentic")
	}
}

// FromEnv applies AGENTIC_ADDR, AGENTIC_DATA_DIR and AGENTIC_TOKEN on
// top of the defaults. Command-line flags override these in turn.
func FromEnv() Config {
	cfg := Config{
		Addr:     DefaultAddr,
		DataDir:  DefaultDataDir(),
		TokenEnv: strings.TrimSpace(os.Getenv("AGENTIC_TOKEN")),
	}
	if v := strings.TrimSpace(os.Getenv("AGENTIC_ADDR")); v != "" {
		cfg.Addr = v
	}
	if v := strings.TrimSpace(os.Getenv("AGENTIC_DATA_DIR")); v != "" {
		cfg.DataDir = v
	}
	return cfg
}

func (c Config) ValidateAddr() error {
	if _, err := net.ResolveTCPAddr("tcp", c.Addr); err != nil {
		return fmt.Errorf("invalid listen address %q: %w", c.Addr, err)
	}
	return nil
}

func (c Config) ValidateDataDir() error {
	if strings.TrimSpace(c.DataDir) == "" {
		return fmt.Errorf("data directory must not be empty")
	}
	return nil
}

// AddrIsLoopback reports whether Addr binds only the loopback
// interface. An empty host (":8471") binds every interface.
func (c Config) AddrIsLoopback() bool {
	host, _, err := net.SplitHostPort(c.Addr)
	if err != nil || host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// TokenEnvWeak reports whether an AGENTIC_TOKEN override is set but
// short enough to guess. Generated tokens are 48 hex characters.
func (c Config) TokenEnvWeak() bool {
	return c.TokenEnv != "" && len(c.TokenEnv) < 16
}

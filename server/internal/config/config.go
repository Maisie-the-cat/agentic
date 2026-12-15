// Package config resolves runtime configuration.
package config

import (
	"os"
	"path/filepath"
	"runtime"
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

func FromEnv() Config {
	return Config{
		Addr:     DefaultAddr,
		DataDir:  DefaultDataDir(),
		TokenEnv: os.Getenv("AGENTIC_TOKEN"),
	}
}

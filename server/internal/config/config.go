// Package config resolves runtime configuration.
package config

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// DefaultAddr binds loopback only; LAN access is an explicit opt-in
// via --addr 0.0.0.0:8471.
const DefaultAddr = "127.0.0.1:8471"

type Config struct {
	Addr     string
	DataDir  string
	TokenEnv string // AGENTIC_TOKEN override; empty means use stored hash
	// TrustedProxies is the raw AGENTIC_TRUSTED_PROXIES / --trusted-proxies
	// value: comma-separated IPs/CIDRs whose X-Forwarded-For may be
	// believed for auth rate limiting. Empty trusts nobody.
	TrustedProxies string
	// MDNS is the raw AGENTIC_MDNS / --mdns value: "" means auto
	// (advertise _agentic._tcp only when bound to a non-loopback
	// address), "true" forces advertising on, "false" forces it off.
	MDNS string
	// MDNSName overrides the advertised DNS-SD instance name
	// (AGENTIC_MDNS_NAME / --mdns-name); empty means
	// "agentic on <hostname>".
	MDNSName string
	// Automatic backups (serve only). BackupDir empty means
	// <data-dir>/backups. BackupInterval is a Go duration ("24h");
	// "0"/"off" disables automatic backups. BackupRetain is how many
	// automatic backups to keep. ExportReminderDays is the age after
	// which backup-status flags an export reminder.
	BackupDir          string
	BackupInterval     string
	BackupRetain       string
	ExportReminderDays string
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

// FromEnv applies AGENTIC_ADDR, AGENTIC_DATA_DIR, AGENTIC_TOKEN,
// AGENTIC_TRUSTED_PROXIES, AGENTIC_MDNS and AGENTIC_MDNS_NAME on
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
	cfg.TrustedProxies = strings.TrimSpace(os.Getenv("AGENTIC_TRUSTED_PROXIES"))
	cfg.MDNS = strings.TrimSpace(os.Getenv("AGENTIC_MDNS"))
	cfg.MDNSName = strings.TrimSpace(os.Getenv("AGENTIC_MDNS_NAME"))
	cfg.BackupDir = strings.TrimSpace(os.Getenv("AGENTIC_BACKUP_DIR"))
	cfg.BackupInterval = strings.TrimSpace(os.Getenv("AGENTIC_BACKUP_INTERVAL"))
	if cfg.BackupInterval == "" {
		cfg.BackupInterval = "24h"
	}
	cfg.BackupRetain = strings.TrimSpace(os.Getenv("AGENTIC_BACKUP_RETAIN"))
	if cfg.BackupRetain == "" {
		cfg.BackupRetain = "7"
	}
	cfg.ExportReminderDays = strings.TrimSpace(os.Getenv("AGENTIC_EXPORT_REMINDER_DAYS"))
	if cfg.ExportReminderDays == "" {
		cfg.ExportReminderDays = "30"
	}
	return cfg
}

// MDNSEnabled resolves the tri-state MDNS setting against the
// address the listener actually bound (listener.Addr()), not the
// configured string: a hostname such as "my-mac.local:8471" or a
// name in /etc/hosts can resolve to loopback even though the string
// does not look like it, and auto must not advertise a loopback-only
// server on the LAN. Auto (empty) therefore advertises only when
// the bound address is known to be non-loopback (a wildcard bind
// counts: it includes the LAN interfaces). An explicit true/false
// always wins, including with a nil bound address, so callers can
// validate the setting before binding.
func (c Config) MDNSEnabled(bound net.Addr) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(c.MDNS)) {
	case "":
		return bound != nil && !IsLoopbackAddr(bound), nil
	case "true", "1", "yes", "on":
		return true, nil
	case "false", "0", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("invalid mDNS setting %q (want true, false, or unset for auto)", c.MDNS)
	}
}

// IsLoopbackAddr reports whether a bound listener address is
// loopback-only. A wildcard address (0.0.0.0 / ::) is not loopback:
// it also accepts LAN connections.
func IsLoopbackAddr(addr net.Addr) bool {
	tcp, ok := addr.(*net.TCPAddr)
	if !ok || tcp.IP == nil {
		return false
	}
	return tcp.IP.IsLoopback()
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

// TokenEnvWeak reports whether an AGENTIC_TOKEN override is set but
// short enough to guess. Generated tokens are 48 hex characters.
func (c Config) TokenEnvWeak() bool {
	return c.TokenEnv != "" && len(c.TokenEnv) < 16
}

// ParseTrustedProxies parses a comma-separated list of proxy IPs or
// CIDRs (e.g. "127.0.0.1,10.0.0.0/8,::1"). Only when the immediate
// peer is in this list may X-Forwarded-For be believed; see the API
// package's clientIP. Empty input means no trusted proxies.
func ParseTrustedProxies(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "/") {
			p, err := netip.ParsePrefix(part)
			if err != nil {
				return nil, fmt.Errorf("invalid trusted proxy %q: %w", part, err)
			}
			out = append(out, p.Masked())
			continue
		}
		addr, err := netip.ParseAddr(part)
		if err != nil {
			return nil, fmt.Errorf("invalid trusted proxy %q: %w", part, err)
		}
		out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return out, nil
}

// BackupIntervalDuration parses BackupInterval. Zero means automatic
// backups are disabled. A positive interval below a minute is
// rejected: it would churn the disk for no benefit.
func (c Config) BackupIntervalDuration() (time.Duration, error) {
	switch strings.ToLower(strings.TrimSpace(c.BackupInterval)) {
	case "", "0", "off", "false", "no":
		return 0, nil
	}
	d, err := time.ParseDuration(strings.TrimSpace(c.BackupInterval))
	if err != nil {
		return 0, fmt.Errorf("invalid backup interval %q (want a duration like 24h, or off): %w", c.BackupInterval, err)
	}
	if d < time.Minute {
		return 0, fmt.Errorf("backup interval %q is too short (minimum 1m, or off)", c.BackupInterval)
	}
	return d, nil
}

// BackupRetainCount parses BackupRetain (1..365).
func (c Config) BackupRetainCount() (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(c.BackupRetain))
	if err != nil || n < 1 || n > 365 {
		return 0, fmt.Errorf("invalid backup retain count %q (want 1-365)", c.BackupRetain)
	}
	return n, nil
}

// ExportReminderDayCount parses ExportReminderDays (1..3650).
func (c Config) ExportReminderDayCount() (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(c.ExportReminderDays))
	if err != nil || n < 1 || n > 3650 {
		return 0, fmt.Errorf("invalid export reminder days %q (want 1-3650)", c.ExportReminderDays)
	}
	return n, nil
}

// ResolvedBackupDir is BackupDir, or <data-dir>/backups.
func (c Config) ResolvedBackupDir() string {
	if strings.TrimSpace(c.BackupDir) != "" {
		return c.BackupDir
	}
	return filepath.Join(c.DataDir, "backups")
}

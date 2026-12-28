// SPDX-License-Identifier: GPL-3.0-only
// Command agentic is the single-binary inventory server.
//
// Usage:
//
//	agentic [serve] [--addr 127.0.0.1:8471] [--data-dir DIR]
//	                [--trusted-proxies 127.0.0.1,10.0.0.0/8]
//	                [--mdns[=true|false]] [--mdns-name NAME]
//	agentic token [--data-dir DIR]        generate/rotate the API token
//	agentic backup <path> [--data-dir DIR]
//	agentic restore <path> [--data-dir DIR] [--force]
//	agentic doctor [--data-dir DIR]       read-only health check
//	agentic version
//
// The server binds loopback by default. For LAN access (e.g. the
// Android app on your home network) opt in explicitly:
//
//	agentic serve --addr 0.0.0.0:8471
//
// When bound to a non-loopback address the server also advertises
// itself over mDNS/DNS-SD as _agentic._tcp so the Android app can
// discover it on the LAN. The loopback default never advertises;
// --mdns forces advertising on, --mdns=false forces it off.
//
// AGENTIC_TOKEN, if set, overrides the stored token hash.
package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Maisie-the-cat/agentic/server/internal/api"
	"github.com/Maisie-the-cat/agentic/server/internal/auth"
	"github.com/Maisie-the-cat/agentic/server/internal/config"
	"github.com/Maisie-the-cat/agentic/server/internal/db"
	"github.com/Maisie-the-cat/agentic/server/internal/mdns"
)

// Version is overridden at release build time with -ldflags.
var Version = "dev"

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve(args, log)
	case "token":
		err = tokenCmd(args)
	case "backup":
		err = backupCmd(args)
	case "restore":
		err = restoreCmd(args)
	case "doctor":
		err = doctorCmd(args)
	case "version", "--version", "-version":
		if len(args) > 0 {
			fmt.Fprintf(os.Stderr, "unexpected arguments: %v\n", args)
			os.Exit(2)
		}
		fmt.Println("agentic", Version)
	case "help", "--help", "-h":
		fmt.Fprint(os.Stderr, usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return // flag package already printed usage
		}
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

const usage = `Usage:
  agentic [serve] [--addr 127.0.0.1:8471] [--data-dir DIR]
  agentic token [--data-dir DIR]
  agentic backup <path.db|path.tar.gz> [--data-dir DIR]
  agentic restore <path.db|path.tar.gz> [--data-dir DIR] [--force]
  agentic doctor [--data-dir DIR]
  agentic version

Environment:
  AGENTIC_TOKEN     overrides the stored API token
  AGENTIC_ADDR      listen address (flag --addr wins)
  AGENTIC_DATA_DIR  data directory (flag --data-dir wins)
  AGENTIC_TRUSTED_PROXIES
                    comma-separated proxy IPs/CIDRs whose
                    X-Forwarded-For may be believed for auth rate
                    limiting (flag --trusted-proxies wins); empty
                    trusts nobody. Only set this when a reverse
                    proxy that appends to X-Forwarded-For is the
                    only way to reach the server.
  AGENTIC_MDNS      local-network discovery (mDNS/DNS-SD
                    _agentic._tcp): unset advertises only when
                    bound to a non-loopback address, true forces
                    it on, false forces it off (flag --mdns wins)
  AGENTIC_MDNS_NAME advertised discovery name (flag --mdns-name
                    wins); default "agentic on <hostname>"
`

func parseFlags(name string, args []string, withAddr bool) (config.Config, []string, error) {
	cfg := config.FromEnv()
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	if withAddr {
		fs.StringVar(&cfg.Addr, "addr", cfg.Addr, "listen address (use 0.0.0.0:8471 for LAN)")
		fs.StringVar(&cfg.TrustedProxies, "trusted-proxies", cfg.TrustedProxies,
			"comma-separated proxy IPs/CIDRs whose X-Forwarded-For may be believed")
		fs.Var(mdnsFlag{&cfg.MDNS}, "mdns",
			"advertise _agentic._tcp over mDNS for local-network discovery (default: on only when bound non-loopback; --mdns=false disables)")
		fs.StringVar(&cfg.MDNSName, "mdns-name", cfg.MDNSName,
			"advertised discovery name (default \"agentic on <hostname>\")")
	}
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "data directory")
	if err := fs.Parse(args); err != nil {
		return cfg, nil, err
	}
	return cfg, fs.Args(), nil
}

// mdnsFlag is a tri-state boolean flag: --mdns means true,
// --mdns=false means false, and absence leaves the AGENTIC_MDNS /
// auto setting untouched.
type mdnsFlag struct{ target *string }

func (f mdnsFlag) String() string {
	if f.target == nil || *f.target == "" {
		return "auto"
	}
	return *f.target
}

func (f mdnsFlag) Set(v string) error {
	switch strings.ToLower(v) {
	case "true", "1", "yes", "on":
		*f.target = "true"
	case "false", "0", "no", "off":
		*f.target = "false"
	default:
		return fmt.Errorf("invalid --mdns value %q (want true or false)", v)
	}
	return nil
}

func (f mdnsFlag) IsBoolFlag() bool { return true }

// lockPathFor returns the sibling lock-file path for a data
// directory (see dataDirLock). The directory is made absolute and
// cleaned so different spellings of the same directory share a lock.
func lockPathFor(dataDir string) (string, error) {
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	if abs == filepath.Dir(abs) {
		return "", fmt.Errorf("data directory must not be the filesystem root")
	}
	return filepath.Join(filepath.Dir(abs), "."+filepath.Base(abs)+".agentic.lock"), nil
}

func serve(args []string, log *slog.Logger) error {
	cfg, rest, err := parseFlags("serve", args, true)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("unexpected arguments: %v", rest)
	}
	if err := cfg.ValidateAddr(); err != nil {
		return err
	}
	if err := cfg.ValidateDataDir(); err != nil {
		return err
	}
	trustedProxies, err := config.ParseTrustedProxies(cfg.TrustedProxies)
	if err != nil {
		return err
	}
	// Validate the mDNS setting now; whether auto advertising is
	// on is decided after binding, from the bound address (a
	// hostname can resolve to loopback).
	if _, err := cfg.MDNSEnabled(nil); err != nil {
		return err
	}
	if len(trustedProxies) > 0 {
		log.Warn("trusting X-Forwarded-For from configured proxies for auth rate limiting; only do this if those proxies append to the header and are the only route to this server",
			"trusted_proxies", cfg.TrustedProxies)
	}
	if cfg.TokenEnvWeak() {
		log.Warn("AGENTIC_TOKEN is shorter than 16 characters and may be guessable; use a long random token")
	}
	// Bind before opening/generating anything so a port clash fails
	// fast without side effects, and so the log line is truthful.
	listener, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.Addr, err)
	}
	defer listener.Close()
	boundLoopback := config.IsLoopbackAddr(listener.Addr())
	mdnsEnabled, err := cfg.MDNSEnabled(listener.Addr())
	if err != nil {
		return err
	}
	if !boundLoopback {
		log.Warn("binding a non-loopback address: traffic is plain HTTP and the bearer token is the only authentication; only do this on a network you trust", "addr", listener.Addr().String())
	}
	// Hold the data-directory lock for the server's lifetime so
	// restore cannot rename the directory under a running server
	// and a second server cannot share it.
	lockPath, err := lockPathFor(cfg.DataDir)
	if err != nil {
		listener.Close()
		return err
	}
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		listener.Close()
		return err
	}
	lock, err := acquireDataDirLock(lockPath)
	if err != nil {
		listener.Close()
		return err
	}
	defer lock.release()
	conn, err := db.Open(cfg.DataDir)
	if err != nil {
		listener.Close()
		return err
	}
	defer conn.Close()

	if cfg.TokenEnv == "" {
		hash, err := db.GetSetting(conn, db.TokenHashKey)
		if err != nil {
			return err
		}
		if hash == "" {
			token, err := auth.Generate()
			if err != nil {
				return err
			}
			if err := db.SetSetting(conn, db.TokenHashKey, auth.Hash(token)); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "\nNo API token configured. Generated one (shown once, store it safely):\n\n  %s\n\nRotate any time with: agentic token\n\n", token)
		}
	}

	srv := &api.Server{DB: conn, DataDir: cfg.DataDir, Version: Version, EnvToken: cfg.TokenEnv, Log: log, TrustedProxies: trustedProxies}
	// Remove photo files orphaned by a crash before serving (the
	// lock guarantees no other server is uploading), then hourly
	// with an age guard that protects in-flight uploads.
	if _, err := srv.CleanupOrphanPhotos(context.Background(), 0); err != nil {
		log.Warn("orphan photo cleanup failed", "err", err)
	}
	gcCtx, gcStop := context.WithCancel(context.Background())
	defer gcStop()
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-gcCtx.Done():
				return
			case <-ticker.C:
				if _, err := srv.CleanupOrphanPhotos(gcCtx, time.Hour); err != nil {
					log.Warn("orphan photo cleanup failed", "err", err)
				}
			}
		}
	}()
	httpServer := &http.Server{
		Addr:              cfg.Addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// Generous enough for a 10 MB photo / 32 MB import on slow
		// home Wi-Fi; headers still time out quickly above.
		ReadTimeout: 120 * time.Second,
		// No WriteTimeout: it is an absolute deadline from header
		// read, so it truncated large exports/photo downloads on
		// slow links mid-body. Responses are authenticated and
		// bounded by the data itself; IdleTimeout still reaps
		// idle keep-alive connections.
		IdleTimeout:    120 * time.Second,
		MaxHeaderBytes: 1 << 20,
	}

	// Advertise for local-network discovery only now that the
	// server is about to serve. Failure is a warning, never fatal:
	// manual address entry always works.
	if mdnsEnabled {
		if boundLoopback {
			log.Warn("mDNS advertising forced on while bound to loopback: discovered clients will not be able to connect unless the bind address also reaches the LAN (see --addr)")
		}
		ips := mdns.AdvertiseIPs(listener.Addr())
		if len(ips) == 0 {
			log.Warn("mDNS advertising skipped: no IPv4 LAN address to publish for this bind address; clients can still enter the address manually", "addr", cfg.Addr)
		} else {
			hostname, _ := os.Hostname()
			instance := cfg.MDNSName
			if strings.TrimSpace(instance) == "" {
				instance = mdns.DefaultInstance(hostname)
			}
			advertiser, err := mdns.Start(mdns.Config{
				Instance:  instance,
				HostLabel: mdns.DefaultHostLabel(hostname),
				Port:      listener.Addr().(*net.TCPAddr).Port,
				IPs:       ips,
				Version:   Version,
				Log:       log,
			})
			if err != nil {
				log.Warn("mDNS advertising unavailable; clients can still enter the address manually", "err", err)
			} else {
				defer advertiser.Close()
				log.Info("advertising for local-network discovery",
					"service", mdns.ServiceType, "instance", advertiser.Instance(), "ips", ips)
			}
		}
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("agentic serving", "addr", listener.Addr().String(), "data_dir", cfg.DataDir, "version", Version)
		errCh <- httpServer.Serve(listener)
	}()
	// First Ctrl-C/SIGTERM shuts down gracefully; a second one
	// forces immediate close instead of being swallowed while a
	// slow request holds shutdown open.
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	select {
	case err := <-errCh:
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	case <-sigCh:
		log.Info("shutting down (interrupt again to force)")
		shutdownDone := make(chan error, 1)
		go func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			shutdownDone <- httpServer.Shutdown(shutdownCtx)
		}()
		select {
		case err := <-shutdownDone:
			<-errCh
			return err
		case <-sigCh:
			log.Warn("second interrupt: closing immediately")
			_ = httpServer.Close()
			<-errCh
			return nil
		}
	}
}

func tokenCmd(args []string) error {
	cfg, rest, err := parseFlags("token", args, false)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("unexpected arguments: %v", rest)
	}
	if err := cfg.ValidateDataDir(); err != nil {
		return err
	}
	// Require an existing database: a typo'd --data-dir must fail,
	// not create a fresh inventory and print a token for it. No
	// migrations/repair run here either.
	conn, err := db.OpenExisting(cfg.DataDir)
	if err != nil {
		return err
	}
	defer conn.Close()
	token, err := auth.Generate()
	if err != nil {
		return err
	}
	if err := db.SetSetting(conn, db.TokenHashKey, auth.Hash(token)); err != nil {
		return err
	}
	fmt.Println(token)
	fmt.Fprintln(os.Stderr, "New API token generated (only its hash is stored). Any previous token no longer works.")
	if cfg.TokenEnv != "" {
		fmt.Fprintln(os.Stderr, "Warning: AGENTIC_TOKEN is set and overrides the stored token while it is set.")
	}
	return nil
}

func backupCmd(args []string) error {
	// Allow flags before or after the path.
	cfg := config.FromEnv()
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "data directory")
	// flag stops at the first non-flag arg; re-parse the remainder.
	var positional []string
	rest := args
	for len(rest) > 0 {
		if err := fs.Parse(rest); err != nil {
			return err
		}
		rest = fs.Args()
		if len(rest) > 0 {
			positional = append(positional, rest[0])
			rest = rest[1:]
		}
	}
	if len(positional) != 1 {
		return fmt.Errorf("usage: agentic backup <path.db|path.tar.gz> [--data-dir DIR]")
	}
	dest := positional[0]
	if err := cfg.ValidateDataDir(); err != nil {
		return err
	}
	conn, err := db.OpenExisting(cfg.DataDir)
	if err != nil {
		return err
	}
	defer conn.Close()
	return backup(conn, cfg.DataDir, dest)
}

func isTarPath(path string) bool {
	lower := strings.ToLower(path)
	return strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz")
}

// backup writes a consistent SQLite copy via VACUUM INTO. A .tar.gz
// destination also includes the photos directory. Safe to run while
// the server is running (VACUUM INTO takes a consistent snapshot;
// a photo uploaded mid-backup may be included without its row or
// vice versa, which restore tolerates).
func backup(conn *sql.DB, dataDir, dest string) error {
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("refusing to overwrite existing file %s", dest)
	}
	if dir := filepath.Dir(dest); dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	isTar := isTarPath(dest)
	dbDest := dest
	tmpDir := ""
	if isTar {
		var err error
		tmpDir, err = os.MkdirTemp("", "agentic-backup-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmpDir)
		dbDest = filepath.Join(tmpDir, "agentic.db")
	}
	escaped := strings.ReplaceAll(dbDest, "'", "''")
	if _, err := conn.Exec(`VACUUM INTO '` + escaped + `'`); err != nil {
		return fmt.Errorf("vacuum: %w", err)
	}
	// A backup contains the token hash and the whole inventory.
	_ = os.Chmod(dbDest, 0o600)
	if !isTar {
		fmt.Println("Backup written to", dest, "(database only; use a .tar.gz path to include photos)")
		return nil
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	// Never leave a partial archive that looks like a good backup.
	complete := false
	defer func() {
		out.Close()
		if !complete {
			_ = os.Remove(dest)
		}
	}()
	gz := gzip.NewWriter(out)
	tw := tar.NewWriter(gz)
	add := func(path, name string) error {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", path)
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = name
		hdr.Mode = 0o600
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err = io.Copy(tw, f)
		return err
	}
	if err := add(dbDest, "agentic.db"); err != nil {
		return err
	}
	// Include only photo files referenced by the snapshot
	// database: orphan files (crash leftovers, failed deletions)
	// are not part of the inventory and must not bloat or confuse
	// the backup. Referenced files missing on disk are warned
	// about; restore drops those photo rows with a warning.
	referenced, err := referencedPhotoFiles(dbDest)
	if err != nil {
		return err
	}
	photosDir := filepath.Join(dataDir, "photos")
	for _, name := range referenced {
		path := filepath.Join(photosDir, name)
		info, err := os.Lstat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				fmt.Fprintf(os.Stderr, "warning: photo file %s is referenced by the database but missing on disk; it will not be in the backup\n", name)
				continue
			}
			return err
		}
		if !info.Mode().IsRegular() {
			fmt.Fprintf(os.Stderr, "warning: photo file %s is not a regular file; skipping it\n", name)
			continue
		}
		if err := add(path, "photos/"+name); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue // deleted mid-backup
			}
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	complete = true
	fmt.Println("Backup written to", dest, "(database + photos)")
	return nil
}

// referencedPhotoFiles lists photo filenames referenced by the
// backup snapshot database, in a stable order.
func referencedPhotoFiles(dbPath string) ([]string, error) {
	conn, err := sql.Open("sqlite", db.DSN(dbPath, true))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	rows, err := conn.Query(`SELECT filename FROM photos ORDER BY filename`)
	if err != nil {
		return nil, fmt.Errorf("read photo list from backup snapshot: %w", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if name != filepath.Base(name) || name == "." || name == ".." {
			return nil, fmt.Errorf("photo filename %q in database is not a plain file name", name)
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func restoreCmd(args []string) error {
	cfg := config.FromEnv()
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "data directory")
	force := fs.Bool("force", false, "replace existing data (the old directory is kept aside)")
	var positional []string
	rest := args
	for len(rest) > 0 {
		if err := fs.Parse(rest); err != nil {
			return err
		}
		rest = fs.Args()
		if len(rest) > 0 {
			positional = append(positional, rest[0])
			rest = rest[1:]
		}
	}
	if len(positional) != 1 {
		return fmt.Errorf("usage: agentic restore <path.db|path.tar.gz> [--data-dir DIR] [--force]")
	}
	if err := cfg.ValidateDataDir(); err != nil {
		return err
	}
	return restore(cfg.DataDir, positional[0], *force)
}

// restore replaces the data directory with the contents of a backup
// made by `agentic backup`. The server must be stopped first (the
// data-directory lock enforces this). The backup is staged and
// validated (SQLite integrity, schema columns/indexes, photo
// consistency) before anything is moved; with --force the previous
// data directory is renamed aside, never deleted. The target is
// guarded so a typo'd --data-dir cannot rename an arbitrary
// directory: the filesystem root, the home directory (or an
// ancestor of it), symlinks and non-empty directories that are not
// agentic data directories are all refused, even with --force.
func restore(dataDir, src string, force bool) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", src)
	}
	srcAbs, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	target, err := guardRestoreTarget(dataDir, srcAbs)
	if err != nil {
		return err
	}
	if existing, err := os.Stat(filepath.Join(target, "agentic.db")); err == nil && existing.Size() > 0 && !force {
		return fmt.Errorf("%s already contains a database; stop the server and re-run with --force to replace it (the old data is kept aside)", target)
	}
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	lockPath, err := lockPathFor(target)
	if err != nil {
		return err
	}
	lock, err := acquireDataDirLock(lockPath)
	if err != nil {
		return err
	}
	defer lock.release()
	staging, err := os.MkdirTemp(parent, ".agentic-restore-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	if err := os.MkdirAll(filepath.Join(staging, "photos"), 0o700); err != nil {
		return err
	}
	if isTarPath(src) {
		if err := extractBackupTar(src, staging); err != nil {
			return err
		}
	} else {
		if err := copyFile(src, filepath.Join(staging, "agentic.db"), 4<<30); err != nil {
			return err
		}
	}
	if err := validateRestoredDB(filepath.Join(staging, "agentic.db")); err != nil {
		return fmt.Errorf("%s does not look like a valid agentic backup: %w", src, err)
	}
	warnings, err := reconcileRestoredPhotos(staging)
	if err != nil {
		return err
	}
	for _, warning := range warnings {
		fmt.Fprintln(os.Stderr, "warning:", warning)
	}
	if err := os.WriteFile(filepath.Join(staging, db.MarkerFile), []byte("agentic data directory\n"), 0o600); err != nil {
		return err
	}
	_ = os.Chmod(staging, 0o700)
	_ = os.Chmod(filepath.Join(staging, "agentic.db"), 0o600)

	aside := ""
	if _, err := os.Lstat(target); err == nil {
		suffix, err := auth.RandomName(4)
		if err != nil {
			return err
		}
		aside = target + ".pre-restore-" + time.Now().UTC().Format("20060102-150405") + "-" + suffix
		if _, err := os.Lstat(aside); err == nil {
			return fmt.Errorf("refusing to overwrite existing directory %s", aside)
		}
		if err := os.Rename(target, aside); err != nil {
			return fmt.Errorf("move existing data aside: %w", err)
		}
	}
	if err := os.Rename(staging, target); err != nil {
		if aside != "" {
			_ = os.Rename(aside, target) // best-effort rollback
		}
		return fmt.Errorf("install restored data: %w", err)
	}
	fmt.Println("Restored", src, "to", target)
	if aside != "" {
		fmt.Println("Previous data kept at", aside)
	}
	fmt.Println("Note: the API token from the backup now applies. Start the server to use it.")
	return nil
}

// guardRestoreTarget resolves and vets the restore destination,
// returning the absolute path to operate on.
func guardRestoreTarget(dataDir, srcAbs string) (string, error) {
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	// Resolve symlinks in the parent chain so the checks below
	// apply to the real destination, not a spelling of it.
	if resolvedParent, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		abs = filepath.Join(resolvedParent, filepath.Base(abs))
	}
	if abs == filepath.Dir(abs) {
		return "", fmt.Errorf("refusing to restore over the filesystem root")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if resolvedHome, err := filepath.EvalSymlinks(home); err == nil {
			home = resolvedHome
		}
		home = filepath.Clean(home)
		if abs == home {
			return "", fmt.Errorf("refusing to restore over your home directory %s; choose a dedicated data directory", home)
		}
		if strings.HasPrefix(home, abs+string(filepath.Separator)) {
			return "", fmt.Errorf("refusing to restore over %s, which contains your home directory", abs)
		}
	}
	if srcAbs == abs || strings.HasPrefix(srcAbs, abs+string(filepath.Separator)) {
		return "", fmt.Errorf("backup file %s is inside the data directory %s; move it elsewhere first", srcAbs, abs)
	}
	info, err := os.Lstat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return abs, nil // fresh destination
		}
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("refusing to restore over %s: it is a symlink; point --data-dir at the real directory", abs)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("refusing to restore over %s: it exists and is not a directory", abs)
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return "", err
	}
	if len(entries) == 0 {
		return abs, nil // empty directory is safe to replace
	}
	// Non-empty: only an agentic data directory (database or marker
	// present) may be renamed aside, even with --force.
	for _, e := range entries {
		if e.Name() == "agentic.db" && e.Type().IsRegular() {
			return abs, nil
		}
		if e.Name() == db.MarkerFile && e.Type().IsRegular() {
			return abs, nil
		}
	}
	return "", fmt.Errorf("refusing to restore over %s: it is not empty and does not look like an agentic data directory (no agentic.db); check --data-dir", abs)
}

// extractBackupTar unpacks only the entries `agentic backup` writes:
// agentic.db and photos/<name>. Anything else (absolute paths, ..,
// symlinks, devices, duplicates) is rejected, and the entry count
// is capped so a crafted archive cannot exhaust inodes/time with
// millions of tiny entries.
func extractBackupTar(src, staging string) error {
	const maxEntries = 1_000_000
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("read backup archive: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	seen := map[string]bool{}
	var total int64
	entries := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read backup archive: %w", err)
		}
		entries++
		if entries > maxEntries {
			return fmt.Errorf("backup archive has too many entries (max %d)", maxEntries)
		}
		name := hdr.Name
		var dest string
		var limit int64
		switch {
		case name == "agentic.db":
			dest = filepath.Join(staging, "agentic.db")
			limit = 4 << 30
		case strings.HasPrefix(name, "photos/") && filepath.Base(name) == strings.TrimPrefix(name, "photos/") &&
			filepath.Base(name) != "." && filepath.Base(name) != ".." &&
			!strings.Contains(name, "\\") && len(name) <= 300:
			dest = filepath.Join(staging, "photos", filepath.Base(name))
			limit = 64 << 20
		default:
			return fmt.Errorf("unexpected entry %q in backup archive", name)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != 0 { // 0 = pre-POSIX regular file
			return fmt.Errorf("entry %q is not a regular file", name)
		}
		if seen[name] {
			return fmt.Errorf("duplicate entry %q in backup archive", name)
		}
		seen[name] = true
		if hdr.Size < 0 || hdr.Size > limit {
			return fmt.Errorf("entry %q is too large", name)
		}
		total += hdr.Size
		if total > 8<<30 {
			return fmt.Errorf("backup archive is too large")
		}
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, io.LimitReader(tr, limit+1))
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	if !seen["agentic.db"] {
		return fmt.Errorf("backup archive contains no agentic.db")
	}
	return nil
}

func copyFile(src, dest string, limit int64) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(out, io.LimitReader(in, limit+1))
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if n > limit {
		return fmt.Errorf("%s is too large", src)
	}
	return nil
}

// expectedColumns maps each table to its columns. name_fold exists
// only from schema version 2; a version-1 backup without it is
// accepted and migrated on first serve.
var expectedColumns = map[string][]string{
	"categories": {"id", "name", "icon", "color", "created_at"},
	"locations":  {"id", "name", "parent_id", "notes"},
	"items": {"id", "title", "creator", "category_id", "format", "platform", "condition",
		"location_id", "barcode", "isbn", "purchase_price_cents", "purchase_date",
		"purchase_source", "notes", "rating", "created_at", "updated_at"},
	"tags":             {"id", "name"},
	"item_tags":        {"item_id", "tag_id"},
	"photos":           {"id", "item_id", "filename", "mime", "size", "created_at"},
	"loans":            {"id", "item_id", "borrower", "loaned_at", "due_at", "returned_at", "notes"},
	"settings":         {"key", "value"},
	"idempotency_keys": {"key", "method", "path", "request_hash", "status", "content_type", "response_body", "created_at"},
	"crash_reports":    {"id", "client_report_id", "occurred_at", "created_at", "app_version", "android_version", "device_model", "exception_type", "stack_trace"},
}

func validateRestoredDB(path string) error {
	conn, err := sql.Open("sqlite", db.DSN(path, true))
	if err != nil {
		return err
	}
	defer conn.Close()
	var integrity string
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		return err
	}
	if integrity != "ok" {
		return fmt.Errorf("integrity_check: %s", integrity)
	}
	var version int
	if err := conn.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version > db.SchemaVersion {
		return fmt.Errorf("schema version %d is newer than this binary supports (%d)", version, db.SchemaVersion)
	}
	// Tables and columns must match the expected schema exactly
	// (idempotency_keys and crash_reports are optional: older
	// backups predate them, and both are recreated on first serve).
	for table, wantCols := range expectedColumns {
		cols, err := tableColumns(conn, table)
		if err != nil {
			return err
		}
		if len(cols) == 0 {
			if table == "idempotency_keys" || table == "crash_reports" {
				continue
			}
			return fmt.Errorf("missing table %s", table)
		}
		want := map[string]bool{}
		for _, c := range wantCols {
			want[c] = true
		}
		if version >= 2 && (table == "categories" || table == "tags") {
			want["name_fold"] = true
		}
		for _, c := range cols {
			if c == "name_fold" && (table == "categories" || table == "tags") {
				delete(want, c) // present in v2, tolerated if a v1 DB was migrated partially
				continue
			}
			if !want[c] {
				return fmt.Errorf("table %s has unexpected column %s", table, c)
			}
			delete(want, c)
		}
		for c := range want {
			return fmt.Errorf("table %s is missing column %s", table, c)
		}
	}
	// Indexes/triggers the server relies on for correctness.
	requiredIndexes := []string{"idx_loans_one_active"}
	if version >= 2 {
		requiredIndexes = append(requiredIndexes, "idx_categories_name_fold", "idx_tags_name_fold")
	}
	for _, index := range requiredIndexes {
		var n int
		if err := conn.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, index).Scan(&n); err != nil {
			return err
		}
		if n == 0 && version >= 1 {
			return fmt.Errorf("missing index %s", index)
		}
	}
	if version >= 1 {
		var triggers int
		if err := conn.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='trigger'
			AND name IN ('items_fts_ai','items_fts_ad','items_fts_au')`).Scan(&triggers); err != nil {
			return err
		}
		if triggers != 3 {
			return fmt.Errorf("missing FTS triggers (%d of 3 present)", triggers)
		}
		var fts int
		if err := conn.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='items_fts'`).Scan(&fts); err != nil {
			return err
		}
		if fts == 0 {
			return fmt.Errorf("missing search index table items_fts")
		}
	}
	// Photo rows must be sane; missing/mismatched files are
	// reconciled (row dropped with a warning) after validation.
	rows, err := conn.Query(`SELECT filename, mime, size FROM photos`)
	if err != nil {
		return err
	}
	seenFiles := map[string]bool{}
	for rows.Next() {
		var filename, mime string
		var size int64
		if err := rows.Scan(&filename, &mime, &size); err != nil {
			rows.Close()
			return err
		}
		if filename == "" || filename != filepath.Base(filename) ||
			strings.ContainsAny(filename, `/\`) || filename == "." || filename == ".." {
			rows.Close()
			return fmt.Errorf("photo filename %q is not a plain file name", filename)
		}
		if seenFiles[filename] {
			rows.Close()
			return fmt.Errorf("duplicate photo filename %q", filename)
		}
		seenFiles[filename] = true
		switch mime {
		case "image/jpeg", "image/png", "image/gif", "image/webp":
		default:
			rows.Close()
			return fmt.Errorf("photo %q has unsupported mime %q", filename, mime)
		}
		if size <= 0 || size > 64<<20 {
			rows.Close()
			return fmt.Errorf("photo %q has implausible size %d", filename, size)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	fkRows, err := conn.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer fkRows.Close()
	if fkRows.Next() {
		return fmt.Errorf("foreign key violations present")
	}
	return fkRows.Err()
}

func tableColumns(conn *sql.DB, table string) ([]string, error) {
	// Full literal queries chosen by switch: no SQL text is ever
	// assembled from parts.
	var query string
	switch table {
	case "categories":
		query = `PRAGMA table_info(categories)`
	case "locations":
		query = `PRAGMA table_info(locations)`
	case "items":
		query = `PRAGMA table_info(items)`
	case "tags":
		query = `PRAGMA table_info(tags)`
	case "item_tags":
		query = `PRAGMA table_info(item_tags)`
	case "photos":
		query = `PRAGMA table_info(photos)`
	case "loans":
		query = `PRAGMA table_info(loans)`
	case "settings":
		query = `PRAGMA table_info(settings)`
	case "idempotency_keys":
		query = `PRAGMA table_info(idempotency_keys)`
	case "crash_reports":
		query = `PRAGMA table_info(crash_reports)`
	default:
		return nil, fmt.Errorf("unknown table %q", table)
	}
	rows, err := conn.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}

// reconcileRestoredPhotos makes the staged photos directory and
// the photos table agree: rows whose file is missing or the wrong
// size are dropped, and files no row references are removed, each
// with a warning. A database-only backup (no photo files) therefore
// restores cleanly with its photo records dropped rather than
// leaving broken references, and a tar backup cannot smuggle in
// unreferenced files.
func reconcileRestoredPhotos(staging string) ([]string, error) {
	dbPath := filepath.Join(staging, "agentic.db")
	conn, err := sql.Open("sqlite", db.DSN(dbPath, false))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	photosDir := filepath.Join(staging, "photos")
	entries, err := os.ReadDir(photosDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	files := map[string]int64{}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return nil, err
		}
		files[e.Name()] = info.Size()
	}
	rows, err := conn.Query(`SELECT id, filename, size FROM photos`)
	if err != nil {
		return nil, err
	}
	type photoRow struct {
		id       int64
		filename string
		size     int64
	}
	var photoRows []photoRow
	for rows.Next() {
		var pr photoRow
		if err := rows.Scan(&pr.id, &pr.filename, &pr.size); err != nil {
			rows.Close()
			return nil, err
		}
		photoRows = append(photoRows, pr)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var warnings []string
	keep := map[string]bool{}
	tx, err := conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, pr := range photoRows {
		actual, ok := files[pr.filename]
		if ok && actual == pr.size {
			keep[pr.filename] = true
			continue
		}
		if _, err := tx.Exec(`DELETE FROM photos WHERE id=?`, pr.id); err != nil {
			return nil, err
		}
		if !ok {
			warnings = append(warnings, fmt.Sprintf("photo %s was in the backup database but its file was not in the backup; record dropped", pr.filename))
		} else {
			warnings = append(warnings, fmt.Sprintf("photo %s has size %d in the backup database but %d on disk; record and file dropped", pr.filename, pr.size, actual))
			_ = os.Remove(filepath.Join(photosDir, pr.filename))
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	orphans := 0
	for name := range files {
		if keep[name] {
			continue
		}
		if err := os.Remove(filepath.Join(photosDir, name)); err == nil {
			orphans++
		}
	}
	if orphans > 0 {
		warnings = append(warnings, fmt.Sprintf("removed %d photo file(s) from the backup that no database record referenced", orphans))
	}
	return warnings, nil
}

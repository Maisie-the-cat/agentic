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
	"strconv"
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
	case "user":
		err = userCmd(args)
	case "verify-backup":
		err = verifyBackupCmd(args)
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
  agentic user add <name> [--role member|readonly] [--data-dir DIR]
  agentic user list|rotate <name>|remove <name> [--data-dir DIR]
  agentic verify-backup <path.db|path.tar.gz>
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
  AGENTIC_BACKUP_DIR automatic backup directory (flag --backup-dir
                    wins); default <data-dir>/backups
  AGENTIC_BACKUP_INTERVAL
                    automatic backup interval as a duration
                    (default 24h; "off" disables; flag
                    --backup-interval wins). Each automatic backup
                    is restore-tested after it is written.
  AGENTIC_BACKUP_RETAIN
                    automatic backups to keep (default 7; flag
                    --backup-retain wins)
  AGENTIC_EXPORT_REMINDER_DAYS
                    days after which backup-status flags an export
                    reminder (default 30)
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
		fs.StringVar(&cfg.BackupDir, "backup-dir", cfg.BackupDir,
			"automatic backup directory (default <data-dir>/backups)")
		fs.StringVar(&cfg.BackupInterval, "backup-interval", cfg.BackupInterval,
			"automatic backup interval, e.g. 24h (off disables)")
		fs.StringVar(&cfg.BackupRetain, "backup-retain", cfg.BackupRetain,
			"automatic backups to keep")
		fs.StringVar(&cfg.ExportReminderDays, "export-reminder-days", cfg.ExportReminderDays,
			"days before an export reminder is due")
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
// canonicalDataDir resolves symlinks in the longest existing
// prefix of the path, so aliases of one directory (symlinked
// parent, symlinked data dir itself, /tmp vs /private/tmp on
// macOS) share one lock file instead of each spelling locking a
// different sibling file and excluding nobody.
func canonicalDataDir(dataDir string) (string, error) {
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	rest := []string{}
	cur := abs
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, rest...)
			return filepath.Join(parts...), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		rest = append([]string{filepath.Base(cur)}, rest...)
		cur = parent
	}
}

func lockPathFor(dataDir string) (string, error) {
	abs, err := canonicalDataDir(dataDir)
	if err != nil {
		return "", err
	}
	if abs == filepath.Dir(abs) {
		return "", fmt.Errorf("data directory must not be the filesystem root")
	}
	return filepath.Join(filepath.Dir(abs), "."+filepath.Base(abs)+".agentic.lock"), nil
}

// dataLockPathFor is the shared/exclusive data lock (restore takes
// it exclusively; serve/token/backup/doctor share it), distinct
// from the server lock above (serve/restore exclusive) so token
// rotation and backup still work while the server runs.
func dataLockPathFor(dataDir string) (string, error) {
	abs, err := canonicalDataDir(dataDir)
	if err != nil {
		return "", err
	}
	if abs == filepath.Dir(abs) {
		return "", fmt.Errorf("data directory must not be the filesystem root")
	}
	return filepath.Join(filepath.Dir(abs), "."+filepath.Base(abs)+".agentic-data.lock"), nil
}

// acquireSharedDataLock locks an existing data directory shared.
// It refuses (without creating anything) when there is no database,
// so a typo'd --data-dir still fails cleanly.
func acquireSharedDataLock(dataDir string) (*dataDirLock, error) {
	return acquireSharedDataLockMode(dataDir, true)
}

// acquireSharedDataLockMode is acquireSharedDataLock with the
// existing-database requirement optional. The non-requiring form is
// only for `agentic token` initialising the default data directory
// on a fresh install (see tokenCmd); the lock itself is identical,
// so a concurrent restore is still excluded while the database is
// created.
func acquireSharedDataLockMode(dataDir string, requireExisting bool) (*dataDirLock, error) {
	if requireExisting {
		if _, err := os.Stat(filepath.Join(dataDir, "agentic.db")); err != nil {
			return nil, fmt.Errorf("no agentic database at %s; check --data-dir (run `agentic serve` once to initialise a new data directory)",
				filepath.Join(dataDir, "agentic.db"))
		}
	}
	lockPath, err := dataLockPathFor(dataDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return nil, err
	}
	return acquireDataDirSharedLock(lockPath)
}

// syncDirPath fsyncs a directory so a creation/rename inside it is
// durable across a crash (syncing only the file is not enough).
// Best-effort where directory sync is unsupported.
func syncDirPath(dir string) {
	f, err := os.Open(dir)
	if err != nil {
		return
	}
	defer f.Close()
	_ = f.Sync()
}

func syncFilePath(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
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
	backupInterval, err := cfg.BackupIntervalDuration()
	if err != nil {
		return err
	}
	backupRetain, err := cfg.BackupRetainCount()
	if err != nil {
		return err
	}
	exportReminderDays, err := cfg.ExportReminderDayCount()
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
	dataLockPath, err := dataLockPathFor(cfg.DataDir)
	if err != nil {
		listener.Close()
		return err
	}
	dataLock, err := acquireDataDirSharedLock(dataLockPath)
	if err != nil {
		listener.Close()
		return err
	}
	defer dataLock.release()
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

	srv := &api.Server{DB: conn, DataDir: cfg.DataDir, Version: Version, EnvToken: cfg.TokenEnv, Log: log, TrustedProxies: trustedProxies,
		BackupInterval: backupInterval, ExportReminderDays: exportReminderDays}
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
	startBackupScheduler(gcCtx, conn, cfg, backupInterval, backupRetain, exportReminderDays, srv, log)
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
	// An explicitly chosen data directory (--data-dir or
	// AGENTIC_DATA_DIR) must already exist: a typo there must fail,
	// not create a fresh inventory and print a token for it. The
	// default data directory is different: the documented fresh
	// install flow (formula caveats, README) is `agentic token`
	// BEFORE first starting the service, so that the generated
	// token is shown to the user instead of printed into the
	// service log. On a fresh install nothing has created the
	// database yet, so token initialises the default directory
	// itself. The shared data lock excludes a concurrent restore
	// swapping the directory, while still allowing rotation
	// against the running server.
	explicitDataDir := strings.TrimSpace(os.Getenv("AGENTIC_DATA_DIR")) != ""
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "--data-dir" || arg == "-data-dir" ||
			strings.HasPrefix(arg, "--data-dir=") ||
			strings.HasPrefix(arg, "-data-dir=") {
			explicitDataDir = true
		}
	}
	_, statErr := os.Stat(filepath.Join(cfg.DataDir, "agentic.db"))
	initialise := !explicitDataDir && os.IsNotExist(statErr)
	lock, err := acquireSharedDataLockMode(cfg.DataDir, !initialise)
	if err != nil {
		return err
	}
	defer lock.release()
	var conn *sql.DB
	if initialise {
		// Re-check under the lock: a concurrent first serve may
		// have created the database since the stat above, in
		// which case Open simply opens it (and migrates/seeds
		// only if still needed).
		conn, err = db.Open(cfg.DataDir)
	} else {
		conn, err = db.OpenExisting(cfg.DataDir)
	}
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
	// Rotating the admin token also ends admin web-UI sessions
	// (best effort: the table may not exist on a pre-web database).
	_, _ = conn.Exec(`DELETE FROM web_sessions WHERE user_id=0`)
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
	lock, err := acquireSharedDataLock(cfg.DataDir)
	if err != nil {
		return err
	}
	defer lock.release()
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
	return backupInternal(conn, dataDir, dest, false)
}

func backupInternal(conn *sql.DB, dataDir, dest string, quiet bool) error {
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
	// VACUUM INTO takes an expression, so the destination path is a
	// bound parameter: no SQL text is built from the (user-supplied)
	// path, and quotes in it need no escaping.
	if _, err := conn.Exec(`VACUUM INTO ?`, dbDest); err != nil {
		return fmt.Errorf("vacuum: %w", err)
	}
	// A backup contains the token hash and the whole inventory.
	_ = os.Chmod(dbDest, 0o600)
	if err := syncFilePath(dbDest); err != nil {
		return fmt.Errorf("sync backup: %w", err)
	}
	if !isTar {
		syncDirPath(filepath.Dir(dest))
		if !quiet {
			fmt.Println("Backup written to", dest, "(database only; use a .tar.gz path to include photos)")
		}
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
	syncDirPath(filepath.Dir(dest))
	if !quiet {
		fmt.Println("Backup written to", dest, "(database + photos)")
	}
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
	// Exclusive data lock: token/backup/doctor (shared holders)
	// must not be mid-operation while the directory is swapped.
	dataLockPath, err := dataLockPathFor(target)
	if err != nil {
		return err
	}
	dataLock, err := acquireDataDirLock(dataLockPath)
	if err != nil {
		return fmt.Errorf("data directory is in use by a running agentic server, token, backup or doctor command; stop it first")
	}
	defer dataLock.release()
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
	// Durability: sync staged files and directories before the
	// rename, and the parent after it, so a crash cannot leave a
	// renamed-but-empty data directory.
	if err := syncFilePath(filepath.Join(staging, "agentic.db")); err != nil {
		return err
	}
	if entries, err := os.ReadDir(filepath.Join(staging, "photos")); err == nil {
		for _, e := range entries {
			if e.Type().IsRegular() {
				_ = syncFilePath(filepath.Join(staging, "photos", e.Name()))
			}
		}
	}
	syncDirPath(filepath.Join(staging, "photos"))
	syncDirPath(staging)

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
	syncDirPath(parent)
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
		if copyErr == nil {
			copyErr = out.Sync()
		}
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
	if copyErr == nil {
		copyErr = out.Sync()
	}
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
	"tags":                {"id", "name"},
	"item_tags":           {"item_id", "tag_id"},
	"photos":              {"id", "item_id", "filename", "mime", "size", "created_at"},
	"loans":               {"id", "item_id", "borrower", "loaned_at", "due_at", "returned_at", "notes"},
	"settings":            {"key", "value"},
	"idempotency_keys":    {"key", "method", "path", "request_hash", "status", "content_type", "response_body", "created_at", "owner_token", "lease_expires_at"},
	"crash_reports":       {"id", "client_report_id", "occurred_at", "created_at", "app_version", "android_version", "device_model", "exception_type", "stack_trace"},
	"household_users":     {"id", "name", "name_fold", "token_hash", "role", "created_at", "revoked_at"},
	"item_visibility":     {"item_id", "owner_id", "visibility"},
	"location_visibility": {"location_id", "owner_id", "visibility"},
	"sync_changes":        {"seq", "entity", "entity_id", "action", "changed_at"},
	"web_sessions":        {"token_hash", "user_id", "token_fingerprint", "created_at", "expires_at"},
}

// optionalAuxTables may be absent in older backups and are recreated
// on first serve (see db.ensureAuxTables).
var optionalAuxTables = map[string]bool{
	"idempotency_keys": true, "crash_reports": true, "household_users": true,
	"item_visibility": true, "location_visibility": true,
	"sync_changes": true, "web_sessions": true,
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
	if version < 0 {
		return fmt.Errorf("schema version %d is invalid", version)
	}
	if version > db.SchemaVersion {
		return fmt.Errorf("schema version %d is newer than this binary supports (%d)", version, db.SchemaVersion)
	}
	if err := validateSchemaDefinitions(conn, version); err != nil {
		return err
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
			if optionalAuxTables[table] {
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
			if (c == "owner_token" || c == "lease_expires_at") && table == "idempotency_keys" {
				delete(want, c) // optional: older backups predate owner leases
				continue
			}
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
		ext := map[string]string{
			"image/jpeg": ".jpg", "image/png": ".png",
			"image/gif": ".gif", "image/webp": ".webp",
		}[mime]
		if ext == "" {
			rows.Close()
			return fmt.Errorf("photo %q has unsupported mime %q", filename, mime)
		}
		if !strings.HasSuffix(strings.ToLower(filename), ext) {
			rows.Close()
			return fmt.Errorf("photo %q extension does not match mime %q", filename, mime)
		}
		if size <= 0 || size > 10<<20 {
			rows.Close()
			return fmt.Errorf("photo %q has implausible size %d", filename, size)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if err := validateRestoredData(conn); err != nil {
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

// validateRestoredData checks row-level sanity the schema checks
// cannot: location cycles/depth, date parseability and ordering,
// token-hash shapes, per-item photo counts and session owners. A
// crafted or corrupt backup previously restored such rows and the
// server then served them (a location cycle, for example, breaks
// every hierarchy walk).
func validateRestoredData(conn *sql.DB) error {
	parse := func(s string) (time.Time, bool) {
		if t, err := time.Parse("2006-01-02", s); err == nil {
			return t, true
		}
		t, err := time.Parse(time.RFC3339, s)
		return t, err == nil
	}
	isHash := func(s string) bool {
		if len(s) != 64 {
			return false
		}
		for _, c := range s {
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return false
			}
		}
		return true
	}
	tableExists := func(name string) bool {
		var n int
		return conn.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n) == nil && n > 0
	}

	// Location parent chains: acyclic, depth <= 100 (the API bound).
	{
		rows, err := conn.Query(`SELECT id, parent_id FROM locations`)
		if err != nil {
			return err
		}
		parentOf := map[int64]int64{}
		var ids []int64
		for rows.Next() {
			var id int64
			var parent sql.NullInt64
			if err := rows.Scan(&id, &parent); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
			if parent.Valid {
				parentOf[id] = parent.Int64
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		depthOf := map[int64]int{}
		for _, id := range ids {
			seen := map[int64]bool{}
			cur, depth := id, 0
			for {
				if d, ok := depthOf[cur]; ok {
					depth += d
					break
				}
				if seen[cur] {
					return fmt.Errorf("location %d: parent chain contains a cycle", id)
				}
				seen[cur] = true
				parent, ok := parentOf[cur]
				if !ok {
					break
				}
				depth++
				if depth > 100 {
					return fmt.Errorf("location %d: parent chain too deep", id)
				}
				cur = parent
			}
			if depth > 100 {
				return fmt.Errorf("location %d: parent chain too deep", id)
			}
			depthOf[id] = depth
		}
	}

	// Item and loan dates parse and are ordered.
	{
		rows, err := conn.Query(`SELECT id, created_at, updated_at FROM items`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			var created, updated string
			if err := rows.Scan(&id, &created, &updated); err != nil {
				rows.Close()
				return err
			}
			c, ok1 := parse(created)
			u, ok2 := parse(updated)
			if !ok1 || !ok2 {
				rows.Close()
				return fmt.Errorf("item %d has unparseable created_at/updated_at", id)
			}
			if u.Before(c) {
				rows.Close()
				return fmt.Errorf("item %d updated_at is before created_at", id)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	{
		rows, err := conn.Query(`SELECT id, loaned_at, due_at, returned_at FROM loans`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			var loaned string
			var due, returned sql.NullString
			if err := rows.Scan(&id, &loaned, &due, &returned); err != nil {
				rows.Close()
				return err
			}
			l, ok := parse(loaned)
			if !ok {
				rows.Close()
				return fmt.Errorf("loan %d has unparseable loaned_at", id)
			}
			for _, f := range []struct {
				name string
				v    sql.NullString
			}{{"due_at", due}, {"returned_at", returned}} {
				if f.v.Valid {
					t, ok := parse(f.v.String)
					if !ok {
						rows.Close()
						return fmt.Errorf("loan %d has unparseable %s", id, f.name)
					}
					if t.Before(l) {
						rows.Close()
						return fmt.Errorf("loan %d %s is before loaned_at", id, f.name)
					}
				}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}

	// Per-item photo cap (the upload bound).
	{
		var itemID int64
		var n int
		err := conn.QueryRow(`SELECT item_id, COUNT(*) AS n FROM photos GROUP BY item_id HAVING n > 100 LIMIT 1`).Scan(&itemID, &n)
		if err == nil {
			return fmt.Errorf("item %d has %d photos, over the per-item cap", itemID, n)
		}
		if err != sql.ErrNoRows {
			return err
		}
	}

	// Settings shapes the server trusts.
	{
		rows, err := conn.Query(`SELECT key, value FROM settings`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var k, v string
			if err := rows.Scan(&k, &v); err != nil {
				rows.Close()
				return err
			}
			switch {
			case k == db.TokenHashKey && v != "" && !isHash(v):
				rows.Close()
				return fmt.Errorf("stored API token hash is malformed")
			case k == "sync_floor_seq" && v != "":
				if n, err := strconv.ParseInt(v, 10, 64); err != nil || n < 0 {
					rows.Close()
					return fmt.Errorf("sync_floor_seq setting is malformed")
				}
			case strings.HasSuffix(k, "_at") && v != "":
				if _, ok := parse(v); !ok {
					rows.Close()
					return fmt.Errorf("setting %s is not a valid timestamp", k)
				}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}

	if tableExists("household_users") {
		rows, err := conn.Query(`SELECT id, token_hash FROM household_users`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			var hash string
			if err := rows.Scan(&id, &hash); err != nil {
				rows.Close()
				return err
			}
			if !isHash(hash) {
				rows.Close()
				return fmt.Errorf("household user %d token hash is malformed", id)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	if tableExists("web_sessions") {
		rows, err := conn.Query(`SELECT user_id, expires_at FROM web_sessions`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var userID int64
			var expires string
			if err := rows.Scan(&userID, &expires); err != nil {
				rows.Close()
				return err
			}
			if _, ok := parse(expires); !ok {
				rows.Close()
				return fmt.Errorf("web session has unparseable expiry")
			}
			if userID < 0 {
				rows.Close()
				return fmt.Errorf("web session has negative user_id")
			}
			if userID > 0 && tableExists("household_users") {
				var n int
				if err := conn.QueryRow(`SELECT COUNT(*) FROM household_users WHERE id=?`, userID).Scan(&n); err != nil {
					rows.Close()
					return err
				}
				if n == 0 {
					rows.Close()
					return fmt.Errorf("web session references missing household user %d", userID)
				}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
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
	case "web_sessions":
		query = `PRAGMA table_info(web_sessions)`
	case "sync_changes":
		query = `PRAGMA table_info(sync_changes)`
	case "location_visibility":
		query = `PRAGMA table_info(location_visibility)`
	case "item_visibility":
		query = `PRAGMA table_info(item_visibility)`
	case "household_users":
		query = `PRAGMA table_info(household_users)`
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

// --- schema definition validation ---
//
// validateRestoredDB used to trust object *names*: a crafted backup
// could keep every expected name while changing what they mean —
// a trigger body that deletes rows on insert, a non-unique index
// squatting on idx_loans_one_active, a column retyped so values
// coerce, an extra UNIQUE constraint or CHECK that rejects future
// writes, an extra table/view. The checks below compare the actual
// definitions (column types/nullability/PK, foreign keys, CHECKs,
// index uniqueness/columns/partial predicates, trigger bodies)
// against the expected schema and reject anything else. Older
// backups stay acceptable: name_fold and the idempotency
// owner/lease columns are optional, idempotency_keys/crash_reports
// may be absent, and a version-1 FTS update trigger is allowed.

type colSpec struct {
	typ     string
	notNull bool
	pk      int
}

func col(typ string, notNull bool) colSpec { return colSpec{typ: typ, notNull: notNull} }
func pkCol(typ string, pk int) colSpec     { return colSpec{typ: typ, pk: pk} }

var expectedSchema = map[string]map[string]colSpec{
	"categories": {"id": pkCol("INTEGER", 1), "name": col("TEXT", true),
		"name_fold": col("TEXT", true), "icon": col("TEXT", true),
		"color": col("TEXT", true), "created_at": col("TEXT", true)},
	"locations": {"id": pkCol("INTEGER", 1), "name": col("TEXT", true),
		"parent_id": col("INTEGER", false), "notes": col("TEXT", true)},
	"items": {"id": pkCol("INTEGER", 1), "title": col("TEXT", true),
		"creator": col("TEXT", true), "category_id": col("INTEGER", false),
		"format": col("TEXT", true), "platform": col("TEXT", true),
		"condition": col("TEXT", true), "location_id": col("INTEGER", false),
		"barcode": col("TEXT", true), "isbn": col("TEXT", true),
		"purchase_price_cents": col("INTEGER", false),
		"purchase_date":        col("TEXT", true), "purchase_source": col("TEXT", true),
		"notes": col("TEXT", true), "rating": col("INTEGER", false),
		"created_at": col("TEXT", true), "updated_at": col("TEXT", true)},
	"tags": {"id": pkCol("INTEGER", 1), "name": col("TEXT", true),
		"name_fold": col("TEXT", true)},
	"item_tags": {"item_id": {typ: "INTEGER", notNull: true, pk: 1},
		"tag_id": {typ: "INTEGER", notNull: true, pk: 2}},
	"photos": {"id": pkCol("INTEGER", 1), "item_id": col("INTEGER", true),
		"filename": col("TEXT", true), "mime": col("TEXT", true),
		"size": col("INTEGER", true), "created_at": col("TEXT", true)},
	"loans": {"id": pkCol("INTEGER", 1), "item_id": col("INTEGER", true),
		"borrower": col("TEXT", true), "loaned_at": col("TEXT", true),
		"due_at": col("TEXT", false), "returned_at": col("TEXT", false),
		"notes": col("TEXT", true)},
	"settings": {"key": pkCol("TEXT", 1), "value": col("TEXT", true)},
	"idempotency_keys": {"key": {typ: "TEXT", notNull: true, pk: 1},
		"method":       {typ: "TEXT", notNull: true, pk: 2},
		"path":         {typ: "TEXT", notNull: true, pk: 3},
		"request_hash": col("TEXT", true), "status": col("INTEGER", true),
		"content_type": col("TEXT", true), "response_body": col("BLOB", false),
		"created_at": col("TEXT", true), "owner_token": col("TEXT", true),
		"lease_expires_at": col("TEXT", true)},
	"crash_reports": {"id": pkCol("INTEGER", 1),
		"client_report_id": col("TEXT", true), "occurred_at": col("TEXT", true),
		"created_at": col("TEXT", true), "app_version": col("TEXT", true),
		"android_version": col("TEXT", true), "device_model": col("TEXT", true),
		"exception_type": col("TEXT", true), "stack_trace": col("TEXT", true)},
	"household_users": {"id": pkCol("INTEGER", 1), "name": col("TEXT", true),
		"name_fold": col("TEXT", true), "token_hash": col("TEXT", true),
		"role": col("TEXT", true), "created_at": col("TEXT", true),
		"revoked_at": col("TEXT", true)},
	"item_visibility": {"item_id": pkCol("INTEGER", 1),
		"owner_id": col("INTEGER", false), "visibility": col("TEXT", true)},
	"location_visibility": {"location_id": pkCol("INTEGER", 1),
		"owner_id": col("INTEGER", false), "visibility": col("TEXT", true)},
	"sync_changes": {"seq": pkCol("INTEGER", 1), "entity": col("TEXT", true),
		"entity_id": col("INTEGER", true), "action": col("TEXT", true),
		"changed_at": col("TEXT", true)},
	"web_sessions": {"token_hash": pkCol("TEXT", 1),
		"user_id": col("INTEGER", true), "token_fingerprint": col("TEXT", true),
		"created_at": col("TEXT", true),
		"expires_at": col("TEXT", true)},
}

// optionalColumns may be absent in older backups (added later with
// defaults / by migration on first serve).
var optionalColumns = map[string]map[string]bool{
	"categories":       {"name_fold": true},
	"tags":             {"name_fold": true},
	"idempotency_keys": {"owner_token": true, "lease_expires_at": true},
}

var optionalTables = optionalAuxTables

// expectedFKs: "from->table.to:ON DELETE action" per table.
var expectedFKs = map[string][]string{
	"locations": {"parent_id->locations.id:SET NULL"},
	"items": {"category_id->categories.id:SET NULL",
		"location_id->locations.id:SET NULL"},
	"item_tags": {"item_id->items.id:CASCADE", "tag_id->tags.id:CASCADE"},
	"photos":    {"item_id->items.id:CASCADE"},
	"loans":     {"item_id->items.id:CASCADE"},
	"item_visibility": {"item_id->items.id:CASCADE",
		"owner_id->household_users.id:SET NULL"},
	"location_visibility": {"location_id->locations.id:CASCADE",
		"owner_id->household_users.id:SET NULL"},
}

// expectedChecks: substrings (normalised) that must appear, and the
// exact CHECK count, per table at the current schema version.
var expectedChecks = map[string]struct {
	count     int
	fragments []string
}{
	"categories":          {1, []string{"check(length(name)>0)"}},
	"locations":           {1, []string{"check(length(name)>0)"}},
	"tags":                {1, []string{"check(length(name)>0)"}},
	"items":               {3, []string{"check(length(title)>0)", "purchase_price_cents>=0", "rating>=0"}},
	"photos":              {2, []string{"check(length(filename)>0)", "check(size>0)"}},
	"loans":               {1, []string{"check(length(borrower)>0)"}},
	"crash_reports":       {1, []string{"check(length(stack_trace)>0)"}},
	"household_users":     {3, []string{"check(length(name)>0)", "check(length(token_hash)>0)", "role in('member','readonly')"}},
	"item_visibility":     {1, []string{"visibility in('shared','private')"}},
	"location_visibility": {1, []string{"visibility in('shared','private')"}},
	"sync_changes":        {2, []string{"check(length(entity)>0)", "action in('upsert','delete','reset')"}},
}

type indexSpec struct {
	table   string
	cols    string // comma-joined, in order
	unique  bool
	partial string // normalised WHERE fragment, "" if not partial
}

var expectedIndexes = map[string]indexSpec{
	"idx_items_category":             {"items", "category_id", false, ""},
	"idx_items_location":             {"items", "location_id", false, ""},
	"idx_items_barcode":              {"items", "barcode", false, ""},
	"idx_items_title":                {"items", "title,id", false, ""},
	"idx_items_created":              {"items", "created_at,id", false, ""},
	"idx_items_updated":              {"items", "updated_at,id", false, ""},
	"idx_item_tags_tag":              {"item_tags", "tag_id,item_id", false, ""},
	"idx_photos_item":                {"photos", "item_id,id", false, ""},
	"idx_locations_parent":           {"locations", "parent_id", false, ""},
	"idx_loans_item_active":          {"loans", "item_id,returned_at", false, ""},
	"idx_loans_active":               {"loans", "returned_at,loaned_at,id", false, ""},
	"idx_categories_name_fold":       {"categories", "name_fold", true, ""},
	"idx_tags_name_fold":             {"tags", "name_fold", true, ""},
	"idx_loans_one_active":           {"loans", "item_id", true, "where returned_at is null"},
	"idx_idempotency_created":        {"idempotency_keys", "created_at", false, ""},
	"idx_crash_reports_client_id":    {"crash_reports", "client_report_id", true, "where client_report_id<>''"},
	"idx_crash_reports_created":      {"crash_reports", "created_at,id", false, ""},
	"idx_household_users_name_fold":  {"household_users", "name_fold", true, ""},
	"idx_household_users_token_hash": {"household_users", "token_hash", true, ""},
	"idx_item_visibility_owner":      {"item_visibility", "owner_id,visibility", false, ""},
	"idx_location_visibility_owner":  {"location_visibility", "owner_id,visibility", false, ""},
	"idx_sync_changes_entity":        {"sync_changes", "entity,entity_id,seq", false, ""},
	"idx_web_sessions_expires":       {"web_sessions", "expires_at", false, ""},
	"idx_web_sessions_user":          {"web_sessions", "user_id,created_at", false, ""},
}

// normalizeSQL lowercases and removes whitespace around punctuation
// so definition comparison is not defeated by formatting.
func normalizeSQL(s string) string {
	s = strings.ToLower(strings.Join(strings.Fields(s), " "))
	for _, p := range []string{"(", ")", ",", ";", ">", "<", "="} {
		s = strings.ReplaceAll(s, " "+p, p)
		s = strings.ReplaceAll(s, p+" ", p)
	}
	return strings.TrimSuffix(s, ";")
}

func validateSchemaDefinitions(conn *sql.DB, version int) error {
	// Object inventory: no extra tables/views/triggers/indexes.
	rows, err := conn.Query(`SELECT type, name, tbl_name, COALESCE(sql,'') FROM sqlite_master`)
	if err != nil {
		return err
	}
	type object struct{ typ, name, tbl, sql string }
	var objects []object
	for rows.Next() {
		var o object
		if err := rows.Scan(&o.typ, &o.name, &o.tbl, &o.sql); err != nil {
			rows.Close()
			return err
		}
		objects = append(objects, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	allowedTables := map[string]bool{
		"items_fts": true, "items_fts_data": true, "items_fts_idx": true,
		"items_fts_docsize": true, "items_fts_config": true,
		"items_fts_content": true, "sqlite_sequence": true,
		"sqlite_stat1": true, "sqlite_stat4": true,
	}
	for t := range expectedSchema {
		allowedTables[t] = true
	}
	presentTables := map[string]bool{}
	tableSQL := map[string]string{}
	triggers := map[string]object{}
	for _, o := range objects {
		switch o.typ {
		case "table":
			if !allowedTables[o.name] {
				return fmt.Errorf("unexpected table %s in backup", o.name)
			}
			presentTables[o.name] = true
			tableSQL[o.name] = o.sql
		case "view":
			return fmt.Errorf("unexpected view %s in backup", o.name)
		case "trigger":
			triggers[o.name] = o
		case "index":
			if strings.HasPrefix(o.name, "sqlite_autoindex_") {
				continue // validated via index_list origin below
			}
			spec, ok := expectedIndexes[o.name]
			if !ok {
				return fmt.Errorf("unexpected index %s in backup", o.name)
			}
			if o.tbl != spec.table {
				return fmt.Errorf("index %s is on table %s, want %s", o.name, o.tbl, spec.table)
			}
			norm := normalizeSQL(o.sql)
			if spec.unique && !strings.HasPrefix(norm, "create unique index ") {
				return fmt.Errorf("index %s must be UNIQUE", o.name)
			}
			if !spec.unique && strings.HasPrefix(norm, "create unique index ") {
				return fmt.Errorf("index %s must not be UNIQUE", o.name)
			}
			if spec.partial != "" && !strings.Contains(norm, spec.partial) {
				return fmt.Errorf("index %s has wrong partial predicate", o.name)
			}
			if spec.partial == "" && strings.Contains(norm, " where ") {
				return fmt.Errorf("index %s must not be partial", o.name)
			}
			cols, err := indexColumns(conn, o.name)
			if err != nil {
				return err
			}
			if strings.Join(cols, ",") != spec.cols {
				return fmt.Errorf("index %s covers (%s), want (%s)", o.name, strings.Join(cols, ","), spec.cols)
			}
		default:
			return fmt.Errorf("unexpected %s %s in backup", o.typ, o.name)
		}
	}
	// Triggers: the three FTS triggers plus either none (older
	// backup) or the complete canonical delta-sync trigger set.
	if version >= 1 {
		if len(triggers) != 3 && len(triggers) != 3+len(db.SyncTriggerSQL) {
			return fmt.Errorf("backup has %d triggers, want the 3 FTS triggers plus optionally the %d sync triggers", len(triggers), len(db.SyncTriggerSQL))
		}
		canonical := map[string]string{}
		canonicalTable := map[string]string{}
		for _, stmt := range append(append([]string{}, db.FTSTriggerSQL...), db.SyncTriggerSQL...) {
			norm := normalizeSQL(stmt)
			// "create trigger <name> ..."
			parts := strings.SplitN(norm, " ", 4)
			canonical[parts[2]] = norm
			// "... on <table> begin ..." — record the table too.
			if i := strings.Index(norm, " on "); i >= 0 {
				rest := norm[i+4:]
				if j := strings.Index(rest, " "); j >= 0 {
					canonicalTable[parts[2]] = rest[:j]
				}
			}
		}
		for name, o := range triggers {
			want, ok := canonical[name]
			if !ok {
				return fmt.Errorf("unexpected trigger %s in backup", name)
			}
			if wantTbl := canonicalTable[name]; wantTbl != "" && o.tbl != wantTbl {
				return fmt.Errorf("trigger %s is on %s, want %s", name, o.tbl, wantTbl)
			}
			got := normalizeSQL(o.sql)
			if got == want {
				continue
			}
			// Version-1 databases have the unconditional update
			// trigger; migration upgrades it on first serve.
			if version < 2 && name == "items_fts_au" &&
				got == strings.Replace(want,
					"after update of title,creator,notes,barcode,isbn on items",
					"after update on items", 1) {
				continue
			}
			return fmt.Errorf("trigger %s definition does not match the expected trigger", name)
		}
	} else if len(triggers) > 0 {
		return fmt.Errorf("unexpected triggers in backup")
	}

	for table, wantCols := range expectedSchema {
		if !presentTables[table] {
			if optionalTables[table] {
				continue
			}
			return fmt.Errorf("missing table %s", table)
		}
		if err := validateTableDefinition(conn, table, wantCols, tableSQL[table], version); err != nil {
			return err
		}
	}
	return nil
}

func validateTableDefinition(conn *sql.DB, table string, wantCols map[string]colSpec, createSQL string, version int) error {
	norm := normalizeSQL(createSQL)
	if strings.Contains(norm, "without rowid") || strings.Contains(norm, " strict") {
		return fmt.Errorf("table %s uses WITHOUT ROWID/STRICT, which the server does not expect", table)
	}
	rows, err := conn.Query(`SELECT name, type, "notnull", pk, hidden FROM pragma_table_xinfo(?)`, table)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for rows.Next() {
		var name, typ string
		var notNull, pk, hidden int
		if err := rows.Scan(&name, &typ, &notNull, &pk, &hidden); err != nil {
			rows.Close()
			return err
		}
		if hidden != 0 {
			rows.Close()
			return fmt.Errorf("table %s column %s is generated/hidden", table, name)
		}
		want, ok := wantCols[name]
		if !ok {
			rows.Close()
			return fmt.Errorf("table %s has unexpected column %s", table, name)
		}
		seen[name] = true
		if !strings.EqualFold(typ, want.typ) {
			rows.Close()
			return fmt.Errorf("table %s column %s has type %q, want %s", table, name, typ, want.typ)
		}
		if pk != want.pk {
			rows.Close()
			return fmt.Errorf("table %s column %s pk=%d, want %d", table, name, pk, want.pk)
		}
		// PK columns report notnull=0 in SQLite unless declared
		// NOT NULL; only compare for non-PK columns.
		if want.pk == 0 && (notNull != 0) != want.notNull {
			rows.Close()
			return fmt.Errorf("table %s column %s notnull=%d, want %v", table, name, notNull, want.notNull)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for name := range wantCols {
		if !seen[name] && !optionalColumns[table][name] {
			// name_fold is required from schema v2.
			if !(name == "name_fold" && version < 2) {
				return fmt.Errorf("table %s is missing column %s", table, name)
			}
		}
	}
	// Foreign keys exactly as expected.
	fkRows, err := conn.Query(`SELECT "table", "from", "to", on_delete FROM pragma_foreign_key_list(?)`, table)
	if err != nil {
		return err
	}
	var gotFKs []string
	for fkRows.Next() {
		var refTable, from, to, onDelete string
		if err := fkRows.Scan(&refTable, &from, &to, &onDelete); err != nil {
			fkRows.Close()
			return err
		}
		gotFKs = append(gotFKs, from+"->"+refTable+"."+to+":"+strings.ToUpper(onDelete))
	}
	fkRows.Close()
	if err := fkRows.Err(); err != nil {
		return err
	}
	wantFKs := expectedFKs[table]
	if len(gotFKs) != len(wantFKs) {
		return fmt.Errorf("table %s has foreign keys %v, want %v", table, gotFKs, wantFKs)
	}
	wantSet := map[string]bool{}
	for _, fk := range wantFKs {
		wantSet[fk] = true
	}
	for _, fk := range gotFKs {
		if !wantSet[fk] {
			return fmt.Errorf("table %s has unexpected foreign key %s", table, fk)
		}
	}
	// No UNIQUE constraints baked into the table definition
	// (origin 'u' autoindexes): uniqueness lives in the named
	// indexes validated above. PK autoindexes are expected only
	// for composite/text PK tables.
	idxRows, err := conn.Query(`SELECT name, "unique", origin FROM pragma_index_list(?)`, table)
	if err != nil {
		return err
	}
	for idxRows.Next() {
		var name, origin string
		var unique int
		if err := idxRows.Scan(&name, &unique, &origin); err != nil {
			idxRows.Close()
			return err
		}
		if origin == "u" {
			idxRows.Close()
			return fmt.Errorf("table %s has an unexpected UNIQUE constraint (%s)", table, name)
		}
		if origin == "pk" && table != "settings" && table != "item_tags" && table != "idempotency_keys" && table != "web_sessions" {
			idxRows.Close()
			return fmt.Errorf("table %s has an unexpected primary-key index %s", table, name)
		}
	}
	idxRows.Close()
	if err := idxRows.Err(); err != nil {
		return err
	}
	// CHECK constraints: exact count and required fragments at the
	// current version; older versions may have fewer (items gained
	// price/rating checks in v2) but never extra crafted ones.
	checkCount := strings.Count(norm, "check(")
	if spec, ok := expectedChecks[table]; ok {
		if version >= 2 {
			if checkCount != spec.count {
				return fmt.Errorf("table %s has %d CHECK constraints, want %d", table, checkCount, spec.count)
			}
			for _, frag := range spec.fragments {
				if !strings.Contains(norm, frag) {
					return fmt.Errorf("table %s is missing expected CHECK %s", table, frag)
				}
			}
		} else if checkCount > spec.count {
			return fmt.Errorf("table %s has unexpected CHECK constraints", table)
		}
	} else if checkCount != 0 {
		return fmt.Errorf("table %s has unexpected CHECK constraints", table)
	}
	return nil
}

func indexColumns(conn *sql.DB, index string) ([]string, error) {
	rows, err := conn.Query(`SELECT name FROM pragma_index_info(?) ORDER BY seqno`, index)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var name sql.NullString
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		cols = append(cols, name.String)
	}
	return cols, rows.Err()
}

// SPDX-License-Identifier: GPL-3.0-only
// Command agentic is the single-binary inventory server.
//
// Usage:
//
//	agentic [serve] [--addr 127.0.0.1:8471] [--data-dir DIR]
//	agentic token [--data-dir DIR]        generate/rotate the API token
//	agentic backup <path> [--data-dir DIR]
//	agentic restore <path> [--data-dir DIR] [--force]
//	agentic version
//
// The server binds loopback by default. For LAN access (e.g. the
// Android app on your home network) opt in explicitly:
//
//	agentic serve --addr 0.0.0.0:8471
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
  agentic version

Environment:
  AGENTIC_TOKEN     overrides the stored API token
  AGENTIC_ADDR      listen address (flag --addr wins)
  AGENTIC_DATA_DIR  data directory (flag --data-dir wins)
`

func parseFlags(name string, args []string, withAddr bool) (config.Config, []string, error) {
	cfg := config.FromEnv()
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	if withAddr {
		fs.StringVar(&cfg.Addr, "addr", cfg.Addr, "listen address (use 0.0.0.0:8471 for LAN)")
	}
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "data directory")
	if err := fs.Parse(args); err != nil {
		return cfg, nil, err
	}
	return cfg, fs.Args(), nil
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
	if cfg.TokenEnvWeak() {
		log.Warn("AGENTIC_TOKEN is shorter than 16 characters and may be guessable; use a long random token")
	}
	if !cfg.AddrIsLoopback() {
		log.Warn("binding a non-loopback address: traffic is plain HTTP and the bearer token is the only authentication; only do this on a network you trust", "addr", cfg.Addr)
	}
	// Bind before opening/generating anything so a port clash fails
	// fast without side effects, and so the log line is truthful.
	listener, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.Addr, err)
	}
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

	srv := &api.Server{DB: conn, DataDir: cfg.DataDir, Version: Version, EnvToken: cfg.TokenEnv, Log: log}
	httpServer := &http.Server{
		Addr:              cfg.Addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// Generous enough for a 10 MB photo / 32 MB import on slow
		// home Wi-Fi; headers still time out quickly above.
		ReadTimeout:    120 * time.Second,
		WriteTimeout:   120 * time.Second,
		IdleTimeout:    120 * time.Second,
		MaxHeaderBytes: 1 << 20,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, 1)
	go func() {
		log.Info("agentic serving", "addr", listener.Addr().String(), "data_dir", cfg.DataDir, "version", Version)
		errCh <- httpServer.Serve(listener)
	}()
	select {
	case err := <-errCh:
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	case <-ctx.Done():
		log.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return httpServer.Shutdown(shutdownCtx)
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
	conn, err := db.Open(cfg.DataDir)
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
	conn, err := db.Open(cfg.DataDir)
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
	photosDir := filepath.Join(dataDir, "photos")
	entries, err := os.ReadDir(photosDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read photos directory: %w", err)
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue // skip dirs, symlinks, devices
		}
		if err := add(filepath.Join(photosDir, e.Name()), "photos/"+e.Name()); err != nil {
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
// made by `agentic backup`. The server must be stopped first. The
// backup is staged and validated (SQLite integrity + schema) before
// anything is moved; with --force the previous data directory is
// renamed aside, never deleted.
func restore(dataDir, src string, force bool) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", src)
	}
	if existing, err := os.Stat(filepath.Join(dataDir, "agentic.db")); err == nil && existing.Size() > 0 && !force {
		return fmt.Errorf("%s already contains a database; stop the server and re-run with --force to replace it (the old data is kept aside)", dataDir)
	}
	parent := filepath.Dir(dataDir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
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
	_ = os.Chmod(staging, 0o700)
	_ = os.Chmod(filepath.Join(staging, "agentic.db"), 0o600)

	aside := ""
	if _, err := os.Stat(dataDir); err == nil {
		aside = dataDir + ".pre-restore-" + time.Now().UTC().Format("20060102-150405")
		if err := os.Rename(dataDir, aside); err != nil {
			return fmt.Errorf("move existing data aside: %w", err)
		}
	}
	if err := os.Rename(staging, dataDir); err != nil {
		if aside != "" {
			_ = os.Rename(aside, dataDir) // best-effort rollback
		}
		return fmt.Errorf("install restored data: %w", err)
	}
	fmt.Println("Restored", src, "to", dataDir)
	if aside != "" {
		fmt.Println("Previous data kept at", aside)
	}
	fmt.Println("Note: the API token from the backup now applies. Start the server to use it.")
	return nil
}

// extractBackupTar unpacks only the entries `agentic backup` writes:
// agentic.db and photos/<name>. Anything else (absolute paths, ..,
// symlinks, devices, duplicates) is rejected.
func extractBackupTar(src, staging string) error {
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
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read backup archive: %w", err)
		}
		name := hdr.Name
		var dest string
		var limit int64
		switch {
		case name == "agentic.db":
			dest = filepath.Join(staging, "agentic.db")
			limit = 4 << 30
		case strings.HasPrefix(name, "photos/") && filepath.Base(name) == strings.TrimPrefix(name, "photos/") &&
			filepath.Base(name) != "." && filepath.Base(name) != "..":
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
	for _, table := range []string{"categories", "locations", "items", "tags", "photos", "loans", "settings"} {
		var n int
		if err := conn.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("missing table %s", table)
		}
	}
	rows, err := conn.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return fmt.Errorf("foreign key violations present")
	}
	return rows.Err()
}

// Command agentic is the single-binary inventory server.
//
// Usage:
//
//	agentic [serve] [--addr 127.0.0.1:8471] [--data-dir DIR]
//	agentic token [--data-dir DIR]        generate/rotate the API token
//	agentic backup <path> [--data-dir DIR]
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
	"flag"
	"fmt"
	"io"
	"log/slog"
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
	case "version", "--version", "-version":
		fmt.Println("agentic", Version)
	case "help", "--help", "-h":
		fmt.Fprint(os.Stderr, usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

const usage = `Usage:
  agentic [serve] [--addr 127.0.0.1:8471] [--data-dir DIR]
  agentic token [--data-dir DIR]
  agentic backup <path.db|path.tar.gz> [--data-dir DIR]
  agentic version

Environment:
  AGENTIC_TOKEN   overrides the stored API token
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
	conn, err := db.Open(cfg.DataDir)
	if err != nil {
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
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, 1)
	go func() {
		log.Info("agentic serving", "addr", cfg.Addr, "data_dir", cfg.DataDir, "version", Version)
		errCh <- httpServer.ListenAndServe()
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
	conn, err := db.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	defer conn.Close()
	return backup(conn, cfg.DataDir, dest)
}

// backup writes a consistent SQLite copy via VACUUM INTO. A .tar.gz
// destination also includes the photos directory.
func backup(conn *sql.DB, dataDir, dest string) error {
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("refusing to overwrite existing file %s", dest)
	}
	if dir := filepath.Dir(dest); dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	isTar := strings.HasSuffix(dest, ".tar.gz") || strings.HasSuffix(dest, ".tgz")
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
	if !isTar {
		fmt.Println("Backup written to", dest, "(database only; use a .tar.gz path to include photos)")
		return nil
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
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
		out.Close()
		return err
	}
	photosDir := filepath.Join(dataDir, "photos")
	entries, _ := os.ReadDir(photosDir)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if err := add(filepath.Join(photosDir, e.Name()), "photos/"+e.Name()); err != nil {
			out.Close()
			return err
		}
	}
	if err := tw.Close(); err != nil {
		out.Close()
		return err
	}
	if err := gz.Close(); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	fmt.Println("Backup written to", dest, "(database + photos)")
	return nil
}

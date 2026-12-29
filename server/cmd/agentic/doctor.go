// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Maisie-the-cat/agentic/server/internal/db"
)

// doctorCmd is a read-only production health check: it verifies the
// data directory, database integrity, photo files and token setup
// without starting the server or changing anything. Exit status is
// non-zero (via the returned error) when any check fails, so it can
// run from cron/monitoring.
func doctorCmd(args []string) error {
	cfg, rest, err := parseFlags("doctor", args, false)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("unexpected arguments: %v", rest)
	}
	// Shared data lock (excludes a concurrent restore) and a
	// genuinely read-only connection: doctor must not checkpoint
	// WAL or create files in the directory it inspects.
	lock, err := acquireSharedDataLock(cfg.DataDir)
	if err != nil {
		return err
	}
	defer lock.release()
	conn, err := db.OpenExistingReadOnly(cfg.DataDir)
	if err != nil {
		return err
	}
	defer conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	problems := 0
	check := func(name string, err error) {
		if err != nil {
			problems++
			fmt.Printf("FAIL %s: %v\n", name, err)
		} else {
			fmt.Printf("ok   %s\n", name)
		}
	}

	check("database ping", conn.PingContext(ctx))

	var integrity string
	err = conn.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&integrity)
	if err == nil && integrity != "ok" {
		err = fmt.Errorf("integrity_check: %s", integrity)
	}
	check("database integrity", err)

	var fkViolations int
	err = conn.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&fkViolations)
	if err == nil && fkViolations > 0 {
		err = fmt.Errorf("%d foreign-key violations", fkViolations)
	}
	check("foreign keys", err)

	// Full literal queries, selected from this fixed list: no SQL
	// text is ever assembled from parts.
	for _, table := range []struct{ name, countQuery string }{
		{"items", `SELECT COUNT(*) FROM items`},
		{"categories", `SELECT COUNT(*) FROM categories`},
		{"locations", `SELECT COUNT(*) FROM locations`},
		{"tags", `SELECT COUNT(*) FROM tags`},
		{"loans", `SELECT COUNT(*) FROM loans`},
		{"photos", `SELECT COUNT(*) FROM photos`},
	} {
		var n int
		err := conn.QueryRowContext(ctx, table.countQuery).Scan(&n)
		if err != nil {
			check("count "+table.name, err)
		} else {
			fmt.Printf("ok   %s: %d\n", table.name, n)
		}
	}

	// Every photo row must have its file, at the recorded size.
	rows, err := conn.QueryContext(ctx, `SELECT filename, size FROM photos`)
	if err != nil {
		check("photo files", err)
	} else {
		defer rows.Close()
		missing := 0
		for rows.Next() {
			var name string
			var size int64
			if err := rows.Scan(&name, &size); err != nil {
				missing++
				continue
			}
			info, err := os.Stat(filepath.Join(cfg.DataDir, "photos", filepath.Base(name)))
			if err != nil || info.Size() != size {
				missing++
			}
		}
		if err := rows.Err(); err != nil {
			check("photo files", err)
		} else if missing > 0 {
			check("photo files", fmt.Errorf("%d photo files missing or wrong size", missing))
		} else {
			check("photo files", nil)
		}
	}

	var tokenHash string
	err = conn.QueryRowContext(ctx,
		`SELECT value FROM settings WHERE key = ?`, db.TokenHashKey).Scan(&tokenHash)
	if os.Getenv("AGENTIC_TOKEN") != "" {
		fmt.Println("ok   API token: AGENTIC_TOKEN override set")
	} else if err != nil || tokenHash == "" {
		check("API token", fmt.Errorf("no token set; run `agentic token`"))
	} else {
		check("API token", nil)
	}

	if problems > 0 {
		return fmt.Errorf("doctor found %d problem(s)", problems)
	}
	fmt.Println("doctor: all checks passed")
	return nil
}

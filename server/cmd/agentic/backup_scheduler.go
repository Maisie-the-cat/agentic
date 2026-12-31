package main

// Automatic backups with retention and restore-testing, plus the
// household-user and verify-backup CLI commands.
//
// While serving, a scheduler goroutine checks hourly (and shortly
// after startup): if the last automatic backup is older than the
// configured interval it writes agentic-auto-<timestamp>.tar.gz to
// the backup directory (database + photos, via the same VACUUM INTO
// path as `agentic backup`), restore-tests it by extracting it to a
// staging directory and running the full restore validation
// (integrity, schema definitions, photo reconciliation) without
// touching live data, prunes old automatic backups beyond the
// retention count, prunes the delta-sync change log, and records
// the outcome in settings for GET /api/v1/backup-status. A restore
// test of the newest automatic backup also runs weekly even if no
// backup was due. Export reminders are surfaced through
// backup-status and a daily log warning; nothing is sent anywhere.

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Maisie-the-cat/agentic/server/internal/api"
	"github.com/Maisie-the-cat/agentic/server/internal/auth"
	"github.com/Maisie-the-cat/agentic/server/internal/config"
	"github.com/Maisie-the-cat/agentic/server/internal/db"
)

const autoBackupPrefix = "agentic-auto-"

func startBackupScheduler(ctx context.Context, conn *sql.DB, cfg config.Config,
	interval time.Duration, retain, exportReminderDays int, srv *api.Server, log *slog.Logger) {
	if interval <= 0 {
		// Backups off must not disable sync-log pruning, or the
		// delta-sync change log grows without bound.
		log.Info("automatic backups disabled (backup interval off); sync pruning still runs")
		go func() {
			timer := time.NewTimer(30 * time.Second)
			defer timer.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-timer.C:
				}
				if srv != nil {
					if _, err := srv.PruneSyncChanges(ctx, 180*24*time.Hour, 100_000); err != nil {
						log.Warn("sync change pruning failed", "err", err)
					}
				}
				timer.Reset(time.Hour)
			}
		}()
		return
	}
	backupDir := cfg.ResolvedBackupDir()
	log.Info("automatic backups enabled", "dir", backupDir, "interval", interval.String(), "retain", retain)
	go func() {
		// First check shortly after startup so a long-stopped server
		// backs up promptly, without delaying serving.
		timer := time.NewTimer(30 * time.Second)
		defer timer.Stop()
		var lastExportWarn time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			runBackupCheck(ctx, conn, cfg, interval, retain, srv, log)
			if time.Since(lastExportWarn) > 24*time.Hour {
				if warnIfExportStale(conn, exportReminderDays, log) {
					lastExportWarn = time.Now()
				}
			}
			checkEvery := time.Hour
			if interval < checkEvery {
				checkEvery = interval
			}
			timer.Reset(checkEvery)
		}
	}()
}

func settingTime(conn *sql.DB, key string) time.Time {
	v, _ := db.GetSetting(conn, key)
	t, _ := time.Parse(time.RFC3339, v)
	return t
}

func warnIfExportStale(conn *sql.DB, reminderDays int, log *slog.Logger) bool {
	last := settingTime(conn, "last_export_at")
	if last.IsZero() || time.Since(last) > time.Duration(reminderDays)*24*time.Hour {
		log.Warn("export reminder: no JSON/CSV export recorded recently; consider exporting a copy (GET /api/v1/export) in addition to backups",
			"last_export_at", last.Format(time.RFC3339), "reminder_days", reminderDays)
		return true
	}
	return false
}

// runBackupCheck performs one scheduler pass. It is a plain function
// (not only a goroutine body) so tests can drive it directly.
func runBackupCheck(ctx context.Context, conn *sql.DB, cfg config.Config,
	interval time.Duration, retain int, srv *api.Server, log *slog.Logger) {
	backupDir := cfg.ResolvedBackupDir()
	lastBackup := settingTime(conn, "last_backup_at")
	backupDue := lastBackup.IsZero() || time.Since(lastBackup) >= interval
	if backupDue {
		if err := runAutomaticBackup(conn, cfg.DataDir, backupDir, retain, log); err != nil {
			log.Error("automatic backup failed", "err", err)
			_ = db.SetSetting(conn, "last_backup_error", err.Error())
		} else {
			_ = db.SetSetting(conn, "last_backup_error", "")
		}
	} else if lastTest := settingTime(conn, "last_restore_test_at"); lastTest.IsZero() || time.Since(lastTest) >= 7*24*time.Hour {
		// Weekly restore test of the newest automatic backup even
		// when no new backup is due.
		path, _ := db.GetSetting(conn, "last_backup_path")
		if path != "" {
			if err := verifyBackupFile(path); err != nil {
				log.Error("backup restore test failed", "path", path, "err", err)
				_ = db.SetSetting(conn, "last_restore_test_error", err.Error())
			} else {
				log.Info("backup restore test passed", "path", path)
				_ = db.SetSetting(conn, "last_restore_test_at", time.Now().UTC().Format(time.RFC3339))
				_ = db.SetSetting(conn, "last_restore_test_error", "")
			}
		}
	}
	// Bound the delta-sync log (tombstones kept 180 days / 100k rows).
	if srv != nil {
		if _, err := srv.PruneSyncChanges(ctx, 180*24*time.Hour, 100_000); err != nil {
			log.Warn("sync change pruning failed", "err", err)
		}
	}
}

// runAutomaticBackup writes one automatic backup, restore-tests it,
// records settings, and applies retention.
func runAutomaticBackup(conn *sql.DB, dataDir, backupDir string, retain int, log *slog.Logger) error {
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return err
	}
	name := autoBackupPrefix + time.Now().UTC().Format("20060102-150405") + ".tar.gz"
	dest := filepath.Join(backupDir, name)
	if _, err := os.Stat(dest); err == nil {
		// Same-second collision (restart loop): make the name unique
		// rather than overwriting or failing.
		suffix, err := auth.RandomName(3)
		if err != nil {
			return err
		}
		dest = filepath.Join(backupDir, autoBackupPrefix+time.Now().UTC().Format("20060102-150405")+"-"+suffix+".tar.gz")
	}
	if err := backupInternal(conn, dataDir, dest, true); err != nil {
		return err
	}
	log.Info("automatic backup written", "path", dest)
	// Restore-test every automatic backup immediately, and only
	// record success after it passes: previously last_backup_at
	// was set before verification, so a failed restore test still
	// suppressed the next backup for a whole interval and
	// backup-status reported a fresh backup.
	if err := verifyBackupFile(dest); err != nil {
		_ = db.SetSetting(conn, "last_restore_test_error", err.Error())
		return fmt.Errorf("restore test of %s failed: %w", dest, err)
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)
	_ = db.SetSetting(conn, "last_backup_at", nowStr)
	_ = db.SetSetting(conn, "last_backup_path", dest)
	_ = db.SetSetting(conn, "last_restore_test_at", nowStr)
	_ = db.SetSetting(conn, "last_restore_test_error", "")
	log.Info("automatic backup restore test passed", "path", dest)
	return pruneAutomaticBackups(backupDir, retain, log)
}

// pruneAutomaticBackups keeps the newest `retain` automatic backups.
// Only regular files matching the automatic naming pattern are ever
// deleted; anything else in the directory is left alone.
func pruneAutomaticBackups(backupDir string, retain int, log *slog.Logger) error {
	if retain < 1 {
		retain = 1
	}
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		return err
	}
	type candidate struct {
		path string
		mod  time.Time
	}
	var backups []candidate
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), autoBackupPrefix) || !isTarPath(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue // never follow/delete symlinks or odd files
		}
		backups = append(backups, candidate{filepath.Join(backupDir, e.Name()), info.ModTime()})
	}
	sort.Slice(backups, func(i, j int) bool {
		if !backups[i].mod.Equal(backups[j].mod) {
			return backups[i].mod.After(backups[j].mod)
		}
		return backups[i].path > backups[j].path
	})
	for _, old := range backups[min(retain, len(backups)):] {
		if err := os.Remove(old.path); err != nil {
			return fmt.Errorf("prune old automatic backup %s: %w", old.path, err)
		}
		log.Info("pruned old automatic backup", "path", old.path)
	}
	return nil
}

// verifyBackupFile restore-tests a backup without touching live
// data: tar backups are extracted to a staging directory and put
// through the same validation a real restore performs (SQLite
// integrity, exact schema definitions, photo reconciliation).
func verifyBackupFile(path string) error {
	if isTarPath(path) {
		staging, err := os.MkdirTemp("", "agentic-verify-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(staging)
		if err := extractBackupTar(path, staging); err != nil {
			return err
		}
		dbPath := filepath.Join(staging, "agentic.db")
		if _, err := os.Stat(dbPath); err != nil {
			return fmt.Errorf("backup contains no agentic.db")
		}
		if err := validateRestoredDB(dbPath); err != nil {
			return err
		}
		if _, err := reconcileRestoredPhotos(staging); err != nil {
			return err
		}
		return nil
	}
	if _, err := os.Stat(path); err != nil {
		return err
	}
	return validateRestoredDB(path)
}

func verifyBackupCmd(args []string) error {
	fs := flag.NewFlagSet("verify-backup", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: agentic verify-backup <path.db|path.tar.gz>")
	}
	path := fs.Arg(0)
	if err := verifyBackupFile(path); err != nil {
		return fmt.Errorf("backup %s FAILED restore test: %w", path, err)
	}
	fmt.Println("Backup", path, "passed the restore test (integrity, schema and photo checks).")
	return nil
}

// --- household user CLI ---

func userCmd(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: agentic user add <name> [--role member|readonly] | list | rotate <name> | remove <name> [--data-dir DIR]")
	}
	sub, rest := args[0], args[1:]
	cfg := config.FromEnv()
	fs := flag.NewFlagSet("user "+sub, flag.ContinueOnError)
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "data directory")
	role := fs.String("role", "member", "household role: member or readonly")
	var positional []string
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
	if err := cfg.ValidateDataDir(); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "agentic.db")); err != nil {
		return fmt.Errorf("no agentic database at %s; check --data-dir (run `agentic serve` once to initialise)", filepath.Join(cfg.DataDir, "agentic.db"))
	}
	lock, err := acquireSharedDataLock(cfg.DataDir)
	if err != nil {
		return err
	}
	defer lock.release()
	// db.Open (not OpenExisting) so the household tables are created
	// on a pre-household database; existence was checked above so a
	// typo'd directory still fails instead of initialising fresh.
	conn, err := db.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	defer conn.Close()

	switch sub {
	case "list":
		if len(positional) != 0 {
			return fmt.Errorf("usage: agentic user list [--data-dir DIR]")
		}
		rows, err := conn.Query(`SELECT id,name,role,created_at,revoked_at FROM household_users ORDER BY name_fold LIMIT ?`, api.MaxHouseholdUsers+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		n := 0
		for rows.Next() {
			var id int64
			var name, userRole, created, revoked string
			if err := rows.Scan(&id, &name, &userRole, &created, &revoked); err != nil {
				return err
			}
			state := "active"
			if revoked != "" {
				state = "revoked " + revoked
			}
			if n == api.MaxHouseholdUsers {
				fmt.Fprintf(os.Stderr, "... truncated at %d users (over the household user limit; remove users to get back under it)\n", api.MaxHouseholdUsers)
				break
			}
			fmt.Printf("%d\t%s\t%s\t%s\t%s\n", id, name, userRole, created, state)
			n++
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if n == 0 {
			fmt.Fprintln(os.Stderr, "No household users. The admin token is the only credential.")
		}
		return nil
	case "add":
		if len(positional) != 1 {
			return fmt.Errorf("usage: agentic user add <name> [--role member|readonly] [--data-dir DIR]")
		}
		name := strings.TrimSpace(positional[0])
		userRole := strings.ToLower(strings.TrimSpace(*role))
		if name == "" || len([]rune(name)) > 100 {
			return fmt.Errorf("name must be 1-100 characters")
		}
		if userRole != "member" && userRole != "readonly" {
			return fmt.Errorf("role must be member or readonly")
		}
		token, err := auth.Generate()
		if err != nil {
			return err
		}
		// Same household cap as the API, count-and-insert in one
		// immediate transaction so the CLI cannot bypass or race it.
		tx, err := conn.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var userCount int
		if err := tx.QueryRow(
			`SELECT COUNT(*) FROM (SELECT 1 FROM household_users LIMIT ?)`, api.MaxHouseholdUsers).Scan(&userCount); err != nil {
			return err
		}
		if userCount >= api.MaxHouseholdUsers {
			return fmt.Errorf("household user limit reached (%d); remove a user before adding another", api.MaxHouseholdUsers)
		}
		if _, err := tx.Exec(`INSERT INTO household_users(name,name_fold,token_hash,role,created_at) VALUES(?,?,?,?,?)`,
			name, db.FoldName(name), auth.Hash(token), userRole, time.Now().UTC().Format(time.RFC3339)); err != nil {
			if strings.Contains(err.Error(), "UNIQUE constraint failed") {
				return fmt.Errorf("a household user named %q already exists", name)
			}
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		fmt.Println(token)
		fmt.Fprintf(os.Stderr, "Household user %q (%s) created. Token shown once; only its hash is stored.\n", name, userRole)
		return nil
	case "rotate", "remove":
		if len(positional) != 1 {
			return fmt.Errorf("usage: agentic user %s <name> [--data-dir DIR]", sub)
		}
		name := strings.TrimSpace(positional[0])
		var id int64
		err := conn.QueryRow(`SELECT id FROM household_users WHERE name_fold=?`, db.FoldName(name)).Scan(&id)
		if err == sql.ErrNoRows {
			return fmt.Errorf("no household user named %q", name)
		}
		if err != nil {
			return err
		}
		if sub == "rotate" {
			token, err := auth.Generate()
			if err != nil {
				return err
			}
			if _, err := conn.Exec(`UPDATE household_users SET token_hash=?, revoked_at='' WHERE id=?`,
				auth.Hash(token), id); err != nil {
				return err
			}
			_, _ = conn.Exec(`DELETE FROM web_sessions WHERE user_id=?`, id)
			fmt.Println(token)
			fmt.Fprintf(os.Stderr, "Token for %q rotated; the previous token no longer works.\n", name)
			return nil
		}
		tx, err := conn.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(
			`UPDATE items SET updated_at=CASE WHEN updated_at >= strftime('%Y-%m-%dT%H:%M:%SZ','now') THEN strftime('%Y-%m-%dT%H:%M:%SZ', updated_at, '+1 second') ELSE strftime('%Y-%m-%dT%H:%M:%SZ','now') END
			 WHERE id IN (SELECT item_id FROM item_visibility WHERE owner_id=?)`, id); err != nil {
			return err
		}
		for _, stmt := range []string{
			`UPDATE item_visibility SET owner_id=NULL WHERE owner_id=?`,
			`UPDATE location_visibility SET owner_id=NULL WHERE owner_id=?`,
			`DELETE FROM web_sessions WHERE user_id=?`,
		} {
			if _, err := tx.Exec(stmt, id); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM household_users WHERE id=?`, id); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Household user %q removed. Their private items/locations are now admin-only private, not shared.\n", name)
		return nil
	default:
		return fmt.Errorf("unknown user subcommand %q (want add, list, rotate or remove)", sub)
	}
}

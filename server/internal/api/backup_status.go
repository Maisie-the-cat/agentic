// Backup / export-reminder status.
//
// The automatic-backup scheduler (cmd/agentic) records its runs in
// the settings table: last_backup_at, last_backup_path,
// last_backup_error, last_restore_test_at, last_restore_test_error.
// Export records last_export_at. This endpoint turns those into due
// flags a client can surface as a reminder. The backup path and
// error strings (which can embed filesystem paths) are only shown
// to the admin; members see the timestamps and due flags.
package api

import (
	"net/http"
	"time"

	"github.com/Maisie-the-cat/agentic/server/internal/db"
)

func (s *Server) backupStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	get := func(key string) string {
		v, _ := db.GetSettingContext(ctx, s.DB, key)
		return v
	}
	interval := s.BackupInterval
	if interval <= 0 {
		interval = 24 * time.Hour
	}
	reminderDays := s.ExportReminderDays
	if reminderDays <= 0 {
		reminderDays = 30
	}
	nowT := time.Now().UTC()
	due := func(ts string, maxAge time.Duration) bool {
		if ts == "" {
			return true
		}
		parsed, err := time.Parse(time.RFC3339, ts)
		if err != nil {
			return true
		}
		return nowT.Sub(parsed) > maxAge
	}
	lastBackup := get("last_backup_at")
	lastRestoreTest := get("last_restore_test_at")
	lastExport := get("last_export_at")
	resp := map[string]any{
		"last_backup_at":          nilIfEmpty(lastBackup),
		"last_restore_test_at":    nilIfEmpty(lastRestoreTest),
		"last_export_at":          nilIfEmpty(lastExport),
		"backup_due":              due(lastBackup, interval),
		"restore_test_due":        due(lastRestoreTest, 7*24*time.Hour),
		"export_reminder_due":     due(lastExport, time.Duration(reminderDays)*24*time.Hour),
		"backup_interval_hours":   interval.Hours(),
		"export_reminder_days":    reminderDays,
		"last_backup_error":       nil,
		"last_restore_test_error": nil,
	}
	if principalFrom(ctx).Admin {
		resp["last_backup_path"] = nilIfEmpty(get("last_backup_path"))
		resp["last_backup_error"] = nilIfEmpty(get("last_backup_error"))
		resp["last_restore_test_error"] = nilIfEmpty(get("last_restore_test_error"))
	}
	writeJSON(w, 200, resp)
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

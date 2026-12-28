// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"path/filepath"
	"testing"

	"github.com/Maisie-the-cat/agentic/server/internal/db"
)

func TestDoctorPassesOnHealthyDataDirAndFailsOnMissing(t *testing.T) {
	dir := seedDataDir(t)
	conn, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetSetting(conn, db.TokenHashKey, "hash"); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if err := doctorCmd([]string{"--data-dir", dir}); err != nil {
		t.Fatalf("doctor on healthy dir: %v", err)
	}
	if err := doctorCmd([]string{"--data-dir", filepath.Join(t.TempDir(), "nope")}); err == nil {
		t.Fatal("doctor on missing dir should fail")
	}
}

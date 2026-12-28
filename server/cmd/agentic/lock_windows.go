//go:build windows

package main

import (
	"fmt"
	"os"
)

// Windows fallback: flock is unavailable, so the lock is the
// exclusive creation of the lock file. A crashed server leaves the
// file behind; the error tells the user how to clear it. (The
// supported deployment is macOS/Linux; this keeps Windows builds
// compiling with a weaker but explicit guard.)
type dataDirLock struct {
	path string
	f    *os.File
}

func acquireDataDirLock(lockPath string) (*dataDirLock, error) {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return nil, fmt.Errorf("data directory is in use by a running agentic server (or a restore); stop it first, and if no server is running delete %s", lockPath)
		}
		return nil, err
	}
	return &dataDirLock{path: lockPath, f: f}, nil
}

// acquireDataDirSharedLock is a no-op on Windows (no flock): the
// exclusive lock-file guard for serve/restore still applies, but
// token/backup/doctor cannot exclude a concurrent restore there.
func acquireDataDirSharedLock(lockPath string) (*dataDirLock, error) {
	return &dataDirLock{path: lockPath}, nil
}

func (l *dataDirLock) release() {
	if l == nil || l.f == nil {
		return
	}
	_ = l.f.Close()
	_ = os.Remove(l.path)
	l.f = nil
}

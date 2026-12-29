//go:build unix

package main

import (
	"fmt"
	"os"
	"syscall"
)

// dataDirLock is an advisory exclusive lock held by a running
// server (and by restore while it swaps directories), so restore
// cannot rename a live server's data directory out from under it
// and two servers cannot share one data directory. The lock file
// is a sibling of the data directory, not inside it, because
// restore renames the directory itself.
type dataDirLock struct {
	f *os.File
}

func acquireDataDirLock(lockPath string) (*dataDirLock, error) {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("data directory is in use by a running agentic server (or a restore); stop it first")
	}
	return &dataDirLock{f: f}, nil
}

// acquireDataDirSharedLock takes a shared lock: token rotation,
// backup and doctor hold it so restore (exclusive) cannot swap the
// data directory mid-operation, while still allowing the running
// server (which also holds it shared, plus its own exclusive
// server lock) to keep serving.
func acquireDataDirSharedLock(lockPath string) (*dataDirLock, error) {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("data directory is being restored; retry when the restore finishes")
	}
	return &dataDirLock{f: f}, nil
}

func (l *dataDirLock) release() {
	if l == nil || l.f == nil {
		return
	}
	_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	_ = l.f.Close()
	l.f = nil
}

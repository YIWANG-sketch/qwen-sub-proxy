//go:build unix

package creds

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// LockMethod reports how credential writes are serialized on this OS.
func LockMethod() string { return "flock" }

// WithFileLock runs fn while holding an exclusive lock on path+".lock".
// The lock file is opened with O_NOFOLLOW and mode 0600. A stale lock file
// is removed once; a live holder refreshes the modification time when it
// acquires the lock.
func WithFileLock(targetPath string, fn func() error) error {
	lockPath := targetPath + ".lock"
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return err
	}
	var held *os.File
	for attempt := 0; attempt < lockAttempts; attempt++ {
		fd, err := syscall.Open(lockPath, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return fmt.Errorf("credential lock: %w", err)
		}
		err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			held = os.NewFile(uintptr(fd), lockPath)
			_ = os.Chmod(lockPath, 0o600)
			now := time.Now()
			_ = os.Chtimes(lockPath, now, now)
			break
		}
		_ = syscall.Close(fd)
		if info, statErr := os.Stat(lockPath); statErr == nil && time.Since(info.ModTime()) > staleLockAge {
			_ = os.Remove(lockPath)
			continue
		}
		time.Sleep(lockRetryDelay)
	}
	if held == nil {
		return fmt.Errorf("credential lock: timed out")
	}
	defer func() {
		_ = syscall.Flock(int(held.Fd()), syscall.LOCK_UN)
		_ = held.Close()
	}()
	return fn()
}

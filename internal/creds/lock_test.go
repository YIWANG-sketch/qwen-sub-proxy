package creds

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFileLockSerializesWaiters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	order := make(chan int, 3)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := WithFileLock(path, func() error {
			order <- 1
			time.Sleep(150 * time.Millisecond)
			order <- 2
			return nil
		}); err != nil {
			t.Errorf("first lock: %v", err)
		}
	}()
	time.Sleep(30 * time.Millisecond)
	if err := WithFileLock(path, func() error {
		order <- 3
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	<-done
	var got []int
	for i := 0; i < 3; i++ {
		got = append(got, <-order)
	}
	if got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Fatalf("lock order = %v, want 1,2,3", got)
	}
	info, err := os.Stat(path + ".lock")
	if err != nil {
		if LockMethod() != "flock" {
			return
		}
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("lock permissions = %o, want 600", perm)
	}
}

func TestFileLockRejectsSymlink(t *testing.T) {
	if LockMethod() != "flock" {
		t.Skip("symlink rejection is part of the flock implementation")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "credentials.json")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "elsewhere"), path+".lock"); err != nil {
		t.Fatal(err)
	}
	err := WithFileLock(path, func() error { return nil })
	if err == nil {
		t.Fatal("lock followed a symlink")
	}
}

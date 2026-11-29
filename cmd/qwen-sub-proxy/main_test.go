package main

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestRequireLoopback(t *testing.T) {
	if err := requireLoopback("127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if err := requireLoopback("::1"); err != nil {
		t.Fatal(err)
	}
	if err := requireLoopback("localhost"); err != nil {
		t.Fatal(err)
	}
	if err := requireLoopback("0.0.0.0"); err == nil {
		t.Fatal("accepted a wildcard address")
	}
}

func TestWaitRetryFileIgnoresPastDeadline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "oauth-retry-after")
	past := time.Now().Add(-time.Minute).Unix()
	if err := os.WriteFile(path, []byte(strconv.FormatInt(past, 10)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := waitRetryFile(context.Background(), path); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("waited on a past deadline")
	}
	if err := waitRetryFile(context.Background(), filepath.Join(t.TempDir(), "missing")); err != nil {
		t.Fatal(err)
	}
}

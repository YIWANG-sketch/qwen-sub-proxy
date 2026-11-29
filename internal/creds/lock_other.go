//go:build !unix

package creds

import "sync"

// LockMethod reports how credential writes are serialized on this OS.
func LockMethod() string { return "in-process" }

// processLock is the fallback where flock is not available. Separate
// processes on those systems do not share the lock.
var processLock sync.Mutex

// WithFileLock runs fn while holding the in-process credential mutex.
func WithFileLock(targetPath string, fn func() error) error {
	processLock.Lock()
	defer processLock.Unlock()
	return fn()
}

package creds

import "time"

// Lock timings match the subscription credential lock used by Qwen Code:
// a lock older than a minute is stale, and a waiter retries for 35 seconds.
var (
	staleLockAge   = 60 * time.Second
	lockRetryDelay = 100 * time.Millisecond
)

const lockAttempts = 350

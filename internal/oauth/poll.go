package oauth

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// PollBackoff decides how long to wait before the next device-code poll.
// cont is false when the error should stop the login. 429 and 5xx lengthen
// the interval, up to 30 seconds, and honor Retry-After when it is present.
func PollBackoff(interval time.Duration, err error) (time.Duration, bool) {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	switch {
	case IsPending(err):
		return interval, true
	case IsSlowDown(err):
		return interval + 5*time.Second, true
	}
	var oauthErr *Error
	if errors.As(err, &oauthErr) && (oauthErr.Status == http.StatusTooManyRequests || oauthErr.Status >= 500) {
		if oauthErr.RetryAfter > 0 {
			return oauthErr.RetryAfter, true
		}
		next := interval * 2
		if next > 30*time.Second {
			next = 30 * time.Second
		}
		return next, true
	}
	return interval, false
}

func parseRetryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if sec, err := strconv.Atoi(value); err == nil && sec >= 0 {
		return time.Duration(sec) * time.Second
	}
	if when, err := http.ParseTime(value); err == nil {
		delay := time.Until(when)
		if delay < 0 {
			return 0
		}
		return delay
	}
	return 0
}

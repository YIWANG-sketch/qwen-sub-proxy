package oauth

import (
	"net/http"
	"testing"
	"time"
)

func TestPollBackoff(t *testing.T) {
	pending, cont := PollBackoff(5*time.Second, &Error{Code: "authorization_pending", Status: http.StatusBadRequest})
	if !cont || pending != 5*time.Second {
		t.Fatalf("pending = %s cont=%v", pending, cont)
	}
	slow, cont := PollBackoff(5*time.Second, &Error{Code: "slow_down", Status: http.StatusBadRequest})
	if !cont || slow != 10*time.Second {
		t.Fatalf("slow_down = %s cont=%v", slow, cont)
	}
	limited, cont := PollBackoff(8*time.Second, &Error{Status: http.StatusTooManyRequests, RetryAfter: 12 * time.Second})
	if !cont || limited != 12*time.Second {
		t.Fatalf("retry-after = %s cont=%v", limited, cont)
	}
	doubled, cont := PollBackoff(8*time.Second, &Error{Status: http.StatusServiceUnavailable})
	if !cont || doubled != 16*time.Second {
		t.Fatalf("5xx = %s cont=%v", doubled, cont)
	}
	capped, cont := PollBackoff(20*time.Second, &Error{Status: http.StatusBadGateway})
	if !cont || capped != 30*time.Second {
		t.Fatalf("cap = %s cont=%v", capped, cont)
	}
	if _, cont := PollBackoff(5*time.Second, &Error{Code: "access_denied", Status: http.StatusBadRequest}); cont {
		t.Fatal("access_denied continued")
	}
}

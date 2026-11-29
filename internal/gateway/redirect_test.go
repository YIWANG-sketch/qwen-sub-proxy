package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestRedirectDoesNotForwardAuthorization(t *testing.T) {
	var hits atomic.Int32
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Authorization") != "" {
			t.Errorf("second host received Authorization")
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer second.Close()

	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, second.URL+"/sink", http.StatusFound)
	}))
	defer first.Close()

	client := NewClient("qwen-sub-proxy/test")
	client.BaseURL = first.URL
	_, err := client.Do(context.Background(), http.MethodGet, "/models", "secret-token", nil)
	if !errors.Is(err, ErrRedirectDisabled) {
		t.Fatalf("err = %v, want ErrRedirectDisabled", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("redirect target hits = %d, want 0", hits.Load())
	}
}

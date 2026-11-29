package proxy

import (
	"context"
	"net/http"
	"strings"
	"time"

	"qwen-sub-proxy/internal/convert"
	"qwen-sub-proxy/internal/convert/cachectrl"
	"qwen-sub-proxy/internal/convert/chatnorm"
)

// handleChat forwards a chat completion request to the Qwen subscription
// gateway. The default mode copies the body unchanged, except a conflicting
// thinking_budget, which is lowered so it stays under the max token limit.
// Normalize only fills fields the client left out and then applies the same
// clamp. On an upstream 401 the access token is refreshed once and the
// request is replayed exactly once.
func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	status := http.StatusOK
	defer func() { s.logRequest(r, status, started) }()

	if r.Method != http.MethodPost {
		status = http.StatusMethodNotAllowed
		writeError(w, status, "invalid_request_error", "method_not_allowed", "only POST is supported")
		return
	}
	body, code, err := s.readBody(w, r)
	if err != nil {
		status = code
		if code == http.StatusRequestEntityTooLarge {
			writeError(w, status, "invalid_request_error", "request_too_large", "request body exceeds the configured limit")
			return
		}
		writeError(w, status, "invalid_request_error", "invalid_body", "cannot read request body")
		return
	}
	cur := s.settings()
	if cur.ChatMode == "normalize" {
		next, err := chatnorm.Apply(body, chatnorm.Options{
			InjectThinking:        cur.ThinkingInject,
			Effort:                cur.ThinkingEffort,
			ApplyOutputCap:        cur.ApplyOutputCap,
			AllowBudgetAboveLimit: !cur.ClampThinkingBudget,
		})
		if err != nil {
			status = s.writeAPIError(w, "chat", err)
			return
		}
		body = next
	} else if cur.ClampThinkingBudget {
		body = convert.ClampThinkingBudgetJSON(body)
	}
	body = cachectrl.Apply(body, cachectrl.Options{Mode: cur.CacheMode, TTL: cur.CacheTTL})

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	resp, err := s.doUpstream(ctx, http.MethodPost, "/chat/completions", body)
	if err != nil {
		status = s.writeUpstreamFailure(w, "chat", err)
		return
	}
	defer resp.Body.Close()
	status = resp.StatusCode
	s.relay(ctx, cancel, w, resp)
}

// copyHeader copies a single response header from the upstream response.
func copyHeader(dst, src http.Header, name string) {
	if value := src.Get(name); value != "" {
		dst.Set(name, value)
	}
}

// isEventStream reports whether the upstream response is an SSE stream.
func isEventStream(contentType string) bool {
	return strings.HasPrefix(contentType, "text/event-stream")
}

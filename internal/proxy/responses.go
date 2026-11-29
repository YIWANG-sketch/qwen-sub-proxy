package proxy

import (
	"context"
	"io"
	"net/http"
	"time"

	"qwen-sub-proxy/internal/convert/cachectrl"
	"qwen-sub-proxy/internal/convert/responses"
)

func (s *Server) handleResponses(w http.ResponseWriter, r *http.Request) {
	s.handleTranslated(w, r, "responses")
}

func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	s.handleTranslated(w, r, "messages")
}

func (s *Server) handleTranslated(w http.ResponseWriter, r *http.Request, route string) {
	started := time.Now()
	status := http.StatusOK
	defer func() { s.logRequest(r, status, started) }()

	if r.Method != http.MethodPost {
		status = http.StatusMethodNotAllowed
		s.writeRouteError(w, route, status, "invalid_request_error", "method_not_allowed", "only POST is supported")
		return
	}
	body, code, err := s.readBody(w, r)
	if err != nil {
		status = code
		if code == http.StatusRequestEntityTooLarge {
			s.writeRouteError(w, route, status, "invalid_request_error", "request_too_large", "request body exceeds the configured limit")
			return
		}
		s.writeRouteError(w, route, status, "invalid_request_error", "invalid_body", "cannot read request body")
		return
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if s.useNative(ctx, route, peekModel(body)) {
		resp, err := s.doUpstream(ctx, http.MethodPost, "/"+route, body)
		if err != nil {
			status = s.writeUpstreamFailure(w, route, err)
			return
		}
		defer resp.Body.Close()
		status = resp.StatusCode
		s.relay(ctx, cancel, w, resp)
		return
	}

	cur := s.settings()
	var chatBody []byte
	var model string
	var stream bool
	switch route {
	case "messages":
		prepared, err := responsesPrepareMessages(body, cur)
		if err != nil {
			status = s.writeAPIError(w, route, err)
			return
		}
		chatBody, model, stream = prepared.Body, prepared.Model, prepared.Stream
	default:
		prepared, err := responses.Prepare(body, responses.Options{
			InjectThinking:        cur.ThinkingInject,
			Effort:                cur.ThinkingEffort,
			ApplyOutputCap:        cur.ApplyOutputCap,
			AllowBudgetAboveLimit: !cur.ClampThinkingBudget,
		})
		if err != nil {
			status = s.writeAPIError(w, route, err)
			return
		}
		if prepared.IgnoredTruncation {
			s.debugf("ignored responses truncation field")
		}
		chatBody, model, stream = prepared.Body, prepared.Model, prepared.Stream
	}
	chatBody = cachectrl.Apply(chatBody, cachectrl.Options{Mode: cur.CacheMode, TTL: cur.CacheTTL})

	resp, err := s.doUpstream(ctx, http.MethodPost, "/chat/completions", chatBody)
	if err != nil {
		status = s.writeUpstreamFailure(w, route, err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		status = resp.StatusCode
		s.relay(ctx, cancel, w, resp)
		return
	}
	if isEventStream(resp.Header.Get("Content-Type")) || stream {
		status = http.StatusOK
		s.writeTranslatedStream(ctx, cancel, w, route, model, stream, resp)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, s.maxBody()))
	if err != nil {
		status = s.writeUpstreamFailure(w, route, err)
		return
	}
	var out []byte
	if route == "messages" {
		out, err = messagesFromChat(model, raw)
	} else {
		out, err = responses.FromChat(model, raw)
	}
	if err != nil {
		status = s.writeUpstreamFailure(w, route, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}

func (s *Server) writeTranslatedStream(ctx context.Context, cancel context.CancelFunc, w http.ResponseWriter, route, model string, wantStream bool, resp *http.Response) {
	if !isEventStream(resp.Header.Get("Content-Type")) {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, s.maxBody()))
		if err != nil {
			s.writeUpstreamFailure(w, route, err)
			return
		}
		if !wantStream {
			var out []byte
			if route == "messages" {
				out, err = messagesFromChat(model, raw)
			} else {
				out, err = responses.FromChat(model, raw)
			}
			if err != nil {
				s.writeUpstreamFailure(w, route, err)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(out)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		if route == "messages" {
			_ = messagesTranslateCompletion(w, model, raw)
		} else {
			_ = responses.TranslateCompletion(w, model, raw)
		}
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	body := io.Reader(resp.Body)
	cur := s.settings()
	stop := func() {}
	if cancel != nil && (cur.StreamIdleTimeout > 0 || cur.StreamMaxLifetime > 0) {
		counted := &countingReader{r: resp.Body}
		body = counted
		stop = watchStreamLimits(ctx, cancel, &counted.n, cur.StreamIdleTimeout, cur.StreamMaxLifetime)
	}
	defer stop()
	if route == "messages" {
		_ = messagesTranslateStream(w, model, body)
		return
	}
	_ = responses.TranslateStream(w, model, body)
}

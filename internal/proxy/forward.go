package proxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"qwen-sub-proxy/internal/gateway"
	"qwen-sub-proxy/internal/tokenmgr"
)

func (s *Server) maxBody() int64 {
	if n := s.settings().MaxBodyBytes; n > 0 {
		return n
	}
	if s.opts.MaxBodyBytes > 0 {
		return s.opts.MaxBodyBytes
	}
	return DefaultMaxBodyBytes
}

func (s *Server) modelTTL() time.Duration {
	if ttl := s.settings().ModelsCacheTTL; ttl > 0 {
		return ttl
	}
	if s.opts.ModelCacheTTL > 0 {
		return s.opts.ModelCacheTTL
	}
	return DefaultModelCacheTTL
}

func (s *Server) syncRuntime() {
	if s.opts.Current == nil {
		return
	}
	cur := s.opts.Current()
	if setter, ok := s.opts.Tokens.(interface{ SetLeeway(time.Duration) }); ok {
		setter.SetLeeway(cur.RefreshLeeway)
	}
	if s.opts.Gateway == nil {
		return
	}
	s.opts.Gateway.Apply(gateway.ApplyConfig{
		UserAgent:       cur.UserAgent,
		BaseURL:         cur.GatewayBaseURL,
		HeaderTimeout:   cur.HeaderTimeout,
		DialTimeout:     cur.DialTimeout,
		FollowRedirects: cur.FollowRedirects,
	})
}

func (s *Server) readBody(w http.ResponseWriter, r *http.Request) ([]byte, int, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.maxBody()))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, http.StatusRequestEntityTooLarge, err
		}
		return nil, http.StatusBadRequest, err
	}
	return body, 0, nil
}

// doUpstream performs one gateway call and, on 401, refreshes once when the
// rejected token is still the one stored. Nothing is written to the client.
func (s *Server) doUpstream(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	s.syncRuntime()
	token, err := s.opts.Tokens.AccessToken(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := s.opts.Gateway.Do(ctx, method, path, token, body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		return resp, nil
	}
	resp.Body.Close()
	newToken, err := s.opts.Tokens.ForceRefresh(ctx, token)
	if err != nil {
		return nil, err
	}
	return s.opts.Gateway.Do(ctx, method, path, newToken, body)
}

func (s *Server) relay(ctx context.Context, cancel context.CancelFunc, w http.ResponseWriter, resp *http.Response) {
	copyHeader(w.Header(), resp.Header, "Content-Type")
	copyHeader(w.Header(), resp.Header, "x-request-id")
	copyHeader(w.Header(), resp.Header, "x-gateway-request-id")
	copyHeader(w.Header(), resp.Header, "Retry-After")
	if isEventStream(resp.Header.Get("Content-Type")) {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(resp.StatusCode)
		cur := s.settings()
		streamBodyWatched(ctx, cancel, w, resp.Body, cur.StreamIdleTimeout, cur.StreamMaxLifetime)
		return
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (s *Server) writeUpstreamFailure(w http.ResponseWriter, route string, err error) int {
	if errors.Is(err, tokenmgr.ErrReauthentication) {
		s.writeRouteError(w, route, http.StatusUnauthorized, "authentication_error", "reauthentication_required", "run `qwen-sub-proxy login` again")
		return http.StatusUnauthorized
	}
	s.writeRouteError(w, route, http.StatusBadGateway, "upstream_error", "upstream_unreachable", "upstream request failed")
	return http.StatusBadGateway
}

type apiError interface {
	error
	HTTPStatus() int
	APICode() string
}

func (s *Server) writeAPIError(w http.ResponseWriter, route string, err error) int {
	status := http.StatusBadRequest
	code := "invalid_request_error"
	var api apiError
	if errors.As(err, &api) {
		if api.HTTPStatus() != 0 {
			status = api.HTTPStatus()
		}
		if api.APICode() != "" {
			code = api.APICode()
		}
	}
	message := "invalid request"
	if err != nil && err.Error() != "" {
		message = err.Error()
	}
	s.writeRouteError(w, route, status, "invalid_request_error", code, message)
	return status
}

func (s *Server) writeRouteError(w http.ResponseWriter, route string, status int, errType, code, message string) {
	if route == "messages" {
		kind := errType
		if status == http.StatusBadRequest {
			kind = "invalid_request_error"
		}
		writeAnthropicError(w, status, kind, message)
		return
	}
	writeError(w, status, errType, code, message)
}

func (s *Server) debugf(format string, args ...any) {
	if s.settings().LogLevel != "debug" {
		return
	}
	s.logger.Printf(format, args...)
}

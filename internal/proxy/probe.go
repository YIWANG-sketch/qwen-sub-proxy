package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
)

type probeCache struct {
	mu     sync.Mutex
	result map[string]bool
}

func newProbeCache() probeCache {
	return probeCache{result: map[string]bool{}}
}

func (p *probeCache) lookup(route, model string) (bool, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	native, ok := p.result[route+"\n"+model]
	return native, ok
}

func (p *probeCache) store(route, model string, native bool) {
	p.mu.Lock()
	p.result[route+"\n"+model] = native
	p.mu.Unlock()
}

func peekModel(body []byte) string {
	var head struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &head); err != nil {
		return ""
	}
	return head.Model
}

// useNative reports whether this request should be forwarded to the gateway
// in the caller's protocol. The default is conversion. Probe mode remembers
// a 2xx as native and a 400, 404 or 405 as conversion. 402 and 429 are not
// remembered and fall back to conversion for this request.
func (s *Server) useNative(ctx context.Context, route, model string) bool {
	mode := s.settings().ResponsesMode
	if route == "messages" {
		mode = s.settings().MessagesMode
	}
	if mode != "probe" || model == "" {
		return false
	}
	if native, ok := s.probes.lookup(route, model); ok {
		return native
	}
	native, definitive := s.probeOnce(ctx, route, model)
	if definitive {
		s.probes.store(route, model, native)
	}
	return native
}

func (s *Server) probeOnce(ctx context.Context, route, model string) (bool, bool) {
	var path, payload string
	switch route {
	case "messages":
		path = "/messages"
		payload = fmt.Sprintf(`{"model":%q,"max_tokens":1,"messages":[{"role":"user","content":"ping"}]}`, model)
	default:
		path = "/responses"
		payload = fmt.Sprintf(`{"model":%q,"input":"ping","max_output_tokens":1}`, model)
	}
	resp, err := s.doUpstream(ctx, http.MethodPost, path, []byte(payload))
	if err != nil || resp == nil {
		return false, false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated:
		return true, true
	case http.StatusBadRequest, http.StatusNotFound, http.StatusMethodNotAllowed:
		return false, true
	default:
		return false, false
	}
}

package proxy

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"qwen-sub-proxy/internal/gateway"
	"qwen-sub-proxy/internal/tokenmgr"
)

// catalogCache stores the gateway model catalog for a limited time and keeps
// the last good copy for stale-on-error responses.
type catalogCache struct {
	mu        sync.Mutex
	ttl       time.Duration
	catalog   *gateway.Catalog
	fetchedAt time.Time
}

func newCatalogCache(ttl time.Duration) *catalogCache {
	return &catalogCache{ttl: ttl}
}

// fresh returns the cached catalog when it is still within the TTL.
func (c *catalogCache) fresh() (*gateway.Catalog, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.catalog == nil {
		return nil, false
	}
	if time.Since(c.fetchedAt) > c.ttl {
		return nil, false
	}
	return c.catalog, true
}

// stale returns the last known catalog regardless of age.
func (c *catalogCache) stale() (*gateway.Catalog, time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.catalog, c.fetchedAt
}

func (c *catalogCache) setTTL(ttl time.Duration) {
	if ttl <= 0 {
		return
	}
	c.mu.Lock()
	c.ttl = ttl
	c.mu.Unlock()
}

// store replaces the cached catalog.
func (c *catalogCache) store(catalog *gateway.Catalog) {
	c.mu.Lock()
	c.catalog = catalog
	c.fetchedAt = time.Now()
	c.mu.Unlock()
}

// handleModels serves the gateway model catalog, preferring the cache.
func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	status := http.StatusOK
	defer func() { s.logRequest(r, status, started) }()

	if r.Method != http.MethodGet {
		status = http.StatusMethodNotAllowed
		writeError(w, status, "invalid_request_error", "method_not_allowed", "only GET is supported")
		return
	}
	s.catalog.setTTL(s.modelTTL())

	if catalog, ok := s.catalog.fresh(); ok {
		writeCatalog(w, catalog)
		return
	}

	token, err := s.opts.Tokens.AccessToken(r.Context())
	if err != nil {
		if errors.Is(err, tokenmgr.ErrReauthentication) {
			status = http.StatusUnauthorized
			writeError(w, status, "authentication_error", "reauthentication_required", "run `qwen-sub-proxy login` again")
			return
		}
		status = http.StatusBadGateway
		writeError(w, status, "upstream_error", "models_unavailable", "cannot fetch the model catalog")
		return
	}
	s.syncRuntime()
	catalog, err := s.opts.Gateway.Models(r.Context(), token)
	if gatewayStatus(err) == http.StatusUnauthorized {
		newToken, refreshErr := s.opts.Tokens.ForceRefresh(r.Context(), token)
		if refreshErr != nil {
			if errors.Is(refreshErr, tokenmgr.ErrReauthentication) {
				status = http.StatusUnauthorized
				writeError(w, status, "authentication_error", "reauthentication_required", "run `qwen-sub-proxy login` again")
				return
			}
			status = http.StatusBadGateway
			writeError(w, status, "upstream_error", "token_refresh_failed", "token refresh failed")
			return
		}
		catalog, err = s.opts.Gateway.Models(r.Context(), newToken)
	}
	if err == nil {
		s.catalog.store(catalog)
		writeCatalog(w, catalog)
		return
	}
	switch gatewayStatus(err) {
	case http.StatusForbidden:
		status = http.StatusForbidden
		writeError(w, status, "permission_error", "upstream_forbidden", "model catalog was rejected")
		return
	case http.StatusUnauthorized:
		status = http.StatusUnauthorized
		writeError(w, status, "authentication_error", "upstream_unauthorized", "model catalog rejected the access token")
		return
	}
	if stale, _ := s.catalog.stale(); stale != nil {
		writeCatalog(w, stale)
		return
	}
	status = http.StatusBadGateway
	writeError(w, status, "upstream_error", "models_unavailable", "cannot fetch the model catalog")
}

func gatewayStatus(err error) int {
	var status *gateway.StatusError
	if errors.As(err, &status) {
		return status.Status
	}
	return 0
}

func writeCatalog(w http.ResponseWriter, catalog *gateway.Catalog) {
	type item struct {
		ID                  string   `json:"id"`
		Object              string   `json:"object"`
		Created             int64    `json:"created"`
		OwnedBy             string   `json:"owned_by"`
		ContextWindowTokens int      `json:"context_window_tokens,omitempty"`
		InputModalities     []string `json:"input_modalities,omitempty"`
	}
	payload := struct {
		Object string `json:"object"`
		Data   []item `json:"data"`
	}{Object: "list"}
	if catalog != nil {
		for _, model := range catalog.Data {
			payload.Data = append(payload.Data, item{
				ID:                  model.ID,
				Object:              "model",
				Created:             model.Created,
				OwnedBy:             "qwen-subscription",
				ContextWindowTokens: model.ContextWindowTokens,
				InputModalities:     model.InputModalities,
			})
		}
	}
	if payload.Data == nil {
		payload.Data = []item{}
	}
	writeJSON(w, http.StatusOK, payload)
}

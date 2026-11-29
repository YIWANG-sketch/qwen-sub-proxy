// Package gateway talks to the OpenAI-compatible Qwen subscription gateway.
package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

// BaseURL is the OpenAI-compatible endpoint of the Qwen subscription.
const BaseURL = "https://api.qwen.ai/compatible-mode/v1"

// ErrRedirectDisabled is returned when the gateway answers with a redirect.
// The proxy does not follow it, so the bearer token stays on the original host.
var ErrRedirectDisabled = errors.New("qwen-sub-proxy: redirects are disabled")

// StatusError is a non-2xx response from the gateway. The body is omitted
// from Error so a log of the error cannot echo a credential.
type StatusError struct {
	Status int
}

func (e *StatusError) Error() string {
	if e == nil {
		return "qwen gateway: status 0"
	}
	return fmt.Sprintf("qwen gateway: status %d", e.Status)
}

// Model describes one entry of the gateway model catalog.
type Model struct {
	ID                  string   `json:"id"`
	InputModalities     []string `json:"input_modalities,omitempty"`
	ContextWindowTokens int      `json:"context_window_tokens,omitempty"`
	Created             int64    `json:"created,omitempty"`
}

// Catalog is the gateway model list.
type Catalog struct {
	Data []Model `json:"data"`
}

// ApplyConfig updates transport settings. Zero durations keep the previous
// value. An empty BaseURL leaves the current origin in place.
type ApplyConfig struct {
	UserAgent       string
	BaseURL         string
	HeaderTimeout   time.Duration
	DialTimeout     time.Duration
	FollowRedirects bool
}

// Client performs gateway requests.
type Client struct {
	mu       sync.Mutex
	HTTP     *http.Client
	UserAge  string
	BaseURL  string
	follow   bool
	applied  ApplyConfig
	dialKeep time.Duration
}

// NewClient returns a Client whose transport has no overall request timeout:
// chat completions may stream for minutes. Idle and header timeouts still
// apply so dead connections are detected. Redirects are disabled.
func NewClient(userAgent string) *Client {
	c := &Client{}
	c.Apply(ApplyConfig{
		UserAgent:       userAgent,
		HeaderTimeout:   120 * time.Second,
		DialTimeout:     10 * time.Second,
		FollowRedirects: false,
	})
	return c
}

// Apply installs transport settings. An unchanged config keeps the existing
// connection pool.
func (c *Client) Apply(cfg ApplyConfig) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cfg.UserAgent == "" {
		cfg.UserAgent = c.UserAge
	}
	if cfg.HeaderTimeout <= 0 {
		cfg.HeaderTimeout = c.applied.HeaderTimeout
	}
	if cfg.HeaderTimeout <= 0 {
		cfg.HeaderTimeout = 120 * time.Second
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = c.applied.DialTimeout
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = 10 * time.Second
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = c.BaseURL
	}
	prev := c.applied
	c.UserAge = cfg.UserAgent
	c.BaseURL = cfg.BaseURL
	c.follow = cfg.FollowRedirects
	c.applied = cfg
	if c.HTTP != nil && prev == cfg {
		return
	}
	c.HTTP = newHTTPClient(cfg)
	c.HTTP.CheckRedirect = c.checkRedirect
}

func newHTTPClient(cfg ApplyConfig) *http.Client {
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   cfg.DialTimeout,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: cfg.HeaderTimeout,
	}
	return &http.Client{Transport: transport}
}

func (c *Client) checkRedirect(req *http.Request, via []*http.Request) error {
	c.mu.Lock()
	follow := c.follow
	c.mu.Unlock()
	if !follow {
		return ErrRedirectDisabled
	}
	if len(via) >= 10 {
		return errors.New("qwen-sub-proxy: stopped after 10 redirects")
	}
	return nil
}

// Do sends a request to the gateway and returns the raw response so the
// caller can stream the body without buffering it.
func (c *Client) Do(ctx context.Context, method, path, accessToken string, body []byte) (*http.Response, error) {
	c.mu.Lock()
	httpClient := c.HTTP
	ua := c.UserAge
	base := c.BaseURL
	c.mu.Unlock()
	if base == "" {
		base = BaseURL
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", ua)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if accessToken != "" {
		req.Header.Set("Authorization", "Bearer "+accessToken)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			resp.Body.Close()
		}
		return nil, err
	}
	return resp, nil
}

// Models fetches the gateway model catalog.
func (c *Client) Models(ctx context.Context, accessToken string) (*Catalog, error) {
	resp, err := c.Do(ctx, http.MethodGet, "/models", accessToken, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &StatusError{Status: resp.StatusCode}
	}
	var catalog Catalog
	if err := json.Unmarshal(data, &catalog); err != nil {
		return nil, fmt.Errorf("qwen gateway: decode models: %w", err)
	}
	return &catalog, nil
}

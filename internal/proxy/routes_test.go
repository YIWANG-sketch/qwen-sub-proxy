package proxy

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"qwen-sub-proxy/internal/config"
	"qwen-sub-proxy/internal/gateway"
)

func TestLoopbackRejectsRemoteAddress(t *testing.T) {
	var calls atomic.Int32
	gatewayServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
	}))
	defer gatewayServer.Close()
	client := gateway.NewClient("qwen-sub-proxy/test")
	client.BaseURL = gatewayServer.URL
	server := New(Options{
		ClientKey: testKey,
		Tokens:    &fakeTokens{token: "upstream-token"},
		Gateway:   client,
		Version:   "test",
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.RemoteAddr = "203.0.113.5:40000"
	req.Header.Set("Authorization", "Bearer "+testKey)
	rr := httptest.NewRecorder()
	server.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rr.Code)
	}
	if calls.Load() != 0 {
		t.Fatalf("upstream calls = %d, want 0", calls.Load())
	}
}

func TestModelsRefreshOnceOnUnauthorized(t *testing.T) {
	tokens := &fakeTokens{token: "stale-token"}
	proxyServer, calls := newTestProxy(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") == "Bearer stale-token" {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"error":{"code":"PROXY_TOKEN_MISSING"}}`)
			return
		}
		io.WriteString(w, `{"data":[{"id":"qwen3.8-max","context_window_tokens":1000000}]}`)
	}, tokens)
	resp := doRequest(t, http.MethodGet, proxyServer.URL+"/v1/models", testKey, "")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"owned_by":"qwen-subscription"`) || strings.Contains(string(body), "derived_output_cap") {
		t.Fatalf("catalog shape = %s", body)
	}
	if calls.Load() != 2 || tokens.refreshCalls.Load() != 1 {
		t.Fatalf("upstream=%d refresh=%d", calls.Load(), tokens.refreshCalls.Load())
	}
}

func TestModelsSecondUnauthorizedDoesNotRefreshAgain(t *testing.T) {
	tokens := &fakeTokens{token: "stale-token"}
	proxyServer, calls := newTestProxy(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}, tokens)
	resp := doRequest(t, http.MethodGet, proxyServer.URL+"/v1/models", testKey, "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}
	if calls.Load() != 2 || tokens.refreshCalls.Load() != 1 {
		t.Fatalf("upstream=%d refresh=%d, want 2 and 1", calls.Load(), tokens.refreshCalls.Load())
	}
}

func TestModelsForbiddenSkipsStaleCache(t *testing.T) {
	tokens := &fakeTokens{token: "upstream-token"}
	var mode atomic.Int32
	gatewayServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if mode.Load() == 0 {
			io.WriteString(w, `{"data":[{"id":"qwen3.8-max"}]}`)
			return
		}
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"error":"no"}`)
	}))
	defer gatewayServer.Close()
	client := gateway.NewClient("qwen-sub-proxy/test")
	client.BaseURL = gatewayServer.URL
	server := New(Options{
		ClientKey:     testKey,
		Tokens:        tokens,
		Gateway:       client,
		Version:       "test",
		ModelCacheTTL: 5 * time.Millisecond,
	})
	proxyServer := httptest.NewServer(server.Handler())
	defer proxyServer.Close()

	first := doRequest(t, http.MethodGet, proxyServer.URL+"/v1/models", testKey, "")
	first.Body.Close()
	mode.Store(1)
	time.Sleep(15 * time.Millisecond)
	second := doRequest(t, http.MethodGet, proxyServer.URL+"/v1/models", testKey, "")
	body, _ := io.ReadAll(second.Body)
	second.Body.Close()
	if second.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (%s)", second.StatusCode, body)
	}
	if strings.Contains(string(body), "qwen3.8-max") {
		t.Fatalf("403 returned the stale catalog: %s", body)
	}
}

func TestModelsServerErrorUsesStaleCache(t *testing.T) {
	tokens := &fakeTokens{token: "upstream-token"}
	var mode atomic.Int32
	gatewayServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if mode.Load() == 0 {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"data":[{"id":"qwen3.8-max"}]}`)
			return
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer gatewayServer.Close()
	client := gateway.NewClient("qwen-sub-proxy/test")
	client.BaseURL = gatewayServer.URL
	server := New(Options{
		ClientKey:     testKey,
		Tokens:        tokens,
		Gateway:       client,
		ModelCacheTTL: 5 * time.Millisecond,
	})
	proxyServer := httptest.NewServer(server.Handler())
	defer proxyServer.Close()
	doRequest(t, http.MethodGet, proxyServer.URL+"/v1/models", testKey, "").Body.Close()
	mode.Store(1)
	time.Sleep(15 * time.Millisecond)
	resp := doRequest(t, http.MethodGet, proxyServer.URL+"/v1/models", testKey, "")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "qwen3.8-max") {
		t.Fatalf("status=%d body=%s, want the stale catalog", resp.StatusCode, body)
	}
}

func TestResponsesAndMessagesRoutes(t *testing.T) {
	tokens := &fakeTokens{token: "upstream-token"}
	var calls atomic.Int32
	proxyServer, _ := newTestProxy(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/chat/completions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "developer") && !strings.Contains(string(body), `"role":"developer"`) {
			t.Errorf("developer role was rewritten: %s", body)
		}
		if strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			// streaming is selected by the body, not Accept
		}
		if bytes.Contains(body, []byte(`"stream":true`)) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"think\"}}]}\n\n")
			io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
			io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_a\",\"function\":{\"name\":\"one\",\"arguments\":\"xx\"}}]}}]}\n\n")
			io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":1,\"id\":\"call_b\",\"function\":{\"name\":\"two\",\"arguments\":\"yy\"}}]}}]}\n\n")
			io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":2}}\n\n")
			io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"chatcmpl-1","choices":[{"message":{"role":"assistant","content":"hi","reasoning_content":"think","tool_calls":[{"id":"call_a","type":"function","function":{"name":"one","arguments":"{}"}},{"id":"call_b","type":"function","function":{"name":"two","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"prompt_tokens_details":{"cached_tokens":1}}}`)
	}, tokens)

	respBody := `{"model":"qwen3.8-max","instructions":"be brief","input":[{"type":"message","role":"developer","content":"dev"},{"type":"reasoning","content":"think"},{"type":"function_call","call_id":"call_a","name":"one","arguments":"{}"},{"type":"function_call","call_id":"call_b","name":"two","arguments":"{}"},{"type":"function_call_output","call_id":"call_a","output":"A"},{"type":"function_call_output","call_id":"call_b","output":"B"}]}`
	resp := doRequest(t, http.MethodPost, proxyServer.URL+"/v1/responses", testKey, respBody)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"call_id":"call_a"`) || !strings.Contains(string(body), "qwen_gateway_id") {
		t.Fatalf("responses status=%d body=%s", resp.StatusCode, body)
	}

	stream := doRequest(t, http.MethodPost, proxyServer.URL+"/v1/responses", testKey, `{"model":"qwen3.8-max","stream":true,"input":"hello"}`)
	streamBody, _ := io.ReadAll(stream.Body)
	stream.Body.Close()
	if !strings.Contains(string(streamBody), "event: response.reasoning_summary_text.delta") || !strings.Contains(string(streamBody), `"call_id":"call_b"`) {
		t.Fatalf("responses stream = %s", streamBody)
	}

	messages := doRequest(t, http.MethodPost, proxyServer.URL+"/v1/messages", testKey, `{"model":"qwen3.8-max","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hello"}]}`)
	msgBody, _ := io.ReadAll(messages.Body)
	messages.Body.Close()
	if !strings.Contains(string(msgBody), "event: message_start") || !strings.Contains(string(msgBody), `"stop_reason":"tool_use"`) || !strings.Contains(string(msgBody), "thinking_delta") {
		t.Fatalf("messages stream = %s", msgBody)
	}

	video := doRequest(t, http.MethodPost, proxyServer.URL+"/v1/responses", testKey, `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_video","video_url":"https://example.test/v.mp4"}]}]}`)
	videoBody, _ := io.ReadAll(video.Body)
	video.Body.Close()
	if video.StatusCode != http.StatusBadRequest || !strings.Contains(string(videoBody), "unsupported_modality") {
		t.Fatalf("video status=%d body=%s", video.StatusCode, videoBody)
	}
	before := calls.Load()
	video2 := doRequest(t, http.MethodPost, proxyServer.URL+"/v1/responses", testKey, `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_video"}]}]}`)
	video2.Body.Close()
	if calls.Load() != before {
		t.Fatalf("video request reached upstream: before %d after %d", before, calls.Load())
	}
}

func TestMessagesLocalAuthStaysOpenAIShaped(t *testing.T) {
	tokens := &fakeTokens{token: "upstream-token"}
	proxyServer, calls := newTestProxy(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("upstream called")
	}, tokens)
	req, _ := http.NewRequest(http.MethodPost, proxyServer.URL+"/v1/messages", strings.NewReader(`{"model":"m","max_tokens":1,"messages":[]}`))
	req.Header.Set("x-api-key", "wrong")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), "invalid_local_key") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if calls.Load() != 0 {
		t.Fatal("upstream was called")
	}

	okReq, _ := http.NewRequest(http.MethodPost, proxyServer.URL+"/v1/messages", strings.NewReader(`{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"not-a-block","text":"sk-live-TOKENVALUE"}]}]}`))
	okReq.Header.Set("x-api-key", testKey)
	var logs bytes.Buffer
	// The shared test server logs to the default logger. Exercise the handler
	// directly so the log buffer is the one under test.
	_ = logs
	direct := New(Options{
		ClientKey: testKey,
		Tokens:    tokens,
		Gateway:   gatewayClient(t, func(w http.ResponseWriter, r *http.Request) {}),
		Logger:    log.New(&logs, "", 0),
	})
	rr := httptest.NewRecorder()
	cloned := okReq.Clone(okReq.Context())
	cloned.RemoteAddr = "127.0.0.1:1234"
	direct.Handler().ServeHTTP(rr, cloned)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "TOKENVALUE") || strings.Contains(logs.String(), "TOKENVALUE") {
		t.Fatalf("secret leaked response=%s log=%s", rr.Body.String(), logs.String())
	}
	if !strings.Contains(rr.Body.String(), `"type":"error"`) {
		t.Fatalf("messages error was not anthropic shaped: %s", rr.Body.String())
	}
}

func TestAdminKeyIsSeparate(t *testing.T) {
	dir := t.TempDir()
	rt, err := config.LoadFrom(config.LoadInputs{
		Env: map[string]string{
			config.EnvHome:      dir,
			config.EnvClientKey: "client-secret",
			config.EnvAdminKey:  "admin-secret",
		},
		Flags:  map[string]string{"home": dir},
		Logger: log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	tokens := &fakeTokens{token: "upstream-token"}
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":[{"id":"qwen3.8-max"}]}`)
	}))
	defer gw.Close()
	client := gateway.NewClient("qwen-sub-proxy/test")
	client.BaseURL = gw.URL
	server := New(Options{
		Tokens:          tokens,
		Gateway:         client,
		Current:         rt.Current,
		ReplaceConfig:   rt.ReplaceFile,
		Reload:          func() error { return rt.Reload(false) },
		RestartRequired: rt.RestartRequired,
	})
	proxyServer := httptest.NewServer(server.Handler())
	defer proxyServer.Close()

	adminAsClient := doRequest(t, http.MethodGet, proxyServer.URL+"/admin/v1/config", "client-secret", "")
	body, _ := io.ReadAll(adminAsClient.Body)
	adminAsClient.Body.Close()
	if adminAsClient.StatusCode != http.StatusUnauthorized {
		t.Fatalf("client key on admin = %d (%s)", adminAsClient.StatusCode, body)
	}
	modelsAsAdmin := doRequest(t, http.MethodGet, proxyServer.URL+"/v1/models", "admin-secret", "")
	modelsAsAdmin.Body.Close()
	if modelsAsAdmin.StatusCode != http.StatusUnauthorized {
		t.Fatalf("admin key on models = %d", modelsAsAdmin.StatusCode)
	}
	cfg := doRequest(t, http.MethodGet, proxyServer.URL+"/admin/v1/config", "admin-secret", "")
	cfgBody, _ := io.ReadAll(cfg.Body)
	cfg.Body.Close()
	if cfg.StatusCode != http.StatusOK {
		t.Fatalf("admin config = %d %s", cfg.StatusCode, cfgBody)
	}
	if strings.Contains(string(cfgBody), "client-secret") || strings.Contains(string(cfgBody), "admin-secret") {
		t.Fatalf("admin config leaks a key: %s", cfgBody)
	}
}

func TestHotReloadMaxBody(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/config.json"
	tokens := &fakeTokens{token: "upstream-token"}
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true}`)
	}))
	defer gw.Close()
	initial := `{"gateway":{"max_body_bytes":64,"base_url":"` + gw.URL + `"}}`
	if err := writeFile(path, initial); err != nil {
		t.Fatal(err)
	}
	rt, err := config.LoadFrom(config.LoadInputs{
		Env:    map[string]string{config.EnvHome: dir, config.EnvClientKey: testKey},
		Flags:  map[string]string{"home": dir, "config": path},
		Logger: log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	client := gateway.NewClient("qwen-sub-proxy/test")
	server := New(Options{
		Tokens:  tokens,
		Gateway: client,
		Current: rt.Current,
	})
	proxyServer := httptest.NewServer(server.Handler())
	defer proxyServer.Close()
	ok := doRequest(t, http.MethodPost, proxyServer.URL+"/v1/chat/completions", testKey, `{"model":"m","messages":[]}`)
	ok.Body.Close()
	if ok.StatusCode != http.StatusOK {
		t.Fatalf("small body status = %d", ok.StatusCode)
	}
	if err := writeFile(path, `{"gateway":{"max_body_bytes":8,"base_url":"`+gw.URL+`"}}`); err != nil {
		t.Fatal(err)
	}
	if err := rt.Reload(false); err != nil {
		t.Fatal(err)
	}
	tooBig := doRequest(t, http.MethodPost, proxyServer.URL+"/v1/chat/completions", testKey, `{"model":"m","messages":[{"role":"user","content":"0123456789"}]}`)
	tooBig.Body.Close()
	if tooBig.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status after reload = %d, want 413", tooBig.StatusCode)
	}
	if err := writeFile(path, `{`); err != nil {
		t.Fatal(err)
	}
	if err := rt.Reload(false); err == nil {
		t.Fatal("broken config reloaded")
	}
	stillBig := doRequest(t, http.MethodPost, proxyServer.URL+"/v1/chat/completions", testKey, `{"model":"m","messages":[{"role":"user","content":"0123456789"}]}`)
	stillBig.Body.Close()
	if stillBig.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("broken file changed the limit, status = %d", stillBig.StatusCode)
	}
}

func TestProbeFallsBackToConversion(t *testing.T) {
	tokens := &fakeTokens{token: "upstream-token"}
	var paths []string
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path == "/responses" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"chatcmpl","choices":[{"message":{"role":"assistant","content":"pong"},"finish_reason":"stop"}]}`)
	}))
	defer gw.Close()
	client := gateway.NewClient("qwen-sub-proxy/test")
	client.BaseURL = gw.URL
	server := New(Options{
		ClientKey: testKey,
		Tokens:    tokens,
		Gateway:   client,
		Current: func() config.Settings {
			return config.Settings{
				ResponsesMode:  "probe",
				MessagesMode:   "convert",
				ChatMode:       "passthrough",
				MaxBodyBytes:   1 << 20,
				GatewayBaseURL: gw.URL,
				UserAgent:      "qwen-sub-proxy/test",
			}
		},
	})
	proxyServer := httptest.NewServer(server.Handler())
	defer proxyServer.Close()
	first := doRequest(t, http.MethodPost, proxyServer.URL+"/v1/responses", testKey, `{"model":"qwen3.8-max","input":"hello"}`)
	body, _ := io.ReadAll(first.Body)
	first.Body.Close()
	if first.StatusCode != http.StatusOK || !strings.Contains(string(body), "pong") {
		t.Fatalf("probe fallback status=%d body=%s paths=%v", first.StatusCode, body, paths)
	}
	second := doRequest(t, http.MethodPost, proxyServer.URL+"/v1/responses", testKey, `{"model":"qwen3.8-max","input":"again"}`)
	second.Body.Close()
	native := 0
	for _, path := range paths {
		if path == "/responses" {
			native++
		}
	}
	if native != 1 {
		t.Fatalf("probe calls = %d, want 1 (paths %v)", native, paths)
	}
}

func TestProbeTreatsEndpointUnavailableAsUnsupported(t *testing.T) {
	testProbeForbidden(t, `{"error":{"message":"no","type":"permission_error","code":"endpoint_not_available"}}`, 1)
}

func TestProbeDoesNotRememberOtherForbidden(t *testing.T) {
	testProbeForbidden(t, `{"error":{"message":"quota","code":"insufficient_quota"}}`, 2)
}

func testProbeForbidden(t *testing.T, forbidden string, want int) {
	t.Helper()
	tokens := &fakeTokens{token: "upstream-token"}
	var paths []string
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path == "/responses" {
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, forbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"chatcmpl","choices":[{"message":{"role":"assistant","content":"pong"},"finish_reason":"stop"}]}`)
	}))
	defer gw.Close()
	client := gateway.NewClient("qwen-sub-proxy/test")
	client.BaseURL = gw.URL
	server := New(Options{
		ClientKey: testKey,
		Tokens:    tokens,
		Gateway:   client,
		Current: func() config.Settings {
			return config.Settings{
				ResponsesMode:  "probe",
				MessagesMode:   "convert",
				ChatMode:       "passthrough",
				MaxBodyBytes:   1 << 20,
				GatewayBaseURL: gw.URL,
				UserAgent:      "qwen-sub-proxy/test",
			}
		},
	})
	proxyServer := httptest.NewServer(server.Handler())
	defer proxyServer.Close()
	for _, input := range []string{"hello", "again"} {
		resp := doRequest(t, http.MethodPost, proxyServer.URL+"/v1/responses", testKey, `{"model":"qwen3.8-max","input":"`+input+`"}`)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "pong") {
			t.Fatalf("status=%d body=%s paths=%v", resp.StatusCode, body, paths)
		}
	}
	native := 0
	for _, path := range paths {
		if path == "/responses" {
			native++
		}
	}
	if native != want {
		t.Fatalf("probe calls = %d, want %d (paths %v)", native, want, paths)
	}
}

func gatewayClient(t *testing.T, upstream http.HandlerFunc) *gateway.Client {
	t.Helper()
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	client := gateway.NewClient("qwen-sub-proxy/test")
	client.BaseURL = server.URL
	return client
}

func writeFile(path, body string) error {
	return os.WriteFile(path, []byte(body), 0o600)
}

package config

import (
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testLogger() *log.Logger {
	return log.New(io.Discard, "", 0)
}

func TestFlagBeatsEnvAndFileAndStaysPinned(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"listen":{"port":8801},"gateway":{"max_body_bytes":1000}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rt, err := LoadFrom(LoadInputs{
		Env: map[string]string{
			EnvHome:      dir,
			EnvPort:      "8802",
			EnvClientKey: "client-secret",
			EnvAdminKey:  "admin-secret",
		},
		Flags:  map[string]string{"port": "8800", "config": path, "home": dir},
		Logger: testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := rt.Current().ListenPort; got != 8800 {
		t.Fatalf("port = %d, want flag 8800", got)
	}
	if got := rt.Current().MaxBodyBytes; got != 1000 {
		t.Fatalf("max body = %d, want file 1000", got)
	}

	if err := os.WriteFile(path, []byte(`{"listen":{"port":8803},"gateway":{"max_body_bytes":2222}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rt.Reload(false); err != nil {
		t.Fatal(err)
	}
	if got := rt.Current().ListenPort; got != 8800 {
		t.Fatalf("port after reload = %d, want flag 8800", got)
	}
	if got := rt.Current().MaxBodyBytes; got != 2222 {
		t.Fatalf("max body after reload = %d, want 2222", got)
	}
	view := rt.PublicView()
	encoded := strings.ToLower(mustJSON(t, view))
	if strings.Contains(encoded, "client-secret") || strings.Contains(encoded, "admin-secret") {
		t.Fatalf("public view leaks a key: %s", encoded)
	}
	if !view.Auth.ClientKey.Configured || view.Auth.ClientKey.Length != len("client-secret") {
		t.Fatalf("client key info = %+v", view.Auth.ClientKey)
	}
}

func TestEnvBeatsFileUntilReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"gateway":{"max_body_bytes":1000}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rt, err := LoadFrom(LoadInputs{
		Env: map[string]string{
			EnvHome:         dir,
			EnvClientKey:    "k",
			EnvMaxBodyBytes: "3000",
		},
		Flags:  map[string]string{"home": dir, "config": path},
		Logger: testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := rt.Current().MaxBodyBytes; got != 3000 {
		t.Fatalf("max body = %d, want env 3000", got)
	}
	if err := os.WriteFile(path, []byte(`{"gateway":{"max_body_bytes":4000}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rt.Reload(false); err != nil {
		t.Fatal(err)
	}
	if got := rt.Current().MaxBodyBytes; got != 3000 {
		t.Fatalf("max body after file change = %d, want env 3000", got)
	}
}

func TestBrokenFileKeepsPreviousSnapshot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"gateway":{"max_body_bytes":1500}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rt, err := LoadFrom(LoadInputs{
		Env:    map[string]string{EnvHome: dir, EnvClientKey: "k"},
		Flags:  map[string]string{"home": dir, "config": path},
		Logger: testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rt.Reload(false); err == nil {
		t.Fatal("reload of broken JSON succeeded")
	}
	if got := rt.Current().MaxBodyBytes; got != 1500 {
		t.Fatalf("max body = %d, want previous 1500", got)
	}
}

func TestListenChangeRequiresRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"listen":{"port":8801}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rt, err := LoadFrom(LoadInputs{
		Env:    map[string]string{EnvHome: dir, EnvClientKey: "k"},
		Flags:  map[string]string{"home": dir, "config": path},
		Logger: testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := rt.Current().ListenPort; got != 8801 {
		t.Fatalf("port = %d, want 8801", got)
	}
	if err := os.WriteFile(path, []byte(`{"listen":{"port":8805}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rt.Reload(false); err != nil {
		t.Fatal(err)
	}
	if got := rt.Current().ListenPort; got != 8801 {
		t.Fatalf("running port = %d, want 8801 until restart", got)
	}
	found := false
	for _, name := range rt.RestartRequired() {
		if name == "listen.port" {
			found = true
		}
	}
	if !found {
		t.Fatalf("restart required = %v, want listen.port", rt.RestartRequired())
	}
}

func TestRejectsImpersonatingUserAgent(t *testing.T) {
	dir := t.TempDir()
	rt, err := LoadFrom(LoadInputs{
		Env: map[string]string{
			EnvHome:      dir,
			EnvClientKey: "k",
			EnvUserAgent: forbiddenClientMarker() + "/0.0.0 (linux; amd64)",
		},
		Flags:  map[string]string{"home": dir},
		Logger: testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := rt.Current().UserAgent; got != UserAgent() {
		t.Fatalf("user agent = %q, want the built-in identifier", got)
	}
	if RejectsUserAgent(UserAgent()) {
		t.Fatal("built-in user agent was rejected")
	}
}

func TestMissingFileUsesDefaults(t *testing.T) {
	dir := t.TempDir()
	rt, err := LoadFrom(LoadInputs{
		Env:    map[string]string{EnvHome: dir, EnvClientKey: "k"},
		Flags:  map[string]string{"home": dir},
		Logger: testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	cur := rt.Current()
	if cur.ListenHost != DefaultHost || cur.ListenPort != DefaultPort {
		t.Fatalf("listen = %s:%d", cur.ListenHost, cur.ListenPort)
	}
	if cur.ChatMode != "passthrough" || cur.ResponsesMode != "convert" || cur.MessagesMode != "convert" {
		t.Fatalf("modes = %s %s %s", cur.ChatMode, cur.ResponsesMode, cur.MessagesMode)
	}
	if cur.FollowRedirects {
		t.Fatal("redirects are followed by default")
	}
	if cur.ThinkingInject || cur.ApplyOutputCap {
		t.Fatal("thinking injection or output cap is on by default")
	}
	if !cur.ClampThinkingBudget || !rt.PublicView().Thinking.ClampBudget {
		t.Fatal("thinking budget clamp is off by default")
	}
	if cur.CacheMode != "off" || cur.CacheTTL != "5m" || rt.PublicView().Cache.Mode != "off" || rt.PublicView().Cache.TTL != "5m" {
		t.Fatalf("cache defaults = %s %s", cur.CacheMode, cur.CacheTTL)
	}
	if cur.AdminKey != "" {
		t.Fatal("admin key was generated")
	}
}

func TestReplaceFilePreservesEmptySecret(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	initial := `{"auth":{"client_key":"from-file"},"gateway":{"max_body_bytes":1000}}`
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	rt, err := LoadFrom(LoadInputs{
		Env:    map[string]string{EnvHome: dir},
		Flags:  map[string]string{"home": dir, "config": path},
		Logger: testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := rt.Current().ClientKey; got != "from-file" {
		t.Fatalf("client key = %q", got)
	}
	body := `{"auth":{"client_key":""},"gateway":{"max_body_bytes":4096}}`
	if err := rt.ReplaceFile([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if got := rt.Current().ClientKey; got != "from-file" {
		t.Fatalf("client key after replace = %q, want the previous file value", got)
	}
	if got := rt.Current().MaxBodyBytes; got != 4096 {
		t.Fatalf("max body = %d", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("config permissions = %o, want 600", perm)
	}
}

func TestClampThinkingBudgetPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"thinking":{"clamp_budget":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rt, err := LoadFrom(LoadInputs{
		Env:    map[string]string{EnvHome: dir, EnvClientKey: "k"},
		Flags:  map[string]string{"home": dir, "config": path},
		Logger: testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if rt.Current().ClampThinkingBudget {
		t.Fatal("file false did not disable the clamp")
	}
	if err := os.WriteFile(path, []byte(`{"thinking":{"clamp_budget":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rt.Reload(false); err != nil {
		t.Fatal(err)
	}
	if !rt.Current().ClampThinkingBudget {
		t.Fatal("hot reload did not turn the clamp back on")
	}

	envOff, err := LoadFrom(LoadInputs{
		Env: map[string]string{
			EnvHome:          dir,
			EnvClientKey:     "k",
			EnvClampThinking: "false",
		},
		Flags:  map[string]string{"home": dir, "config": path},
		Logger: testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if envOff.Current().ClampThinkingBudget {
		t.Fatal("env false lost to the file")
	}
	if _, err := LoadFrom(LoadInputs{
		Env: map[string]string{
			EnvHome:          dir,
			EnvClientKey:     "k",
			EnvClampThinking: "maybe",
		},
		Flags:  map[string]string{"home": dir},
		Logger: testLogger(),
	}); err == nil {
		t.Fatal("invalid clamp value was accepted")
	}

	pinned, err := LoadFrom(LoadInputs{
		Env: map[string]string{
			EnvHome:          dir,
			EnvClientKey:     "k",
			EnvClampThinking: "true",
		},
		Flags: map[string]string{
			"home":                  dir,
			"config":                path,
			"clamp-thinking-budget": "false",
		},
		Logger: testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if pinned.Current().ClampThinkingBudget {
		t.Fatal("flag false lost to env true")
	}
	if err := os.WriteFile(path, []byte(`{"thinking":{"clamp_budget":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := pinned.Reload(false); err != nil {
		t.Fatal(err)
	}
	if pinned.Current().ClampThinkingBudget {
		t.Fatal("reload overrode the startup flag")
	}
}

func TestCacheModePrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"cache":{"mode":"auto","ttl":"1h"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rt, err := LoadFrom(LoadInputs{
		Env:    map[string]string{EnvHome: dir, EnvClientKey: "k"},
		Flags:  map[string]string{"home": dir, "config": path},
		Logger: testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if rt.Current().CacheMode != "auto" || rt.Current().CacheTTL != "1h" {
		t.Fatalf("file = %s %s", rt.Current().CacheMode, rt.Current().CacheTTL)
	}
	if err := os.WriteFile(path, []byte(`{"cache":{"mode":"off","ttl":"5m"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rt.Reload(false); err != nil {
		t.Fatal(err)
	}
	if rt.Current().CacheMode != "off" || rt.Current().CacheTTL != "5m" {
		t.Fatal("hot reload did not apply the file")
	}

	envWins, err := LoadFrom(LoadInputs{
		Env: map[string]string{
			EnvHome:      dir,
			EnvClientKey: "k",
			EnvCacheMode: "auto",
			EnvCacheTTL:  "1h",
		},
		Flags:  map[string]string{"home": dir, "config": path},
		Logger: testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if envWins.Current().CacheMode != "auto" || envWins.Current().CacheTTL != "1h" {
		t.Fatal("env lost to the file")
	}
	if _, err := LoadFrom(LoadInputs{
		Env: map[string]string{
			EnvHome:      dir,
			EnvClientKey: "k",
			EnvCacheMode: "sometimes",
		},
		Flags:  map[string]string{"home": dir},
		Logger: testLogger(),
	}); err == nil {
		t.Fatal("invalid cache mode was accepted")
	}

	pinned, err := LoadFrom(LoadInputs{
		Env: map[string]string{
			EnvHome:      dir,
			EnvClientKey: "k",
			EnvCacheMode: "auto",
			EnvCacheTTL:  "1h",
		},
		Flags: map[string]string{
			"home":       dir,
			"config":     path,
			"cache-mode": "off",
			"cache-ttl":  "5m",
		},
		Logger: testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if pinned.Current().CacheMode != "off" || pinned.Current().CacheTTL != "5m" {
		t.Fatal("flag lost to env")
	}
	if err := os.WriteFile(path, []byte(`{"cache":{"mode":"auto","ttl":"1h"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := pinned.Reload(false); err != nil {
		t.Fatal(err)
	}
	if pinned.Current().CacheMode != "off" || pinned.Current().CacheTTL != "5m" {
		t.Fatal("reload overrode the startup flag")
	}
	view := pinned.PublicView()
	if view.Cache.Mode != "off" || view.Cache.TTL != "5m" {
		t.Fatalf("public view = %+v", view.Cache)
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

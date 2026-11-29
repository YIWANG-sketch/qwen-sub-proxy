package chatnorm

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNormalizeKeepsRolesAndExistingThinking(t *testing.T) {
	body := []byte(`{
		"model":"qwen3.8-max",
		"stream":true,
		"enable_thinking":false,
		"messages":[
			{"role":"system","content":"s"},
			{"role":"developer","content":"d1"},
			{"role":"developer","content":"d2"}
		]
	}`)
	out, err := Apply(body, Options{InjectThinking: true, Effort: "medium", ApplyOutputCap: true})
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		t.Fatal(err)
	}
	if root["enable_thinking"] != false {
		t.Fatalf("enable_thinking = %v, want false", root["enable_thinking"])
	}
	if _, ok := root["thinking_budget"]; ok {
		t.Fatal("thinking_budget was injected over an explicit enable_thinking")
	}
	opts, _ := root["stream_options"].(map[string]any)
	if opts["include_usage"] != true {
		t.Fatalf("stream_options = %v", root["stream_options"])
	}
	if root["max_tokens"] != float64(65536) {
		t.Fatalf("max_tokens = %v, want 65536", root["max_tokens"])
	}
	messages, _ := root["messages"].([]any)
	var roles []string
	for _, item := range messages {
		msg := item.(map[string]any)
		roles = append(roles, msg["role"].(string))
	}
	if strings.Join(roles, ",") != "system,developer,developer" {
		t.Fatalf("roles = %v", roles)
	}
}

func TestNormalizeRejectsUnknownRole(t *testing.T) {
	_, err := Apply([]byte(`{"model":"m","messages":[{"role":"critic","content":"x"}]}`), Options{})
	api, ok := err.(*Error)
	if !ok || api.Code != "unknown_role" {
		t.Fatalf("err = %v", err)
	}
}

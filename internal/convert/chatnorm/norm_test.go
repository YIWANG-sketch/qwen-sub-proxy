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

func TestNormalizeClampsQwen4HighAgainstClientCap(t *testing.T) {
	body := []byte(`{"model":"qwen4-max","max_completion_tokens":64000,"messages":[{"role":"user","content":"hi"}]}`)
	out, err := Apply(body, Options{InjectThinking: true, Effort: "high"})
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		t.Fatal(err)
	}
	if root["enable_thinking"] != true {
		t.Fatalf("enable_thinking = %v", root["enable_thinking"])
	}
	if root["thinking_budget"] != float64(63999) {
		t.Fatalf("thinking_budget = %v, want 63999", root["thinking_budget"])
	}
	if root["max_completion_tokens"] != float64(64000) {
		t.Fatalf("max_completion_tokens = %v, want 64000", root["max_completion_tokens"])
	}
	if _, ok := root["max_tokens"]; ok {
		t.Fatal("max_tokens was invented")
	}
}

func TestNormalizeClampsInjectedCapWhenItEqualsBudget(t *testing.T) {
	body := []byte(`{"model":"qwen4-max","messages":[{"role":"user","content":"hi"}]}`)
	out, err := Apply(body, Options{InjectThinking: true, Effort: "xhigh", ApplyOutputCap: true})
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		t.Fatal(err)
	}
	if root["thinking_budget"] != float64(262143) || root["max_tokens"] != float64(262144) {
		t.Fatalf("budget/max = %v %v", root["thinking_budget"], root["max_tokens"])
	}
}

func TestNormalizeLeavesFittingBudget(t *testing.T) {
	body := []byte(`{"model":"qwen3.8-max","messages":[{"role":"user","content":"hi"}]}`)
	out, err := Apply(body, Options{InjectThinking: true, Effort: "medium", ApplyOutputCap: true})
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		t.Fatal(err)
	}
	if root["thinking_budget"] != float64(16384) || root["max_tokens"] != float64(65536) {
		t.Fatalf("budget/max = %v %v", root["thinking_budget"], root["max_tokens"])
	}
}

func TestNormalizeCanKeepOversizedBudget(t *testing.T) {
	body := []byte(`{"model":"qwen4-max","max_completion_tokens":64000,"thinking_budget":131072,"messages":[]}`)
	out, err := Apply(body, Options{AllowBudgetAboveLimit: true})
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		t.Fatal(err)
	}
	if root["thinking_budget"] != float64(131072) || root["max_completion_tokens"] != float64(64000) {
		t.Fatalf("body = %s", out)
	}
}

func TestNormalizeDoesNotMapReasoningEffort(t *testing.T) {
	body := []byte(`{"model":"qwen4-max","reasoning_effort":"high","max_completion_tokens":64000,"messages":[]}`)
	out, err := Apply(body, Options{})
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(out, &root); err != nil {
		t.Fatal(err)
	}
	if _, ok := root["thinking_budget"]; ok {
		t.Fatalf("thinking_budget injected from reasoning_effort: %s", out)
	}
}

func TestNormalizeLeavesUntouchedBodyIntact(t *testing.T) {
	body := []byte("{\n  \"model\": \"m\", \"messages\": [{\"role\": \"user\", \"content\": \"a<b\"}], \"tools\": [{\"type\":\"function\",\"function\":{\"parameters\":{\"z\":1,\"a\":2},\"name\":\"t\"}}]\n}")
	out, err := Apply(body, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != string(body) {
		t.Fatalf("rewrote an untouched body:\n%s", out)
	}
}

func TestNormalizeKeepsKeyOrderWhenItAddsFields(t *testing.T) {
	body := []byte(`{"tools":[{"type":"function","function":{"parameters":{"z":1,"a":2},"name":"t"}}],"model":"m","stream":true,"messages":[{"role":"user","content":"a<b"}]}`)
	out, err := Apply(body, Options{})
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	if !strings.Contains(text, `"z":1,"a":2`) || strings.Contains(text, `\u003c`) {
		t.Fatalf("nested order or text changed: %s", text)
	}
	if strings.Index(text, `"tools"`) > strings.Index(text, `"model"`) {
		t.Fatalf("top-level keys were sorted: %s", text)
	}
	if !strings.Contains(text, `"include_usage":true`) {
		t.Fatalf("stream_options missing: %s", text)
	}
}

func TestNormalizeRejectsUnknownRole(t *testing.T) {
	_, err := Apply([]byte(`{"model":"m","messages":[{"role":"critic","content":"x"}]}`), Options{})
	api, ok := err.(*Error)
	if !ok || api.Code != "unknown_role" {
		t.Fatalf("err = %v", err)
	}
}

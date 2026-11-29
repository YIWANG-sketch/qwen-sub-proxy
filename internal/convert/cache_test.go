package convert

import (
	"encoding/json"
	"testing"
)

func TestUsageDistinguishesMissingAndZero(t *testing.T) {
	var zero Usage
	if err := json.Unmarshal([]byte(`{"prompt_tokens":10,"prompt_tokens_details":{"cached_tokens":0}}`), &zero); err != nil {
		t.Fatal(err)
	}
	n, ok := zero.CacheRead()
	if !ok || n != 0 {
		t.Fatalf("read = %d %v", n, ok)
	}
	if _, ok := zero.CacheCreation(); ok {
		t.Fatal("missing creation was reported")
	}

	var absent Usage
	if err := json.Unmarshal([]byte(`{"prompt_tokens":10,"completion_tokens":1}`), &absent); err != nil {
		t.Fatal(err)
	}
	if _, ok := absent.CacheRead(); ok {
		t.Fatal("missing cached_tokens was reported as zero")
	}

	var top Usage
	if err := json.Unmarshal([]byte(`{"cached_tokens":4}`), &top); err != nil {
		t.Fatal(err)
	}
	n, ok = top.CacheRead()
	if !ok || n != 4 {
		t.Fatalf("top-level read = %d %v", n, ok)
	}

	var write Usage
	if err := json.Unmarshal([]byte(`{"prompt_tokens_details":{"cache_write_tokens":7}}`), &write); err != nil {
		t.Fatal(err)
	}
	n, ok = write.CacheCreation()
	if !ok || n != 7 {
		t.Fatalf("write alias = %d %v", n, ok)
	}

	var both Usage
	if err := json.Unmarshal([]byte(`{"prompt_tokens_details":{"cache_creation_input_tokens":3,"cache_write_tokens":9}}`), &both); err != nil {
		t.Fatal(err)
	}
	n, ok = both.CacheCreation()
	if !ok || n != 3 {
		t.Fatalf("creation preferred = %d %v", n, ok)
	}
}

func TestAcceptCacheControl(t *testing.T) {
	if got := AcceptCacheControl([]byte(`{"type":"ephemeral","ttl":"1h"}`), "qwen4-max"); got == nil || got.TTL != "1h" {
		t.Fatalf("qwen4 = %+v", got)
	}
	if got := AcceptCacheControl([]byte(`{"type":"ephemeral","ttl":"1h"}`), "qwen3.8-max"); got == nil || got.TTL != "" || got.Type != "ephemeral" {
		t.Fatalf("qwen3.8 = %+v", got)
	}
	if got := AcceptCacheControl([]byte(`{"type":"ephemeral","ttl":"5m"}`), "qwen4-max"); got == nil || got.TTL != "" {
		t.Fatalf("5m = %+v", got)
	}
	if AcceptCacheControl([]byte(`{"type":"persistent"}`), "qwen4-max") != nil {
		t.Fatal("non-ephemeral marker was kept")
	}
}

func TestTrimCacheMarkersKeepsTheLastFour(t *testing.T) {
	marker := &CacheControl{Type: "ephemeral"}
	var messages []ChatMessage
	for i := 0; i < 5; i++ {
		messages = append(messages, ChatMessage{
			Role:    "user",
			Content: []any{TextPart{Type: "text", Text: "x", CacheControl: marker}},
		})
	}
	TrimCacheMarkers(messages)
	kept := 0
	for i, msg := range messages {
		has := MessageHasCache(msg)
		if i == 0 && has {
			t.Fatal("the earliest marker was kept")
		}
		if has {
			kept++
		}
	}
	if kept != MaxCacheMarkers {
		t.Fatalf("kept = %d", kept)
	}
}

func TestApplyToolCacheMovesTheMarkerOntoSystem(t *testing.T) {
	messages := []ChatMessage{{Role: "system", Content: "rules"}, {Role: "user", Content: "hi"}}
	tools := []byte(`[{"name":"lookup","cache_control":{"type":"ephemeral"}}]`)
	out := ApplyToolCache(messages, tools, "qwen3.8-max")
	if !MessageHasCache(out[0]) {
		t.Fatal("system did not receive the tool marker")
	}
	if MessageHasCache(out[1]) {
		t.Fatal("user was stamped")
	}
	already := []ChatMessage{{
		Role:    "system",
		Content: []any{TextPart{Type: "text", Text: "rules", CacheControl: &CacheControl{Type: "ephemeral"}}},
	}}
	again := ApplyToolCache(already, tools, "qwen4-max")
	part := again[0].Content.([]any)[0].(TextPart)
	if part.CacheControl == nil || part.CacheControl.TTL != "" {
		t.Fatalf("existing system marker changed: %+v", part.CacheControl)
	}
}

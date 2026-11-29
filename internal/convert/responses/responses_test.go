package responses

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPrepareKeepsRolesToolsAndImage(t *testing.T) {
	body := []byte(`{
		"model":"qwen3.8-max",
		"instructions":"be brief",
		"input":[
			{"type":"message","role":"system","content":"sys"},
			{"type":"message","role":"developer","content":"dev"},
			{"type":"message","role":"user","content":[
				{"type":"input_text","text":"see"},
				{"type":"input_image","image_url":"data:image/png;base64,aaaa"}
			]},
			{"type":"reasoning","content":[{"type":"reasoning_text","text":"think"}]},
			{"type":"function_call","call_id":"call_a","name":"one","arguments":"{}"},
			{"type":"function_call","call_id":"call_b","name":"two","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_a","output":"A"},
			{"type":"function_call_output","call_id":"call_b","output":"B"}
		]
	}`)
	prepared, err := Prepare(body, Options{})
	if err != nil {
		t.Fatal(err)
	}
	var chat struct {
		Messages []struct {
			Role             string          `json:"role"`
			Content          json.RawMessage `json:"content"`
			ReasoningContent string          `json:"reasoning_content"`
			ToolCalls        []struct {
				ID       string `json:"id"`
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tool_calls"`
			ToolCallID string `json:"tool_call_id"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(prepared.Body, &chat); err != nil {
		t.Fatal(err)
	}
	var roles []string
	for _, msg := range chat.Messages {
		roles = append(roles, msg.Role)
	}
	if strings.Join(roles, ",") != "system,system,developer,user,assistant,tool,tool" {
		t.Fatalf("roles = %s", strings.Join(roles, ","))
	}
	assistant := chat.Messages[4]
	if assistant.ReasoningContent != "think" {
		t.Fatalf("reasoning = %q", assistant.ReasoningContent)
	}
	if string(assistant.Content) != "null" {
		t.Fatalf("assistant content = %s, want null", assistant.Content)
	}
	if len(assistant.ToolCalls) != 2 || assistant.ToolCalls[0].ID != "call_a" || assistant.ToolCalls[1].ID != "call_b" {
		t.Fatalf("tool calls = %+v", assistant.ToolCalls)
	}
	user := string(chat.Messages[3].Content)
	if !strings.Contains(user, "image_url") || !strings.Contains(user, "data:image/png;base64,aaaa") || !strings.Contains(user, "see") {
		t.Fatalf("user content = %s", user)
	}
	if chat.Messages[5].ToolCallID != "call_a" || chat.Messages[6].ToolCallID != "call_b" {
		t.Fatalf("tool outputs = %+v %+v", chat.Messages[5], chat.Messages[6])
	}
}

func TestPrepareClampsQwen4HighEffort(t *testing.T) {
	body := []byte(`{"model":"qwen4-max","input":"hi","max_output_tokens":64000,"reasoning":{"effort":"high"},"stream":true}`)
	prepared, err := Prepare(body, Options{})
	if err != nil {
		t.Fatal(err)
	}
	var chat map[string]any
	if err := json.Unmarshal(prepared.Body, &chat); err != nil {
		t.Fatal(err)
	}
	if !prepared.Stream || chat["stream"] != true {
		t.Fatal("stream flag was dropped")
	}
	if chat["max_tokens"] != float64(64000) {
		t.Fatalf("max_tokens = %v, want 64000", chat["max_tokens"])
	}
	if chat["thinking_budget"] != float64(63999) || chat["enable_thinking"] != true {
		t.Fatalf("thinking = %v %v", chat["enable_thinking"], chat["thinking_budget"])
	}
	kept, err := Prepare(body, Options{AllowBudgetAboveLimit: true})
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(kept.Body, &raw); err != nil {
		t.Fatal(err)
	}
	if raw["thinking_budget"] != float64(131072) || raw["max_tokens"] != float64(64000) {
		t.Fatalf("disabled clamp = %v %v", raw["thinking_budget"], raw["max_tokens"])
	}
}

func TestPrepareClampsXHighToInjectedCap(t *testing.T) {
	body := []byte(`{"model":"qwen4-max","input":"hi","reasoning":{"effort":"xhigh"},"stream":false}`)
	prepared, err := Prepare(body, Options{ApplyOutputCap: true})
	if err != nil {
		t.Fatal(err)
	}
	var chat map[string]any
	if err := json.Unmarshal(prepared.Body, &chat); err != nil {
		t.Fatal(err)
	}
	if chat["stream"] != false {
		t.Fatal("non-stream request was flipped")
	}
	if chat["max_tokens"] != float64(262144) || chat["thinking_budget"] != float64(262143) {
		t.Fatalf("budget/max = %v %v", chat["thinking_budget"], chat["max_tokens"])
	}
}

func TestPrepareRejectsVideoWithoutCallingUpstreamShape(t *testing.T) {
	_, err := Prepare([]byte(`{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_video","video_url":"https://example.test/v.mp4"}]}]}`), Options{})
	api, ok := err.(*Error)
	if !ok || api.Code != "unsupported_modality" {
		t.Fatalf("err = %#v", err)
	}
}

func TestStreamEvents(t *testing.T) {
	upstream := strings.Join([]string{
		`data: {"id":"chatcmpl-1","choices":[{"delta":{"reasoning_content":"think"}}]}`,
		``,
		`data: {"choices":[{"delta":{"content":"hi"}}]}`,
		``,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_a","function":{"name":"one","arguments":"xx"}}]}}]}`,
		``,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"yy"}}]}}]}`,
		``,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":1,"id":"call_b","function":{"name":"two","arguments":"zz"}}]}}]}`,
		``,
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"prompt_tokens_details":{"cached_tokens":1}}}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")
	var buf strings.Builder
	if err := TranslateStream(&buf, "qwen3.8-max", strings.NewReader(upstream)); err != nil {
		t.Fatal(err)
	}
	var names []string
	var callIDs []string
	for _, line := range strings.Split(buf.String(), "\n") {
		if strings.HasPrefix(line, "event: ") {
			names = append(names, strings.TrimPrefix(line, "event: "))
		}
		if strings.Contains(line, `"call_id":"call_a"`) {
			callIDs = append(callIDs, "call_a")
		}
		if strings.Contains(line, `"call_id":"call_b"`) {
			callIDs = append(callIDs, "call_b")
		}
	}
	want := []string{
		"response.created",
		"response.in_progress",
		"response.output_item.added",
		"response.reasoning_summary_text.delta",
		"response.reasoning_summary_text.done",
		"response.output_item.done",
		"response.output_item.added",
		"response.content_part.added",
		"response.output_text.delta",
		"response.output_text.done",
		"response.content_part.done",
		"response.output_item.done",
		"response.output_item.added",
		"response.function_call_arguments.delta",
		"response.function_call_arguments.delta",
		"response.output_item.added",
		"response.function_call_arguments.delta",
		"response.function_call_arguments.done",
		"response.output_item.done",
		"response.function_call_arguments.done",
		"response.output_item.done",
		"response.completed",
	}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("events =\n%s\nwant\n%s", strings.Join(names, "\n"), strings.Join(want, "\n"))
	}
	if !strings.Contains(strings.Join(callIDs, ","), "call_a") || !strings.Contains(strings.Join(callIDs, ","), "call_b") {
		t.Fatalf("call ids = %v", callIDs)
	}
	if !strings.Contains(buf.String(), `"cached_tokens":1`) {
		t.Fatal("usage cache was dropped")
	}
}

func TestPrepareDropsPromptCacheKeyAndKeepsMarker(t *testing.T) {
	body := []byte(`{"model":"qwen4-max","prompt_cache_key":"sess","metadata":{"sessionId":"s"},"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi","cache_control":{"type":"ephemeral","ttl":"1h"}}]}]}`)
	prepared, err := Prepare(body, Options{})
	if err != nil {
		t.Fatal(err)
	}
	text := string(prepared.Body)
	if strings.Contains(text, "prompt_cache_key") || strings.Contains(text, "sessionId") || strings.Contains(text, "metadata") {
		t.Fatalf("cache key or metadata was forwarded: %s", text)
	}
	if !strings.Contains(text, `"ttl":"1h"`) || !strings.Contains(text, `"cache_control"`) {
		t.Fatalf("marker dropped: %s", text)
	}

	other, err := Prepare([]byte(`{"model":"qwen3.8-max","input":[{"type":"message","role":"developer","content":[{"type":"input_text","text":"dev","cache_control":{"type":"ephemeral","ttl":"1h"}}]}]}`), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(other.Body), `"ttl"`) || !strings.Contains(string(other.Body), `"role":"developer"`) {
		t.Fatalf("developer marker = %s", other.Body)
	}
}

func TestCompletionUsageDoesNotInventCacheFields(t *testing.T) {
	var buf strings.Builder
	err := TranslateCompletion(&buf, "qwen3.8-max", []byte(`{"id":"c","model":"qwen3.8-max","choices":[{"message":{"content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "cached_tokens") || strings.Contains(buf.String(), "cache_creation") {
		t.Fatalf("invented cache usage: %s", buf.String())
	}
	buf.Reset()
	err = TranslateCompletion(&buf, "qwen3.8-max", []byte(`{"id":"c","choices":[{"message":{"content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"cached_tokens":0}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `"cached_tokens":0`) {
		t.Fatalf("present zero was dropped: %s", buf.String())
	}
}

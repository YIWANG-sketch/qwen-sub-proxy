package messages

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPrepareKeepsSystemBlocksToolsAndThinking(t *testing.T) {
	body := []byte(`{
		"model":"qwen3.8-max",
		"max_tokens":128,
		"system":[{"type":"text","text":"one"},{"type":"text","text":"two"}],
		"messages":[
			{"role":"user","content":[
				{"type":"text","text":"before"},
				{"type":"tool_result","tool_use_id":"call_a","content":"A"},
				{"type":"text","text":"after"}
			]},
			{"role":"assistant","content":[
				{"type":"thinking","thinking":"hidden"},
				{"type":"text","text":"visible"},
				{"type":"tool_use","id":"call_b","name":"lookup","input":{"q":"x"}}
			]}
		],
		"tools":[{"name":"lookup","description":"find","input_schema":{"type":"object"}}],
		"tool_choice":{"type":"any"},
		"thinking":{"type":"enabled","budget_tokens":1024}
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
			ToolCallID       string          `json:"tool_call_id"`
			ToolCalls        []struct {
				ID string `json:"id"`
			} `json:"tool_calls"`
		} `json:"messages"`
		ToolChoice     string `json:"tool_choice"`
		EnableThinking bool   `json:"enable_thinking"`
		ThinkingBudget int    `json:"thinking_budget"`
	}
	if err := json.Unmarshal(prepared.Body, &chat); err != nil {
		t.Fatal(err)
	}
	var roles []string
	for _, msg := range chat.Messages {
		roles = append(roles, msg.Role)
	}
	if strings.Join(roles, ",") != "system,system,user,tool,user,assistant" {
		t.Fatalf("roles = %s", strings.Join(roles, ","))
	}
	if string(chat.Messages[0].Content) != `"one"` || string(chat.Messages[1].Content) != `"two"` {
		t.Fatalf("system = %s | %s", chat.Messages[0].Content, chat.Messages[1].Content)
	}
	if chat.Messages[3].ToolCallID != "call_a" {
		t.Fatalf("tool result = %+v", chat.Messages[3])
	}
	assistant := chat.Messages[5]
	if assistant.ReasoningContent != "hidden" || string(assistant.Content) != `"visible"` {
		t.Fatalf("assistant = %+v content %s", assistant, assistant.Content)
	}
	if len(assistant.ToolCalls) != 1 || assistant.ToolCalls[0].ID != "call_b" {
		t.Fatalf("tool calls = %+v", assistant.ToolCalls)
	}
	if chat.ToolChoice != "required" || !chat.EnableThinking || chat.ThinkingBudget != 1024 {
		t.Fatalf("choice/thinking = %s %v %d", chat.ToolChoice, chat.EnableThinking, chat.ThinkingBudget)
	}
	if strings.Contains(string(prepared.Body), "user_id") || strings.Contains(string(prepared.Body), "metadata") {
		t.Fatal("metadata was forwarded")
	}
}

func TestPrepareRejectsRedactedThinking(t *testing.T) {
	body := []byte(`{"model":"m","max_tokens":8,"messages":[{"role":"assistant","content":[{"type":"redacted_thinking","data":"sig"}]}]}`)
	_, err := Prepare(body, Options{})
	api, ok := err.(*Error)
	if !ok || api.Code != "unsupported_block" {
		t.Fatalf("err = %#v", err)
	}
}

func TestStreamEvents(t *testing.T) {
	upstream := strings.Join([]string{
		`data: {"choices":[{"delta":{"reasoning_content":"think"}}]}`,
		``,
		`data: {"choices":[{"delta":{"content":"hi"}}]}`,
		``,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_a","function":{"name":"one","arguments":"xx"}}]}}]}`,
		``,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"yy"}}]}}]}`,
		``,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":1,"id":"call_b","function":{"name":"two","arguments":"zz"}}]}}]}`,
		``,
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"prompt_tokens_details":{"cached_tokens":2}}}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")
	var buf strings.Builder
	if err := TranslateStream(&buf, "qwen3.8-max", strings.NewReader(upstream)); err != nil {
		t.Fatal(err)
	}
	text := buf.String()
	var names []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "event: ") {
			names = append(names, strings.TrimPrefix(line, "event: "))
		}
	}
	want := []string{
		"message_start",
		"content_block_start",
		"content_block_delta",
		"content_block_stop",
		"content_block_start",
		"content_block_delta",
		"content_block_stop",
		"content_block_start",
		"content_block_delta",
		"content_block_delta",
		"content_block_stop",
		"content_block_start",
		"content_block_delta",
		"content_block_stop",
		"message_delta",
		"message_stop",
	}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("events =\n%s\nwant\n%s", strings.Join(names, "\n"), strings.Join(want, "\n"))
	}
	if !strings.Contains(text, `"thinking_delta"`) || !strings.Contains(text, `"text_delta"`) {
		t.Fatal("missing text or thinking delta")
	}
	if strings.Count(text, `"input_json_delta"`) != 3 {
		t.Fatalf("input_json_delta count wrong:\n%s", text)
	}
	if !strings.Contains(text, `"stop_reason":"tool_use"`) {
		t.Fatal("stop_reason was not tool_use")
	}
	if !strings.Contains(text, `"cache_read_input_tokens":2`) {
		t.Fatal("cache read tokens missing")
	}
}

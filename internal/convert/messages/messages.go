// Package messages converts the Anthropic Messages API to Chat Completions
// and back. System blocks, tool results and thinking stay distinct.
package messages

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"qwen-sub-proxy/internal/convert"
)

// Options selects thinking defaults when the client did not send a thinking field.
type Options struct {
	InjectThinking bool
	Effort         string
	ApplyOutputCap bool
	// AllowBudgetAboveLimit leaves a thinking_budget that is greater than or
	// equal to max_tokens. The zero value clamps.
	AllowBudgetAboveLimit bool
}

// Prepared is a chat request built from a Messages request.
type Prepared struct {
	Body   []byte
	Model  string
	Stream bool
}

// Error is a client error raised before the upstream request is sent.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

func (e *Error) HTTPStatus() int {
	if e == nil || e.Status == 0 {
		return 400
	}
	return e.Status
}

func (e *Error) APICode() string {
	if e == nil {
		return "invalid_request_error"
	}
	return e.Code
}

var allowedFields = map[string]bool{
	"model": true, "max_tokens": true, "messages": true, "system": true,
	"metadata": true, "stream": true, "temperature": true, "top_p": true,
	"top_k": true, "tools": true, "tool_choice": true, "stop_sequences": true,
	"thinking": true, "service_tier": true, "anthropic_version": true,
}

// Prepare converts a Messages request into a Chat Completions body.
func Prepare(body []byte, opt Options) (*Prepared, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil || raw == nil {
		return nil, &Error{Status: 400, Code: "invalid_body", Message: "request body must be a JSON object"}
	}
	for key := range raw {
		if !allowedFields[key] {
			return nil, &Error{Status: 400, Code: "unknown_field", Message: "unknown field " + key}
		}
	}
	var model string
	if err := json.Unmarshal(raw["model"], &model); err != nil || strings.TrimSpace(model) == "" {
		return nil, &Error{Status: 400, Code: "missing_model", Message: "model is required"}
	}
	if _, ok := raw["max_tokens"]; !ok {
		return nil, &Error{Status: 400, Code: "missing_max_tokens", Message: "max_tokens is required"}
	}
	var maxTokens int
	if err := json.Unmarshal(raw["max_tokens"], &maxTokens); err != nil || maxTokens <= 0 {
		return nil, &Error{Status: 400, Code: "invalid_max_tokens", Message: "max_tokens must be a positive integer"}
	}
	messages, err := buildMessages(model, raw["system"], raw["messages"])
	if err != nil {
		return nil, err
	}
	messages = convert.ApplyToolCache(messages, raw["tools"], model)
	convert.TrimCacheMarkers(messages)
	stream := false
	if value, ok := raw["stream"]; ok {
		_ = json.Unmarshal(value, &stream)
	}
	chat := map[string]any{
		"model":      model,
		"messages":   messages,
		"max_tokens": maxTokens,
		"stream":     stream,
	}
	if stream {
		chat["stream_options"] = map[string]any{"include_usage": true}
	}
	if value, ok := raw["temperature"]; ok {
		var temperature float64
		if err := json.Unmarshal(value, &temperature); err != nil {
			return nil, &Error{Status: 400, Code: "invalid_temperature", Message: "temperature must be a number"}
		}
		chat["temperature"] = temperature
	}
	if value, ok := raw["top_p"]; ok {
		var topP float64
		if err := json.Unmarshal(value, &topP); err != nil {
			return nil, &Error{Status: 400, Code: "invalid_top_p", Message: "top_p must be a number"}
		}
		chat["top_p"] = topP
	}
	if value, ok := raw["stop_sequences"]; ok {
		var stops []string
		if err := json.Unmarshal(value, &stops); err != nil {
			return nil, &Error{Status: 400, Code: "invalid_stop_sequences", Message: "stop_sequences must be an array of strings"}
		}
		chat["stop"] = stops
	}
	tools, err := buildTools(raw["tools"])
	if err != nil {
		return nil, err
	}
	if len(tools) > 0 {
		chat["tools"] = tools
	}
	choice, err := buildToolChoice(raw["tool_choice"])
	if err != nil {
		return nil, err
	}
	if choice != nil {
		chat["tool_choice"] = choice
	}
	if err := applyThinking(chat, model, raw["thinking"], opt); err != nil {
		return nil, err
	}
	if !opt.AllowBudgetAboveLimit {
		convert.FitThinkingBudget(chat)
	}
	encoded, err := convert.Marshal(chat)
	if err != nil {
		return nil, err
	}
	return &Prepared{Body: encoded, Model: model, Stream: stream}, nil
}

func applyThinking(chat map[string]any, model string, raw json.RawMessage, opt Options) error {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if !opt.InjectThinking {
			return nil
		}
		enabled, budget, has := convert.ThinkingBudget(model, opt.Effort)
		chat["enable_thinking"] = enabled
		if has {
			chat["thinking_budget"] = budget
		}
		return nil
	}
	var thinking struct {
		Type         string `json:"type"`
		BudgetTokens *int   `json:"budget_tokens"`
	}
	if err := json.Unmarshal(raw, &thinking); err != nil {
		return &Error{Status: 400, Code: "invalid_thinking", Message: "thinking must be an object"}
	}
	switch thinking.Type {
	case "enabled":
		chat["enable_thinking"] = true
		if thinking.BudgetTokens != nil {
			chat["thinking_budget"] = *thinking.BudgetTokens
		}
	case "disabled":
		chat["enable_thinking"] = false
	case "":
		return &Error{Status: 400, Code: "invalid_thinking", Message: "thinking.type is required"}
	default:
		return &Error{Status: 400, Code: "invalid_thinking", Message: "unsupported thinking.type"}
	}
	return nil
}

func buildMessages(model string, system, messages json.RawMessage) ([]convert.ChatMessage, error) {
	var out []convert.ChatMessage
	systemMessages, err := systemMessages(system, model)
	if err != nil {
		return nil, err
	}
	out = append(out, systemMessages...)
	if len(bytes.TrimSpace(messages)) == 0 {
		return out, nil
	}
	var items []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(messages, &items); err != nil {
		return nil, &Error{Status: 400, Code: "invalid_messages", Message: "messages must be an array"}
	}
	for _, item := range items {
		switch item.Role {
		case "user":
			converted, err := userContent(item.Content, model)
			if err != nil {
				return nil, err
			}
			out = append(out, converted...)
		case "assistant":
			converted, err := assistantContent(item.Content, model)
			if err != nil {
				return nil, err
			}
			out = append(out, converted)
		default:
			return nil, &Error{Status: 400, Code: "unknown_role", Message: fmt.Sprintf("unknown role %q", item.Role)}
		}
	}
	return out, nil
}

func systemMessages(raw json.RawMessage, model string) ([]convert.ChatMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, &Error{Status: 400, Code: "invalid_system", Message: "system must be a string or an array"}
		}
		if text == "" {
			return nil, nil
		}
		return []convert.ChatMessage{{Role: "system", Content: text}}, nil
	}
	var blocks []json.RawMessage
	if err := json.Unmarshal(trimmed, &blocks); err != nil {
		return nil, &Error{Status: 400, Code: "invalid_system", Message: "system must be a string or an array"}
	}
	var out []convert.ChatMessage
	for _, block := range blocks {
		var part struct {
			Type         string          `json:"type"`
			Text         string          `json:"text"`
			CacheControl json.RawMessage `json:"cache_control"`
		}
		if err := json.Unmarshal(block, &part); err != nil {
			return nil, &Error{Status: 400, Code: "invalid_system", Message: "system block must be an object"}
		}
		if part.Type != "text" {
			return nil, &Error{Status: 400, Code: "unsupported_block", Message: "unsupported system block"}
		}
		msg := convert.ChatMessage{Role: "system", Content: part.Text}
		if marker := convert.AcceptCacheControl(part.CacheControl, model); marker != nil {
			msg = convert.StampMessage(msg, marker)
		}
		out = append(out, msg)
	}
	return out, nil
}

func userContent(raw json.RawMessage, model string) ([]convert.ChatMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return []convert.ChatMessage{{Role: "user", Content: ""}}, nil
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, &Error{Status: 400, Code: "invalid_content", Message: "user content is invalid"}
		}
		return []convert.ChatMessage{{Role: "user", Content: text}}, nil
	}
	var blocks []json.RawMessage
	if err := json.Unmarshal(trimmed, &blocks); err != nil {
		return nil, &Error{Status: 400, Code: "invalid_content", Message: "user content must be a string or an array"}
	}
	var out []convert.ChatMessage
	var parts []any
	var texts []string
	onlyText := true
	marked := false
	flush := func() {
		if len(parts) == 0 {
			return
		}
		var content any
		if onlyText && !marked {
			content = strings.Join(texts, "")
		} else {
			content = parts
		}
		out = append(out, convert.ChatMessage{Role: "user", Content: content})
		parts = nil
		texts = nil
		onlyText = true
		marked = false
	}
	for _, block := range blocks {
		var kind struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(block, &kind); err != nil {
			return nil, &Error{Status: 400, Code: "invalid_content", Message: "content block must be an object"}
		}
		switch kind.Type {
		case "text":
			var part struct {
				Text         string          `json:"text"`
				CacheControl json.RawMessage `json:"cache_control"`
			}
			if err := json.Unmarshal(block, &part); err != nil {
				return nil, &Error{Status: 400, Code: "invalid_content", Message: "text block is invalid"}
			}
			marker := convert.AcceptCacheControl(part.CacheControl, model)
			if marker != nil {
				marked = true
			}
			parts = append(parts, convert.TextPart{Type: "text", Text: part.Text, CacheControl: marker})
			texts = append(texts, part.Text)
		case "image":
			url, err := imageURL(block)
			if err != nil {
				return nil, err
			}
			onlyText = false
			image := map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}}
			var tagged struct {
				CacheControl json.RawMessage `json:"cache_control"`
			}
			_ = json.Unmarshal(block, &tagged)
			if marker := convert.AcceptCacheControl(tagged.CacheControl, model); marker != nil {
				image["cache_control"] = marker
				marked = true
			}
			parts = append(parts, image)
		case "tool_result":
			flush()
			msg, err := toolResult(block, model)
			if err != nil {
				return nil, err
			}
			out = append(out, msg)
		default:
			return nil, &Error{Status: 400, Code: "unsupported_block", Message: "unsupported content block"}
		}
	}
	flush()
	return out, nil
}

func imageURL(raw json.RawMessage) (string, error) {
	var block struct {
		Source struct {
			Type      string `json:"type"`
			MediaType string `json:"media_type"`
			Data      string `json:"data"`
			URL       string `json:"url"`
		} `json:"source"`
	}
	if err := json.Unmarshal(raw, &block); err != nil {
		return "", &Error{Status: 400, Code: "invalid_content", Message: "image block is invalid"}
	}
	switch block.Source.Type {
	case "base64":
		if block.Source.MediaType == "" || block.Source.Data == "" {
			return "", &Error{Status: 400, Code: "invalid_content", Message: "image base64 source requires media_type and data"}
		}
		return "data:" + block.Source.MediaType + ";base64," + block.Source.Data, nil
	case "url":
		if block.Source.URL == "" {
			return "", &Error{Status: 400, Code: "invalid_content", Message: "image url source requires url"}
		}
		return block.Source.URL, nil
	default:
		return "", &Error{Status: 400, Code: "unsupported_block", Message: "unsupported image source"}
	}
}

func toolResult(raw json.RawMessage, model string) (convert.ChatMessage, error) {
	var block struct {
		ToolUseID    string          `json:"tool_use_id"`
		Content      json.RawMessage `json:"content"`
		CacheControl json.RawMessage `json:"cache_control"`
	}
	if err := json.Unmarshal(raw, &block); err != nil || block.ToolUseID == "" {
		return convert.ChatMessage{}, &Error{Status: 400, Code: "invalid_tool_result", Message: "tool_result requires tool_use_id"}
	}
	content, err := toolResultContent(block.Content, model)
	if err != nil {
		return convert.ChatMessage{}, err
	}
	msg := convert.ChatMessage{Role: "tool", ToolCallID: block.ToolUseID, Content: content}
	if marker := convert.AcceptCacheControl(block.CacheControl, model); marker != nil {
		msg = convert.StampMessage(msg, marker)
	}
	return msg, nil
}

func toolResultContent(raw json.RawMessage, model string) (any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || trimmed[0] == '"' {
		return toolResultText(raw)
	}
	var blocks []json.RawMessage
	if err := json.Unmarshal(trimmed, &blocks); err != nil {
		return nil, &Error{Status: 400, Code: "invalid_tool_result", Message: "tool_result content must be a string or text blocks"}
	}
	marked := false
	var parts []any
	var b strings.Builder
	for _, block := range blocks {
		var part struct {
			Type         string          `json:"type"`
			Text         string          `json:"text"`
			CacheControl json.RawMessage `json:"cache_control"`
		}
		if err := json.Unmarshal(block, &part); err != nil {
			return nil, &Error{Status: 400, Code: "invalid_tool_result", Message: "tool_result content must be a string or text blocks"}
		}
		if part.Type != "text" {
			return nil, &Error{Status: 400, Code: "unsupported_block", Message: "unsupported tool_result block"}
		}
		marker := convert.AcceptCacheControl(part.CacheControl, model)
		if marker != nil {
			marked = true
		}
		parts = append(parts, convert.TextPart{Type: "text", Text: part.Text, CacheControl: marker})
		b.WriteString(part.Text)
	}
	if !marked {
		return b.String(), nil
	}
	return parts, nil
}

func toolResultText(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return "", &Error{Status: 400, Code: "invalid_tool_result", Message: "tool_result content is invalid"}
		}
		return text, nil
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(trimmed, &blocks); err != nil {
		return "", &Error{Status: 400, Code: "invalid_tool_result", Message: "tool_result content must be a string or text blocks"}
	}
	var b strings.Builder
	for _, block := range blocks {
		if block.Type != "text" {
			return "", &Error{Status: 400, Code: "unsupported_block", Message: "unsupported tool_result block"}
		}
		b.WriteString(block.Text)
	}
	return b.String(), nil
}

func assistantContent(raw json.RawMessage, model string) (convert.ChatMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return convert.ChatMessage{Role: "assistant", Content: nil}, nil
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return convert.ChatMessage{}, &Error{Status: 400, Code: "invalid_content", Message: "assistant content is invalid"}
		}
		return convert.ChatMessage{Role: "assistant", Content: text}, nil
	}
	var blocks []json.RawMessage
	if err := json.Unmarshal(trimmed, &blocks); err != nil {
		return convert.ChatMessage{}, &Error{Status: 400, Code: "invalid_content", Message: "assistant content must be a string or an array"}
	}
	var texts []string
	var textParts []any
	var reasoning []string
	var calls []convert.ToolCall
	marked := false
	var toolMarker *convert.CacheControl
	for _, block := range blocks {
		var kind struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(block, &kind); err != nil {
			return convert.ChatMessage{}, &Error{Status: 400, Code: "invalid_content", Message: "content block must be an object"}
		}
		switch kind.Type {
		case "text":
			var part struct {
				Text         string          `json:"text"`
				CacheControl json.RawMessage `json:"cache_control"`
			}
			if err := json.Unmarshal(block, &part); err != nil {
				return convert.ChatMessage{}, &Error{Status: 400, Code: "invalid_content", Message: "text block is invalid"}
			}
			marker := convert.AcceptCacheControl(part.CacheControl, model)
			if marker != nil {
				marked = true
			}
			texts = append(texts, part.Text)
			textParts = append(textParts, convert.TextPart{Type: "text", Text: part.Text, CacheControl: marker})
		case "thinking":
			var part struct {
				Thinking string `json:"thinking"`
			}
			if err := json.Unmarshal(block, &part); err != nil {
				return convert.ChatMessage{}, &Error{Status: 400, Code: "invalid_content", Message: "thinking block is invalid"}
			}
			reasoning = append(reasoning, part.Thinking)
		case "redacted_thinking":
			return convert.ChatMessage{}, &Error{Status: 400, Code: "unsupported_block", Message: "redacted_thinking cannot be replayed"}
		case "tool_use":
			var part struct {
				ID           string          `json:"id"`
				Name         string          `json:"name"`
				Input        json.RawMessage `json:"input"`
				CacheControl json.RawMessage `json:"cache_control"`
			}
			if err := json.Unmarshal(block, &part); err != nil || part.ID == "" || part.Name == "" {
				return convert.ChatMessage{}, &Error{Status: 400, Code: "invalid_tool_use", Message: "tool_use requires id and name"}
			}
			if marker := convert.AcceptCacheControl(part.CacheControl, model); marker != nil {
				toolMarker = marker
			}
			args := "{}"
			if trimmed := bytes.TrimSpace(part.Input); len(trimmed) > 0 {
				args = string(trimmed)
			}
			calls = append(calls, convert.ToolCall{
				ID:   part.ID,
				Type: "function",
				Function: convert.ToolFunction{
					Name:      part.Name,
					Arguments: args,
				},
			})
		default:
			return convert.ChatMessage{}, &Error{Status: 400, Code: "unsupported_block", Message: "unsupported content block"}
		}
	}
	msg := convert.ChatMessage{Role: "assistant", ReasoningContent: strings.Join(reasoning, "")}
	switch {
	case len(texts) == 0:
		msg.Content = nil
	case marked:
		msg.Content = textParts
	default:
		msg.Content = strings.Join(texts, "")
	}
	if toolMarker != nil {
		msg = convert.StampMessage(msg, toolMarker)
	}
	msg.ToolCalls = calls
	return msg, nil
}

func buildTools(raw json.RawMessage) ([]any, error) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	var tools []struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"input_schema"`
	}
	if err := json.Unmarshal(raw, &tools); err != nil {
		return nil, &Error{Status: 400, Code: "invalid_tools", Message: "tools must be an array"}
	}
	var out []any
	for _, tool := range tools {
		if tool.Name == "" {
			return nil, &Error{Status: 400, Code: "invalid_tools", Message: "tool requires a name"}
		}
		fn := map[string]any{"name": tool.Name}
		if tool.Description != "" {
			fn["description"] = tool.Description
		}
		if len(bytes.TrimSpace(tool.InputSchema)) > 0 {
			fn["parameters"] = json.RawMessage(tool.InputSchema)
		}
		out = append(out, map[string]any{"type": "function", "function": fn})
	}
	return out, nil
}

func buildToolChoice(raw json.RawMessage) (any, error) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	var choice struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &choice); err != nil {
		return nil, &Error{Status: 400, Code: "invalid_tool_choice", Message: "tool_choice must be an object"}
	}
	switch choice.Type {
	case "auto":
		return "auto", nil
	case "any":
		return "required", nil
	case "none":
		return "none", nil
	case "tool":
		if choice.Name == "" {
			return nil, &Error{Status: 400, Code: "invalid_tool_choice", Message: "tool_choice tool requires a name"}
		}
		return map[string]any{"type": "function", "function": map[string]any{"name": choice.Name}}, nil
	default:
		return nil, &Error{Status: 400, Code: "invalid_tool_choice", Message: "unsupported tool_choice"}
	}
}

// FromChat builds a non-streaming Anthropic message from a chat completion.
func FromChat(model string, body []byte) ([]byte, error) {
	var completion convert.Completion
	if err := json.Unmarshal(body, &completion); err != nil {
		return nil, err
	}
	if model == "" {
		model = completion.Model
	}
	return convert.Marshal(messageObject(model, &completion))
}

func messageObject(model string, completion *convert.Completion) map[string]any {
	var blocks []any
	stop := "end_turn"
	if completion != nil && len(completion.Choices) > 0 {
		choice := completion.Choices[0]
		stop = stopReason(choice.FinishReason)
		if choice.Message.ReasoningContent != "" {
			blocks = append(blocks, map[string]any{
				"type":     "thinking",
				"thinking": choice.Message.ReasoningContent,
			})
		}
		if text := convert.TextContent(choice.Message.Content); text != "" {
			blocks = append(blocks, map[string]any{"type": "text", "text": text})
		}
		for _, call := range choice.Message.ToolCalls {
			blocks = append(blocks, map[string]any{
				"type":  "tool_use",
				"id":    call.ID,
				"name":  call.Function.Name,
				"input": toolInput(call.Function.Arguments),
			})
		}
	}
	if blocks == nil {
		blocks = []any{}
	}
	object := map[string]any{
		"id":          convert.RandomID("msg_", 16),
		"type":        "message",
		"role":        "assistant",
		"model":       model,
		"content":     blocks,
		"stop_reason": stop,
	}
	if completion != nil {
		if usage := usageObject(completion.Usage); usage != nil {
			object["usage"] = usage
		}
	}
	return object
}

func toolInput(arguments string) any {
	trimmed := strings.TrimSpace(arguments)
	if trimmed == "" {
		return map[string]any{}
	}
	var value any
	if err := json.Unmarshal([]byte(trimmed), &value); err != nil || value == nil {
		return map[string]any{}
	}
	if _, ok := value.(map[string]any); ok {
		return value
	}
	return map[string]any{}
}

func stopReason(finish string) string {
	switch finish {
	case "length":
		return "max_tokens"
	case "tool_calls":
		return "tool_use"
	case "content_filter":
		return "refusal"
	default:
		return "end_turn"
	}
}

func usageObject(usage *convert.Usage) map[string]any {
	if usage == nil {
		return nil
	}
	out := map[string]any{
		"input_tokens":  usage.PromptTokens,
		"output_tokens": usage.CompletionTokens,
	}
	if n, ok := usage.CacheRead(); ok {
		out["cache_read_input_tokens"] = n
	}
	if n, ok := usage.CacheCreation(); ok {
		out["cache_creation_input_tokens"] = n
	}
	return out
}

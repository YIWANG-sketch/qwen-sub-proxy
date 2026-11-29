// Package responses converts the OpenAI Responses API to Chat Completions
// and back. Roles, tool calls, reasoning and images stay distinct.
package responses

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"qwen-sub-proxy/internal/convert"
)

// Options selects thinking and output defaults for fields the client omitted.
type Options struct {
	InjectThinking bool
	Effort         string
	ApplyOutputCap bool
	// AllowBudgetAboveLimit leaves a thinking_budget that is greater than or
	// equal to the chat max token limit. The zero value clamps.
	AllowBudgetAboveLimit bool
}

// Prepared is a chat request built from a Responses request.
type Prepared struct {
	Body              []byte
	Model             string
	Stream            bool
	IgnoredTruncation bool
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

type requestDoc struct {
	Model           string          `json:"model"`
	Input           json.RawMessage `json:"input"`
	Instructions    string          `json:"instructions"`
	MaxOutputTokens *int            `json:"max_output_tokens"`
	Temperature     *float64        `json:"temperature"`
	TopP            *float64        `json:"top_p"`
	Tools           json.RawMessage `json:"tools"`
	ToolChoice      json.RawMessage `json:"tool_choice"`
	Reasoning       *struct {
		Effort string `json:"effort"`
	} `json:"reasoning"`
	Stream             bool            `json:"stream"`
	Truncation         json.RawMessage `json:"truncation"`
	PreviousResponseID json.RawMessage `json:"previous_response_id"`
	// PromptCacheKey is accepted and dropped. The subscription CLI only adds
	// it for the official OpenAI endpoint, and this gateway's cache is a
	// prefix cache rather than a keyed cache.
	PromptCacheKey string `json:"prompt_cache_key"`
}

// Prepare converts a Responses request into a Chat Completions body.
func Prepare(body []byte, opt Options) (*Prepared, error) {
	var req requestDoc
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&req); err != nil {
		return nil, &Error{Status: 400, Code: "invalid_body", Message: "request body must be a JSON object"}
	}
	if strings.TrimSpace(req.Model) == "" {
		return nil, &Error{Status: 400, Code: "missing_model", Message: "model is required"}
	}
	if !isEmptyJSON(req.PreviousResponseID) {
		return nil, &Error{Status: 400, Code: "unsupported_field", Message: "previous_response_id is not supported; send the full input"}
	}
	_ = req.PromptCacheKey
	messages, err := buildMessages(req.Model, req.Instructions, req.Input)
	if err != nil {
		return nil, err
	}
	convert.TrimCacheMarkers(messages)
	tools, err := buildTools(req.Tools)
	if err != nil {
		return nil, err
	}
	choice, err := buildToolChoice(req.ToolChoice)
	if err != nil {
		return nil, err
	}
	chat := map[string]any{
		"model":    req.Model,
		"messages": messages,
		"stream":   req.Stream,
	}
	if req.Stream {
		chat["stream_options"] = map[string]any{"include_usage": true}
	}
	if req.MaxOutputTokens != nil {
		chat["max_tokens"] = *req.MaxOutputTokens
	}
	if req.Temperature != nil {
		chat["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		chat["top_p"] = *req.TopP
	}
	if len(tools) > 0 {
		chat["tools"] = tools
	}
	if choice != nil {
		chat["tool_choice"] = choice
	}
	effort := ""
	explicitEffort := false
	if req.Reasoning != nil && strings.TrimSpace(req.Reasoning.Effort) != "" {
		effort = req.Reasoning.Effort
		explicitEffort = true
	}
	if explicitEffort || opt.InjectThinking {
		if effort == "" {
			effort = opt.Effort
		}
		enabled, budget, has := convert.ThinkingBudget(req.Model, effort)
		chat["enable_thinking"] = enabled
		if has {
			chat["thinking_budget"] = budget
		}
	}
	if req.MaxOutputTokens == nil && opt.ApplyOutputCap {
		thinking, _ := chat["enable_thinking"].(bool)
		if cap := convert.OutputCap(req.Model, thinking); cap > 0 {
			chat["max_tokens"] = cap
		}
	}
	if !opt.AllowBudgetAboveLimit {
		convert.FitThinkingBudget(chat)
	}
	encoded, err := convert.Marshal(chat)
	if err != nil {
		return nil, err
	}
	return &Prepared{
		Body:              encoded,
		Model:             req.Model,
		Stream:            req.Stream,
		IgnoredTruncation: !isEmptyJSON(req.Truncation),
	}, nil
}

func isEmptyJSON(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte(`""`))
}

func buildMessages(model, instructions string, input json.RawMessage) ([]convert.ChatMessage, error) {
	var messages []convert.ChatMessage
	if strings.TrimSpace(instructions) != "" {
		messages = append(messages, convert.ChatMessage{Role: "system", Content: instructions})
	}
	trimmed := bytes.TrimSpace(input)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return messages, nil
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, &Error{Status: 400, Code: "invalid_input", Message: "input string is invalid"}
		}
		messages = append(messages, convert.ChatMessage{Role: "user", Content: text})
		return messages, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, &Error{Status: 400, Code: "invalid_input", Message: "input must be a string or an array"}
	}
	var pending string
	for _, raw := range items {
		item, err := parseItem(raw, model)
		if err != nil {
			return nil, err
		}
		switch item.kind {
		case "message":
			msg := convert.ChatMessage{Role: item.role, Content: item.content}
			if item.role == "assistant" && pending != "" {
				msg.ReasoningContent = pending
				pending = ""
			}
			messages = append(messages, msg)
		case "reasoning":
			if pending != "" {
				pending += item.reasoning
			} else {
				pending = item.reasoning
			}
		case "function_call":
			// A pending reasoning belongs on the next assistant. Merging into
			// an earlier assistant would attach it to the previous one, so a
			// pending reasoning starts a new assistant message.
			if pending != "" || len(messages) == 0 || messages[len(messages)-1].Role != "assistant" {
				msg := convert.ChatMessage{Role: "assistant", Content: nil, ReasoningContent: pending}
				pending = ""
				messages = append(messages, msg)
			}
			last := &messages[len(messages)-1]
			last.ToolCalls = append(last.ToolCalls, convert.ToolCall{
				ID:   item.callID,
				Type: "function",
				Function: convert.ToolFunction{
					Name:      item.name,
					Arguments: item.arguments,
				},
			})
		case "function_call_output":
			messages = append(messages, convert.ChatMessage{
				Role:       "tool",
				Content:    item.output,
				ToolCallID: item.callID,
			})
		default:
			return nil, &Error{Status: 400, Code: "unsupported_item", Message: "unsupported input item"}
		}
	}
	if pending != "" {
		messages = append(messages, convert.ChatMessage{Role: "assistant", Content: nil, ReasoningContent: pending})
	}
	return messages, nil
}

type parsedItem struct {
	kind      string
	role      string
	content   any
	reasoning string
	callID    string
	name      string
	arguments string
	output    string
}

func parseItem(raw json.RawMessage, model string) (*parsedItem, error) {
	var head struct {
		Type      string          `json:"type"`
		Role      string          `json:"role"`
		Content   json.RawMessage `json:"content"`
		Summary   json.RawMessage `json:"summary"`
		CallID    string          `json:"call_id"`
		Name      string          `json:"name"`
		Arguments string          `json:"arguments"`
		Output    json.RawMessage `json:"output"`
		Text      string          `json:"text"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, &Error{Status: 400, Code: "invalid_input", Message: "input item must be an object"}
	}
	kind := head.Type
	if kind == "" && head.Role != "" {
		kind = "message"
	}
	switch kind {
	case "message":
		switch head.Role {
		case "system", "developer", "user", "assistant":
		default:
			return nil, &Error{Status: 400, Code: "unknown_role", Message: fmt.Sprintf("unknown role %q", head.Role)}
		}
		content, err := messageContent(head.Content, model)
		if err != nil {
			return nil, err
		}
		return &parsedItem{kind: "message", role: head.Role, content: content}, nil
	case "reasoning":
		text, err := reasoningText(head.Content, head.Summary, head.Text)
		if err != nil {
			return nil, err
		}
		return &parsedItem{kind: "reasoning", reasoning: text}, nil
	case "function_call":
		if head.CallID == "" || head.Name == "" {
			return nil, &Error{Status: 400, Code: "invalid_tool_call", Message: "function_call requires call_id and name"}
		}
		return &parsedItem{kind: "function_call", callID: head.CallID, name: head.Name, arguments: head.Arguments}, nil
	case "function_call_output":
		if head.CallID == "" {
			return nil, &Error{Status: 400, Code: "invalid_tool_call", Message: "function_call_output requires call_id"}
		}
		text, err := outputText(head.Output)
		if err != nil {
			return nil, err
		}
		return &parsedItem{kind: "function_call_output", callID: head.CallID, output: text}, nil
	default:
		return nil, &Error{Status: 400, Code: "unsupported_item", Message: "unsupported input item"}
	}
}

func messageContent(raw json.RawMessage, model string) (any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, &Error{Status: 400, Code: "invalid_content", Message: "message content is invalid"}
		}
		return text, nil
	}
	var parts []json.RawMessage
	if err := json.Unmarshal(trimmed, &parts); err != nil {
		return nil, &Error{Status: 400, Code: "invalid_content", Message: "message content must be a string or an array"}
	}
	var out []any
	onlyText := true
	marked := false
	var texts []string
	for _, part := range parts {
		converted, text, isText, err := convertPart(part, model)
		if err != nil {
			return nil, err
		}
		if obj, ok := converted.(map[string]any); ok {
			if _, has := obj["cache_control"]; has {
				marked = true
			}
		}
		if !isText {
			onlyText = false
		} else {
			texts = append(texts, text)
		}
		out = append(out, converted)
	}
	if onlyText && !marked {
		return strings.Join(texts, ""), nil
	}
	return out, nil
}

func convertPart(raw json.RawMessage, model string) (any, string, bool, error) {
	var part struct {
		Type         string          `json:"type"`
		Text         string          `json:"text"`
		ImageURL     json.RawMessage `json:"image_url"`
		URL          string          `json:"url"`
		CacheControl json.RawMessage `json:"cache_control"`
	}
	if err := json.Unmarshal(raw, &part); err != nil {
		return nil, "", false, &Error{Status: 400, Code: "invalid_content", Message: "content part must be an object"}
	}
	marker := convert.AcceptCacheControl(part.CacheControl, model)
	switch part.Type {
	case "input_text", "output_text", "text":
		obj := map[string]any{"type": "text", "text": part.Text}
		if marker != nil {
			obj["cache_control"] = marker
		}
		return obj, part.Text, true, nil
	case "input_image":
		url, err := imageURL(part.ImageURL, part.URL)
		if err != nil {
			return nil, "", false, err
		}
		obj := map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}}
		if marker != nil {
			obj["cache_control"] = marker
		}
		return obj, "", false, nil
	case "input_file", "input_video", "video", "video_url", "pdf":
		return nil, "", false, &Error{Status: 400, Code: "unsupported_modality", Message: "unsupported modality"}
	default:
		return nil, "", false, &Error{Status: 400, Code: "unsupported_modality", Message: "unsupported content part"}
	}
}

func imageURL(raw json.RawMessage, fallback string) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var url string
		if err := json.Unmarshal(trimmed, &url); err != nil || url == "" {
			return "", &Error{Status: 400, Code: "invalid_content", Message: "input_image requires a url"}
		}
		return url, nil
	}
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var obj struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(trimmed, &obj); err != nil || obj.URL == "" {
			return "", &Error{Status: 400, Code: "invalid_content", Message: "input_image requires a url"}
		}
		return obj.URL, nil
	}
	if fallback != "" {
		return fallback, nil
	}
	return "", &Error{Status: 400, Code: "invalid_content", Message: "input_image requires a url"}
}

func reasoningText(content, summary json.RawMessage, text string) (string, error) {
	if strings.TrimSpace(text) != "" {
		return text, nil
	}
	for _, raw := range []json.RawMessage{content, summary} {
		if isEmptyJSON(raw) {
			continue
		}
		if bytes.TrimSpace(raw)[0] == '"' {
			var value string
			if err := json.Unmarshal(raw, &value); err != nil {
				return "", &Error{Status: 400, Code: "invalid_content", Message: "reasoning content is invalid"}
			}
			return value, nil
		}
		var parts []struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(raw, &parts); err == nil {
			var b strings.Builder
			for _, part := range parts {
				b.WriteString(part.Text)
			}
			return b.String(), nil
		}
	}
	return "", nil
}

func outputText(raw json.RawMessage) (string, error) {
	if isEmptyJSON(raw) {
		return "", nil
	}
	trimmed := bytes.TrimSpace(raw)
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return "", &Error{Status: 400, Code: "invalid_content", Message: "function output is invalid"}
		}
		return text, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(trimmed, &parts); err == nil && len(parts) > 0 {
		var b strings.Builder
		for _, part := range parts {
			if part.Type != "" && part.Type != "input_text" && part.Type != "output_text" && part.Type != "text" {
				return "", &Error{Status: 400, Code: "unsupported_modality", Message: "unsupported function output"}
			}
			b.WriteString(part.Text)
		}
		return b.String(), nil
	}
	return string(trimmed), nil
}

func buildTools(raw json.RawMessage) ([]any, error) {
	if isEmptyJSON(raw) {
		return nil, nil
	}
	var tools []struct {
		Type        string          `json:"type"`
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	}
	if err := json.Unmarshal(raw, &tools); err != nil {
		return nil, &Error{Status: 400, Code: "invalid_tools", Message: "tools must be an array"}
	}
	var out []any
	for _, tool := range tools {
		if tool.Type != "" && tool.Type != "function" {
			return nil, &Error{Status: 400, Code: "unsupported_tool", Message: "only function tools are supported"}
		}
		if tool.Name == "" {
			return nil, &Error{Status: 400, Code: "invalid_tools", Message: "function tool requires a name"}
		}
		fn := map[string]any{"name": tool.Name}
		if tool.Description != "" {
			fn["description"] = tool.Description
		}
		if len(bytes.TrimSpace(tool.Parameters)) > 0 {
			fn["parameters"] = json.RawMessage(tool.Parameters)
		}
		out = append(out, map[string]any{"type": "function", "function": fn})
	}
	return out, nil
}

func buildToolChoice(raw json.RawMessage) (any, error) {
	if isEmptyJSON(raw) {
		return nil, nil
	}
	trimmed := bytes.TrimSpace(raw)
	if trimmed[0] == '"' {
		var choice string
		if err := json.Unmarshal(trimmed, &choice); err != nil {
			return nil, &Error{Status: 400, Code: "invalid_tool_choice", Message: "tool_choice is invalid"}
		}
		switch choice {
		case "auto", "none", "required":
			return choice, nil
		default:
			return nil, &Error{Status: 400, Code: "invalid_tool_choice", Message: "unsupported tool_choice"}
		}
	}
	var obj struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj.Name == "" {
		return nil, &Error{Status: 400, Code: "invalid_tool_choice", Message: "tool_choice object requires a name"}
	}
	return map[string]any{"type": "function", "function": map[string]any{"name": obj.Name}}, nil
}

// FromChat builds a non-streaming Response object from a chat completion.
func FromChat(model string, body []byte) ([]byte, error) {
	var completion convert.Completion
	if err := json.Unmarshal(body, &completion); err != nil {
		return nil, err
	}
	if model == "" {
		model = completion.Model
	}
	response := responseObject(model, &completion)
	return convert.Marshal(response)
}

func responseObject(model string, completion *convert.Completion) map[string]any {
	id := convert.RandomID("resp_", 24)
	status := "completed"
	var incomplete map[string]any
	var choiceFinish string
	var output []any
	if completion != nil && len(completion.Choices) > 0 {
		choice := completion.Choices[0]
		choiceFinish = choice.FinishReason
		text := convert.TextContent(choice.Message.Content)
		if choice.Message.ReasoningContent != "" {
			output = append(output, map[string]any{
				"id":     convert.RandomID("rs_", 12),
				"type":   "reasoning",
				"status": "completed",
				"summary": []any{map[string]any{
					"type": "summary_text",
					"text": choice.Message.ReasoningContent,
				}},
			})
		}
		if text != "" {
			output = append(output, map[string]any{
				"id":     convert.RandomID("msg_", 12),
				"type":   "message",
				"status": "completed",
				"role":   "assistant",
				"content": []any{map[string]any{
					"type": "output_text",
					"text": text,
				}},
			})
		}
		for _, call := range choice.Message.ToolCalls {
			output = append(output, map[string]any{
				"id":        convert.RandomID("fc_", 12),
				"type":      "function_call",
				"status":    "completed",
				"call_id":   call.ID,
				"name":      call.Function.Name,
				"arguments": call.Function.Arguments,
			})
		}
	}
	switch choiceFinish {
	case "length":
		status = "incomplete"
		incomplete = map[string]any{"reason": "max_output_tokens"}
	case "content_filter":
		status = "incomplete"
		incomplete = map[string]any{"reason": "content_filter"}
	}
	object := map[string]any{
		"id":              id,
		"object":          "response",
		"status":          status,
		"model":           model,
		"output":          output,
		"qwen_gateway_id": "",
	}
	if completion != nil {
		object["qwen_gateway_id"] = completion.ID
		if usage := usageObject(completion.Usage); usage != nil {
			object["usage"] = usage
		}
	}
	if incomplete != nil {
		object["incomplete_details"] = incomplete
	}
	if output == nil {
		object["output"] = []any{}
	}
	return object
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
		out["input_tokens_details"] = map[string]any{"cached_tokens": n}
	}
	return out
}

// TranslateCompletion emits the Responses SSE sequence for a completed chat body.
func TranslateCompletion(w io.Writer, model string, body []byte) error {
	var completion convert.Completion
	if err := json.Unmarshal(body, &completion); err != nil {
		return err
	}
	payload, err := completionAsChunk(&completion)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "data: %s\n\ndata: [DONE]\n\n", payload)
	if model == "" {
		model = completion.Model
	}
	return TranslateStream(w, model, &buf)
}

func completionAsChunk(completion *convert.Completion) ([]byte, error) {
	delta := map[string]any{}
	finish := ""
	if completion != nil && len(completion.Choices) > 0 {
		choice := completion.Choices[0]
		finish = choice.FinishReason
		if text := convert.TextContent(choice.Message.Content); text != "" {
			delta["content"] = text
		}
		if choice.Message.ReasoningContent != "" {
			delta["reasoning_content"] = choice.Message.ReasoningContent
		}
		if len(choice.Message.ToolCalls) > 0 {
			var calls []any
			for i, call := range choice.Message.ToolCalls {
				calls = append(calls, map[string]any{
					"index": i,
					"id":    call.ID,
					"function": map[string]any{
						"name":      call.Function.Name,
						"arguments": call.Function.Arguments,
					},
				})
			}
			delta["tool_calls"] = calls
		}
	}
	chunk := map[string]any{
		"choices": []any{map[string]any{"delta": delta, "finish_reason": finish}},
	}
	if completion != nil {
		chunk["id"] = completion.ID
		if completion.Usage != nil {
			chunk["usage"] = completion.Usage
		}
	}
	return convert.Marshal(chunk)
}

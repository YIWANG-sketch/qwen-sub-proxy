// Package chatnorm fills missing subscription fields on a Chat Completions
// body. It does not merge messages or rewrite roles that are already present.
package chatnorm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"qwen-sub-proxy/internal/convert"
	"qwen-sub-proxy/internal/convert/ordered"
)

// Options controls which missing fields are filled.
type Options struct {
	InjectThinking bool
	Effort         string
	ApplyOutputCap bool
	// AllowBudgetAboveLimit leaves a thinking_budget that is greater than or
	// equal to max_tokens / max_completion_tokens. The zero value clamps.
	AllowBudgetAboveLimit bool
}

// Error is a client error raised before the body is forwarded.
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

// Apply validates a chat body and fills missing stream, thinking and output
// fields. A body that needs no change is returned byte for byte. A body that
// does change keeps the client's key order; only the added or replaced fields
// move. Callers that need an exact passthrough still use the chat handler's
// surgical budget clamp instead of this function.
func Apply(body []byte, opt Options) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil || root == nil {
		return nil, &Error{Status: 400, Code: "invalid_body", Message: "request body must be a JSON object"}
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, &Error{Status: 400, Code: "invalid_body", Message: "request body must be a single JSON object"}
	}
	if err := validateMessages(root["messages"]); err != nil {
		return nil, err
	}
	edits := map[string]fieldEdit{}
	order := []string{}
	set := func(key string, val *ordered.Value) {
		if _, ok := edits[key]; !ok {
			order = append(order, key)
		}
		edits[key] = fieldEdit{val: val}
	}
	drop := func(key string) {
		if _, ok := edits[key]; !ok {
			order = append(order, key)
		}
		edits[key] = fieldEdit{del: true}
	}

	model, _ := root["model"].(string)
	if stream, _ := root["stream"].(bool); stream {
		if _, ok := root["stream_options"]; !ok {
			set("stream_options", ordered.Obj(ordered.Field("include_usage", ordered.Bool(true))))
			root["stream_options"] = map[string]any{"include_usage": true}
		}
	}
	_, hasThinking := root["enable_thinking"]
	_, hasBudget := root["thinking_budget"]
	if !hasThinking && !hasBudget && opt.InjectThinking {
		enabled, budget, has := convert.ThinkingBudget(model, opt.Effort)
		set("enable_thinking", ordered.Bool(enabled))
		root["enable_thinking"] = enabled
		if has {
			set("thinking_budget", ordered.Int(int64(budget)))
			root["thinking_budget"] = budget
		}
	}
	_, hasMax := root["max_tokens"]
	_, hasCompletionMax := root["max_completion_tokens"]
	if !hasMax && !hasCompletionMax && opt.ApplyOutputCap {
		thinking, _ := root["enable_thinking"].(bool)
		if cap := convert.OutputCap(model, thinking); cap > 0 {
			set("max_tokens", ordered.Int(int64(cap)))
			root["max_tokens"] = cap
		}
	}
	if !opt.AllowBudgetAboveLimit && convert.FitThinkingBudget(root) {
		if value, ok := root["thinking_budget"]; ok {
			number, ok := jsonInt(value)
			if !ok {
				return nil, &Error{Status: 400, Code: "invalid_body", Message: "thinking_budget is not an integer"}
			}
			set("thinking_budget", number)
		} else {
			drop("thinking_budget")
		}
	}
	if len(order) == 0 {
		return body, nil
	}
	node, err := ordered.Parse(body)
	if err != nil || !node.IsObject() {
		return nil, &Error{Status: 400, Code: "invalid_body", Message: "request body must be a JSON object"}
	}
	for _, key := range order {
		edit := edits[key]
		if edit.del {
			node.Delete(key)
			continue
		}
		node.Set(key, edit.val)
	}
	return node.Marshal()
}

type fieldEdit struct {
	val *ordered.Value
	del bool
}

func jsonInt(value any) (*ordered.Value, bool) {
	switch n := value.(type) {
	case int:
		return ordered.Int(int64(n)), true
	case int64:
		return ordered.Int(n), true
	case json.Number:
		return ordered.Raw(n.String()), true
	default:
		return nil, false
	}
}

func validateMessages(value any) error {
	if value == nil {
		return nil
	}
	messages, ok := value.([]any)
	if !ok {
		return &Error{Status: 400, Code: "invalid_messages", Message: "messages must be an array"}
	}
	for _, item := range messages {
		msg, ok := item.(map[string]any)
		if !ok {
			return &Error{Status: 400, Code: "invalid_messages", Message: "each message must be an object"}
		}
		role, _ := msg["role"].(string)
		switch role {
		case "system", "developer", "user", "assistant", "tool":
		default:
			return &Error{Status: 400, Code: "unknown_role", Message: fmt.Sprintf("unknown role %q", role)}
		}
		if role == "tool" {
			id, _ := msg["tool_call_id"].(string)
			if id == "" {
				return &Error{Status: 400, Code: "invalid_tool_message", Message: "tool messages require tool_call_id"}
			}
		}
		if err := validateContent(msg["content"]); err != nil {
			return err
		}
		if err := validateToolCalls(msg["tool_calls"]); err != nil {
			return err
		}
	}
	return nil
}

func validateContent(value any) error {
	if value == nil {
		return nil
	}
	if _, ok := value.(string); ok {
		return nil
	}
	parts, ok := value.([]any)
	if !ok {
		return &Error{Status: 400, Code: "invalid_content", Message: "content must be a string or an array of parts"}
	}
	for _, part := range parts {
		obj, ok := part.(map[string]any)
		if !ok {
			return &Error{Status: 400, Code: "invalid_content", Message: "content parts must be objects"}
		}
		kind, _ := obj["type"].(string)
		switch kind {
		case "text", "image_url", "video_url", "input_audio":
		default:
			return &Error{Status: 400, Code: "unsupported_modality", Message: "unsupported content part"}
		}
	}
	return nil
}

func validateToolCalls(value any) error {
	if value == nil {
		return nil
	}
	calls, ok := value.([]any)
	if !ok {
		return &Error{Status: 400, Code: "invalid_tool_call", Message: "tool_calls must be an array"}
	}
	for _, call := range calls {
		obj, ok := call.(map[string]any)
		if !ok {
			return &Error{Status: 400, Code: "invalid_tool_call", Message: "tool call must be an object"}
		}
		fn, _ := obj["function"].(map[string]any)
		if fn == nil {
			return &Error{Status: 400, Code: "invalid_tool_call", Message: "tool call requires function"}
		}
		if _, ok := fn["name"].(string); !ok {
			return &Error{Status: 400, Code: "invalid_tool_call", Message: "tool call requires function.name"}
		}
		if args, exists := fn["arguments"]; exists && args != nil {
			if _, ok := args.(string); !ok {
				return &Error{Status: 400, Code: "invalid_tool_call", Message: "function.arguments must be a string"}
			}
		}
	}
	return nil
}

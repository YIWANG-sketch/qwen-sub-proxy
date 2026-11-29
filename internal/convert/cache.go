package convert

import (
	"bytes"
	"encoding/json"
	"strings"
)

// MaxCacheMarkers is the explicit-cache breakpoint limit documented by
// Model Studio. Extra markers are ignored server-side; only the last four
// take effect. The convert path drops the earlier ones so a client cannot
// exceed the limit by accident.
const MaxCacheMarkers = 4

// CacheControl is the explicit-cache marker on a chat content part.
// Type is ephemeral. TTL is omitted for the 5-minute default and is set
// only when a qwen4 model is asked for the 1-hour tier.
type CacheControl struct {
	Type string `json:"type"`
	TTL  string `json:"ttl,omitempty"`
}

// TextPart is one text content block that can carry a cache breakpoint.
type TextPart struct {
	Type         string        `json:"type"`
	Text         string        `json:"text"`
	CacheControl *CacheControl `json:"cache_control,omitempty"`
}

// AcceptCacheControl copies a client marker when it is the ephemeral type
// Model Studio documents. Other types are dropped. ttl "1h" is kept only
// for model ids that start with qwen4, matching the Qwen Code DashScope
// provider. ttl "5m" is omitted because that is the marker default.
func AcceptCacheControl(raw json.RawMessage, model string) *CacheControl {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var marker struct {
		Type string `json:"type"`
		TTL  string `json:"ttl"`
	}
	if err := json.Unmarshal(trimmed, &marker); err != nil || marker.Type != "ephemeral" {
		return nil
	}
	out := &CacheControl{Type: "ephemeral"}
	if marker.TTL == "1h" && strings.HasPrefix(model, "qwen4") {
		out.TTL = "1h"
	}
	return out
}

// ApplyToolCache moves the last Anthropic tool breakpoint onto the first
// system message. Qwen ignores cache_control on tool definitions and treats
// tools as part of the system prefix, so the marker has to sit on message
// content. A system message that already has a breakpoint is left alone.
// With no system message the tool marker is dropped rather than inventing
// a new message in front of the prompt.
func ApplyToolCache(messages []ChatMessage, tools json.RawMessage, model string) []ChatMessage {
	marker := lastToolCache(tools, model)
	if marker == nil {
		return messages
	}
	for i := range messages {
		if messages[i].Role != "system" {
			continue
		}
		if MessageHasCache(messages[i]) {
			return messages
		}
		messages[i] = StampMessage(messages[i], marker)
		return messages
	}
	return messages
}

// StampMessage puts marker on the last content block. A string body becomes
// a one-element text array, which is the shape the explicit-cache examples use.
func StampMessage(msg ChatMessage, marker *CacheControl) ChatMessage {
	if marker == nil {
		return msg
	}
	switch content := msg.Content.(type) {
	case string:
		if content == "" {
			return msg
		}
		msg.Content = []any{TextPart{Type: "text", Text: content, CacheControl: marker}}
	case []any:
		if len(content) == 0 || hasMarker(content[len(content)-1]) {
			return msg
		}
		content[len(content)-1] = addMarker(content[len(content)-1], marker)
		msg.Content = content
	}
	return msg
}

// MessageHasCache reports whether any content block already has a breakpoint.
func MessageHasCache(msg ChatMessage) bool {
	parts, ok := msg.Content.([]any)
	if !ok {
		return false
	}
	for _, part := range parts {
		if hasMarker(part) {
			return true
		}
	}
	return false
}

// TrimCacheMarkers keeps the last MaxCacheMarkers breakpoints and clears
// the earlier ones. Message order is unchanged.
func TrimCacheMarkers(messages []ChatMessage) {
	type spot struct{ i, j int }
	var spots []spot
	for i, msg := range messages {
		parts, ok := msg.Content.([]any)
		if !ok {
			continue
		}
		for j, part := range parts {
			if hasMarker(part) {
				spots = append(spots, spot{i, j})
			}
		}
	}
	if len(spots) <= MaxCacheMarkers {
		return
	}
	for _, sp := range spots[:len(spots)-MaxCacheMarkers] {
		parts := messages[sp.i].Content.([]any)
		parts[sp.j] = dropMarker(parts[sp.j])
		messages[sp.i].Content = parts
	}
}

func lastToolCache(raw json.RawMessage, model string) *CacheControl {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var tools []struct {
		CacheControl json.RawMessage `json:"cache_control"`
	}
	if err := json.Unmarshal(trimmed, &tools); err != nil {
		return nil
	}
	var last *CacheControl
	for _, tool := range tools {
		if marker := AcceptCacheControl(tool.CacheControl, model); marker != nil {
			last = marker
		}
	}
	return last
}

func hasMarker(part any) bool {
	switch p := part.(type) {
	case TextPart:
		return p.CacheControl != nil
	case map[string]any:
		_, ok := p["cache_control"]
		return ok
	default:
		return false
	}
}

func addMarker(part any, marker *CacheControl) any {
	switch p := part.(type) {
	case TextPart:
		if p.CacheControl == nil {
			p.CacheControl = marker
		}
		return p
	case map[string]any:
		if _, ok := p["cache_control"]; !ok {
			p["cache_control"] = marker
		}
		return p
	case string:
		return TextPart{Type: "text", Text: p, CacheControl: marker}
	default:
		return part
	}
}

func dropMarker(part any) any {
	switch p := part.(type) {
	case TextPart:
		p.CacheControl = nil
		return p
	case map[string]any:
		delete(p, "cache_control")
		return p
	default:
		return part
	}
}

// CacheRead returns prompt_tokens_details.cached_tokens when that key is
// present, otherwise a top-level cached_tokens. The bool is false when
// neither key was in the payload, so callers do not invent a zero.
func (u *Usage) CacheRead() (int, bool) {
	if u == nil {
		return 0, false
	}
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens != nil {
		return *u.PromptTokensDetails.CachedTokens, true
	}
	if u.TopCachedTokens != nil {
		return *u.TopCachedTokens, true
	}
	return 0, false
}

// CacheCreation returns prompt_tokens_details.cache_creation_input_tokens,
// or cache_write_tokens when only that alias is present. Qwen Code reads
// the alias; Model Studio's OpenAI-compatible examples use the longer name.
func (u *Usage) CacheCreation() (int, bool) {
	if u == nil || u.PromptTokensDetails == nil {
		return 0, false
	}
	details := u.PromptTokensDetails
	if details.CacheCreationInputTokens != nil {
		return *details.CacheCreationInputTokens, true
	}
	if details.CacheWriteTokens != nil {
		return *details.CacheWriteTokens, true
	}
	return 0, false
}

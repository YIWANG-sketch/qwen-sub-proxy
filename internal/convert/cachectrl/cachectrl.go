// Package cachectrl optionally stamps explicit cache breakpoints on a Chat
// Completions body. Mode off leaves the bytes alone. Mode auto follows the
// Qwen Code DashScope provider: the first system message, and on a streaming
// request the last message as well. A body that already has a breakpoint is
// not rewritten.
package cachectrl

import (
	"strings"

	"qwen-sub-proxy/internal/convert/ordered"
)

// Options selects explicit-cache injection.
type Options struct {
	// Mode is "off" or "auto". Any other value, including empty, is off.
	Mode string
	// TTL is "5m" or "1h". "1h" is written only for model ids with the
	// qwen4 prefix. "5m" omits ttl, which is the five-minute default.
	TTL string
}

// Apply returns body unchanged unless Mode is auto and the chat object has
// messages and no cache_control yet. Invalid JSON is returned unchanged so
// a passthrough request still reaches the gateway.
func Apply(body []byte, opt Options) []byte {
	if opt.Mode != "auto" {
		return body
	}
	root, err := ordered.Parse(body)
	if err != nil || !root.IsObject() {
		return body
	}
	messages := root.Get("messages")
	if messages == nil || !messages.IsArray() || len(messages.Array()) == 0 {
		return body
	}
	if messagesHaveMarker(messages) {
		return body
	}
	if !inject(root, messages, opt.TTL) {
		return body
	}
	out, err := root.Marshal()
	if err != nil {
		return body
	}
	return out
}

func inject(root, messages *ordered.Value, ttl string) bool {
	items := messages.Array()
	system := -1
	for i, msg := range items {
		role, ok := msg.Get("role").AsString()
		if ok && role == "system" {
			system = i
			break
		}
	}
	stream, _ := root.Get("stream").AsBool()
	targets := map[int]struct{}{}
	if system >= 0 {
		targets[system] = struct{}{}
	}
	if stream {
		targets[len(items)-1] = struct{}{}
	}
	if len(targets) == 0 {
		return false
	}
	model, _ := root.Get("model").AsString()
	marker := cacheMarker(model, ttl)
	changed := false
	for index := range targets {
		if stamp(items[index], marker) {
			changed = true
		}
	}
	return changed
}

func cacheMarker(model, ttl string) *ordered.Value {
	if ttl == "1h" && strings.HasPrefix(model, "qwen4") {
		return ordered.MustParse(`{"type":"ephemeral","ttl":"1h"}`)
	}
	return ordered.MustParse(`{"type":"ephemeral"}`)
}

func stamp(msg, marker *ordered.Value) bool {
	if msg == nil || !msg.IsObject() {
		return false
	}
	content := msg.Get("content")
	if content == nil {
		return false
	}
	if text, ok := content.AsString(); ok {
		if text == "" {
			return false
		}
		msg.Set("content", ordered.Arr(ordered.Obj(
			ordered.Field("type", ordered.Str("text")),
			ordered.Field("text", ordered.Str(text)),
			ordered.Field("cache_control", marker),
		)))
		return true
	}
	if !content.IsArray() || len(content.Array()) == 0 {
		return false
	}
	parts := content.Array()
	last := parts[len(parts)-1]
	if last == nil || !last.IsObject() || last.Get("cache_control") != nil {
		return false
	}
	last.Set("cache_control", marker)
	return true
}

func messagesHaveMarker(messages *ordered.Value) bool {
	for _, msg := range messages.Array() {
		content := msg.Get("content")
		if content == nil {
			continue
		}
		if content.IsObject() && content.Get("cache_control") != nil {
			return true
		}
		for _, part := range content.Array() {
			if part != nil && part.IsObject() && part.Get("cache_control") != nil {
				return true
			}
		}
	}
	return false
}

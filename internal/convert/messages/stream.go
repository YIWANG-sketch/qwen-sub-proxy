package messages

import (
	"encoding/json"
	"errors"
	"io"
	"strings"

	"qwen-sub-proxy/internal/convert"
)

var errStreamDone = errors.New("messages stream done")

type toolBlock struct {
	index int
	id    string
	name  string
	args  strings.Builder
	open  bool
}

type msgStream struct {
	w            io.Writer
	model        string
	id           string
	block        int
	openKind     string
	openTool     int
	thinking     strings.Builder
	text         strings.Builder
	tools        map[int]*toolBlock
	toolOrder    []int
	finishReason string
	usage        *convert.Usage
	inputSeen    bool
	started      bool
	finished     bool
}

// TranslateStream converts a chat SSE body into the Anthropic event sequence.
func TranslateStream(w io.Writer, model string, body io.Reader) error {
	state := &msgStream{
		w:     w,
		model: model,
		id:    convert.RandomID("msg_", 16),
		tools: map[int]*toolBlock{},
	}
	if err := state.start(); err != nil {
		return err
	}
	err := convert.ScanSSE(body, func(event, data string) error {
		data = strings.TrimSpace(data)
		if data == "" {
			return nil
		}
		if data == "[DONE]" {
			return errStreamDone
		}
		var chunk convert.Chunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return state.fail()
		}
		if len(chunk.Error) > 0 && string(chunk.Error) != "null" {
			return state.fail()
		}
		return state.consume(chunk)
	})
	if err == nil || errors.Is(err, errStreamDone) {
		return state.finish()
	}
	if !state.finished {
		_ = state.fail()
	}
	return err
}

// TranslateCompletion emits the Anthropic SSE sequence for a completed chat body.
func TranslateCompletion(w io.Writer, model string, body []byte) error {
	var completion convert.Completion
	if err := json.Unmarshal(body, &completion); err != nil {
		return err
	}
	delta := map[string]any{}
	finish := ""
	if len(completion.Choices) > 0 {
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
	if completion.Usage != nil {
		chunk["usage"] = completion.Usage
	}
	payload, err := convert.Marshal(chunk)
	if err != nil {
		return err
	}
	reader := strings.NewReader("data: " + string(payload) + "\n\ndata: [DONE]\n\n")
	if model == "" {
		model = completion.Model
	}
	return TranslateStream(w, model, reader)
}

func (s *msgStream) start() error {
	s.started = true
	usage := map[string]any{"input_tokens": 0, "output_tokens": 0}
	return convert.WriteEvent(s.w, "message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":            s.id,
			"type":          "message",
			"role":          "assistant",
			"content":       []any{},
			"model":         s.model,
			"stop_reason":   nil,
			"stop_sequence": nil,
			"usage":         usage,
		},
	})
}

func (s *msgStream) consume(chunk convert.Chunk) error {
	if chunk.Usage != nil {
		s.usage = chunk.Usage
		if chunk.Usage.PromptTokens > 0 {
			s.inputSeen = true
		}
	}
	if len(chunk.Choices) == 0 {
		return nil
	}
	choice := chunk.Choices[0]
	if choice.FinishReason != "" {
		s.finishReason = choice.FinishReason
	}
	delta := choice.Delta
	reasoning := delta.ReasoningContent
	if reasoning == "" {
		reasoning = delta.Reasoning
	}
	if reasoning != "" {
		if err := s.ensure("thinking", -1, "", ""); err != nil {
			return err
		}
		s.thinking.WriteString(reasoning)
		if err := s.delta(map[string]any{"type": "thinking_delta", "thinking": reasoning}); err != nil {
			return err
		}
	}
	if delta.Content != "" {
		if err := s.ensure("text", -1, "", ""); err != nil {
			return err
		}
		s.text.WriteString(delta.Content)
		if err := s.delta(map[string]any{"type": "text_delta", "text": delta.Content}); err != nil {
			return err
		}
	}
	for _, call := range delta.ToolCalls {
		if err := s.ensure("tool", call.Index, call.ID, call.Function.Name); err != nil {
			return err
		}
		if call.Function.Arguments == "" {
			continue
		}
		tool := s.tools[call.Index]
		tool.args.WriteString(call.Function.Arguments)
		if err := s.delta(map[string]any{"type": "input_json_delta", "partial_json": call.Function.Arguments}); err != nil {
			return err
		}
	}
	return nil
}

func (s *msgStream) ensure(kind string, toolIndex int, callID, name string) error {
	if kind == "tool" {
		tool := s.tools[toolIndex]
		if tool == nil {
			if err := s.closeOpen(); err != nil {
				return err
			}
			tool = &toolBlock{index: s.block, id: callID, name: name}
			s.block++
			s.tools[toolIndex] = tool
			s.toolOrder = append(s.toolOrder, toolIndex)
			s.openKind = "tool"
			s.openTool = toolIndex
			tool.open = true
			return convert.WriteEvent(s.w, "content_block_start", map[string]any{
				"type":  "content_block_start",
				"index": tool.index,
				"content_block": map[string]any{
					"type":  "tool_use",
					"id":    tool.id,
					"name":  tool.name,
					"input": map[string]any{},
				},
			})
		}
		if callID != "" && tool.id == "" {
			tool.id = callID
		}
		if name != "" && tool.name == "" {
			tool.name = name
		}
		if s.openKind != "tool" || s.openTool != toolIndex {
			if err := s.closeOpen(); err != nil {
				return err
			}
			s.openKind = "tool"
			s.openTool = toolIndex
			tool.open = true
		}
		return nil
	}
	if s.openKind == kind {
		return nil
	}
	if err := s.closeOpen(); err != nil {
		return err
	}
	s.openKind = kind
	index := s.block
	s.block++
	var block map[string]any
	if kind == "thinking" {
		block = map[string]any{"type": "thinking", "thinking": ""}
	} else {
		block = map[string]any{"type": "text", "text": ""}
	}
	return convert.WriteEvent(s.w, "content_block_start", map[string]any{
		"type":          "content_block_start",
		"index":         index,
		"content_block": block,
	})
}

func (s *msgStream) delta(delta map[string]any) error {
	index := s.block - 1
	if s.openKind == "tool" {
		if tool := s.tools[s.openTool]; tool != nil {
			index = tool.index
		}
	}
	return convert.WriteEvent(s.w, "content_block_delta", map[string]any{
		"type":  "content_block_delta",
		"index": index,
		"delta": delta,
	})
}

func (s *msgStream) closeOpen() error {
	if s.openKind == "" {
		return nil
	}
	index := s.block - 1
	if s.openKind == "tool" {
		if tool := s.tools[s.openTool]; tool != nil {
			index = tool.index
			tool.open = false
		}
	}
	s.openKind = ""
	return convert.WriteEvent(s.w, "content_block_stop", map[string]any{
		"type":  "content_block_stop",
		"index": index,
	})
}

func (s *msgStream) finish() error {
	if s.finished {
		return nil
	}
	if err := s.closeOpen(); err != nil {
		return err
	}
	usage := map[string]any{"output_tokens": 0}
	if s.usage != nil {
		usage["output_tokens"] = s.usage.CompletionTokens
		if s.inputSeen {
			usage["input_tokens"] = s.usage.PromptTokens
		}
		if n, ok := s.usage.CacheRead(); ok {
			usage["cache_read_input_tokens"] = n
		}
		if n, ok := s.usage.CacheCreation(); ok {
			usage["cache_creation_input_tokens"] = n
		}
	}
	if err := convert.WriteEvent(s.w, "message_delta", map[string]any{
		"type": "message_delta",
		"delta": map[string]any{
			"stop_reason":   stopReason(s.finishReason),
			"stop_sequence": nil,
		},
		"usage": usage,
	}); err != nil {
		return err
	}
	s.finished = true
	return convert.WriteEvent(s.w, "message_stop", map[string]any{"type": "message_stop"})
}

func (s *msgStream) fail() error {
	if s.finished {
		return errStreamDone
	}
	s.finished = true
	_ = convert.WriteEvent(s.w, "error", map[string]any{
		"type": "error",
		"error": map[string]any{
			"type":    "api_error",
			"message": "upstream stream ended unexpectedly",
		},
	})
	return errStreamDone
}

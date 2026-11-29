package responses

import (
	"encoding/json"
	"errors"
	"io"
	"strings"

	"qwen-sub-proxy/internal/convert"
)

var errStreamDone = errors.New("responses stream done")

type toolAcc struct {
	index   int
	id      string
	callID  string
	name    string
	args    strings.Builder
	started bool
	closed  bool
}

type respStream struct {
	w             io.Writer
	model         string
	id            string
	gatewayID     string
	next          int
	reasoningOn   bool
	reasoningDone bool
	reasoningIdx  int
	reasoningID   string
	reasoning     strings.Builder
	messageOn     bool
	messageDone   bool
	messageIdx    int
	messageID     string
	text          strings.Builder
	tools         map[int]*toolAcc
	toolOrder     []int
	finishReason  string
	usage         *convert.Usage
	started       bool
	finished      bool
}

// TranslateStream converts a chat SSE body into the Responses event sequence.
func TranslateStream(w io.Writer, model string, body io.Reader) error {
	state := &respStream{
		w:     w,
		model: model,
		id:    convert.RandomID("resp_", 24),
		tools: map[int]*toolAcc{},
	}
	if err := state.open(); err != nil {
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
			return state.fail("upstream stream is not valid JSON")
		}
		if len(chunk.Error) > 0 && string(chunk.Error) != "null" {
			return state.fail("upstream stream error")
		}
		return state.consume(chunk)
	})
	if err == nil || errors.Is(err, errStreamDone) {
		return state.finish()
	}
	if !state.finished {
		_ = state.fail("upstream stream ended unexpectedly")
	}
	return err
}

func (s *respStream) open() error {
	s.started = true
	if err := s.emit("response.created", map[string]any{
		"type":     "response.created",
		"response": s.snapshot("in_progress"),
	}); err != nil {
		return err
	}
	return s.emit("response.in_progress", map[string]any{
		"type":     "response.in_progress",
		"response": s.snapshot("in_progress"),
	})
}

func (s *respStream) consume(chunk convert.Chunk) error {
	if chunk.ID != "" {
		s.gatewayID = chunk.ID
	}
	if chunk.Usage != nil {
		s.usage = chunk.Usage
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
		if err := s.ensureReasoning(); err != nil {
			return err
		}
		s.reasoning.WriteString(reasoning)
		if err := s.emit("response.reasoning_summary_text.delta", map[string]any{
			"type":          "response.reasoning_summary_text.delta",
			"item_id":       s.reasoningID,
			"output_index":  s.reasoningIdx,
			"summary_index": 0,
			"delta":         reasoning,
		}); err != nil {
			return err
		}
	}
	if delta.Content != "" {
		if err := s.closeReasoning(); err != nil {
			return err
		}
		if err := s.ensureMessage(); err != nil {
			return err
		}
		s.text.WriteString(delta.Content)
		if err := s.emit("response.output_text.delta", map[string]any{
			"type":          "response.output_text.delta",
			"item_id":       s.messageID,
			"output_index":  s.messageIdx,
			"content_index": 0,
			"delta":         delta.Content,
		}); err != nil {
			return err
		}
	}
	for _, call := range delta.ToolCalls {
		if err := s.toolDelta(call.Index, call.ID, call.Function.Name, call.Function.Arguments); err != nil {
			return err
		}
	}
	return nil
}

func (s *respStream) ensureReasoning() error {
	if s.reasoningOn {
		return nil
	}
	s.reasoningOn = true
	s.reasoningIdx = s.next
	s.next++
	s.reasoningID = convert.RandomID("rs_", 12)
	return s.emit("response.output_item.added", map[string]any{
		"type":         "response.output_item.added",
		"output_index": s.reasoningIdx,
		"item": map[string]any{
			"id":      s.reasoningID,
			"type":    "reasoning",
			"status":  "in_progress",
			"summary": []any{},
		},
	})
}

func (s *respStream) closeReasoning() error {
	if !s.reasoningOn || s.reasoningDone {
		return nil
	}
	s.reasoningDone = true
	if err := s.emit("response.reasoning_summary_text.done", map[string]any{
		"type":          "response.reasoning_summary_text.done",
		"item_id":       s.reasoningID,
		"output_index":  s.reasoningIdx,
		"summary_index": 0,
		"text":          s.reasoning.String(),
	}); err != nil {
		return err
	}
	return s.emit("response.output_item.done", map[string]any{
		"type":         "response.output_item.done",
		"output_index": s.reasoningIdx,
		"item": map[string]any{
			"id":     s.reasoningID,
			"type":   "reasoning",
			"status": "completed",
			"summary": []any{map[string]any{
				"type": "summary_text",
				"text": s.reasoning.String(),
			}},
		},
	})
}

func (s *respStream) ensureMessage() error {
	if s.messageOn {
		return nil
	}
	s.messageOn = true
	s.messageIdx = s.next
	s.next++
	s.messageID = convert.RandomID("msg_", 12)
	if err := s.emit("response.output_item.added", map[string]any{
		"type":         "response.output_item.added",
		"output_index": s.messageIdx,
		"item": map[string]any{
			"id":      s.messageID,
			"type":    "message",
			"status":  "in_progress",
			"role":    "assistant",
			"content": []any{},
		},
	}); err != nil {
		return err
	}
	return s.emit("response.content_part.added", map[string]any{
		"type":          "response.content_part.added",
		"item_id":       s.messageID,
		"output_index":  s.messageIdx,
		"content_index": 0,
		"part":          map[string]any{"type": "output_text", "text": ""},
	})
}

func (s *respStream) closeMessage() error {
	if !s.messageOn || s.messageDone {
		return nil
	}
	s.messageDone = true
	text := s.text.String()
	if err := s.emit("response.output_text.done", map[string]any{
		"type":          "response.output_text.done",
		"item_id":       s.messageID,
		"output_index":  s.messageIdx,
		"content_index": 0,
		"text":          text,
	}); err != nil {
		return err
	}
	if err := s.emit("response.content_part.done", map[string]any{
		"type":          "response.content_part.done",
		"item_id":       s.messageID,
		"output_index":  s.messageIdx,
		"content_index": 0,
		"part":          map[string]any{"type": "output_text", "text": text},
	}); err != nil {
		return err
	}
	return s.emit("response.output_item.done", map[string]any{
		"type":         "response.output_item.done",
		"output_index": s.messageIdx,
		"item": map[string]any{
			"id":     s.messageID,
			"type":   "message",
			"status": "completed",
			"role":   "assistant",
			"content": []any{map[string]any{
				"type": "output_text",
				"text": text,
			}},
		},
	})
}

func (s *respStream) toolDelta(index int, callID, name, args string) error {
	tool := s.tools[index]
	if tool == nil {
		tool = &toolAcc{index: s.next, id: convert.RandomID("fc_", 12)}
		s.next++
		s.tools[index] = tool
		s.toolOrder = append(s.toolOrder, index)
	}
	if callID != "" {
		tool.callID = callID
	}
	if name != "" {
		tool.name = name
	}
	if !tool.started {
		if err := s.closeReasoning(); err != nil {
			return err
		}
		if err := s.closeMessage(); err != nil {
			return err
		}
		tool.started = true
		if err := s.emit("response.output_item.added", map[string]any{
			"type":         "response.output_item.added",
			"output_index": tool.index,
			"item": map[string]any{
				"id":        tool.id,
				"type":      "function_call",
				"status":    "in_progress",
				"call_id":   tool.callID,
				"name":      tool.name,
				"arguments": "",
			},
		}); err != nil {
			return err
		}
	}
	if args == "" {
		return nil
	}
	tool.args.WriteString(args)
	return s.emit("response.function_call_arguments.delta", map[string]any{
		"type":         "response.function_call_arguments.delta",
		"item_id":      tool.id,
		"output_index": tool.index,
		"delta":        args,
	})
}

func (s *respStream) closeTools() error {
	for _, index := range s.toolOrder {
		tool := s.tools[index]
		if tool == nil || !tool.started || tool.closed {
			continue
		}
		tool.closed = true
		if err := s.emit("response.function_call_arguments.done", map[string]any{
			"type":         "response.function_call_arguments.done",
			"item_id":      tool.id,
			"output_index": tool.index,
			"arguments":    tool.args.String(),
		}); err != nil {
			return err
		}
		if err := s.emit("response.output_item.done", map[string]any{
			"type":         "response.output_item.done",
			"output_index": tool.index,
			"item": map[string]any{
				"id":        tool.id,
				"type":      "function_call",
				"status":    "completed",
				"call_id":   tool.callID,
				"name":      tool.name,
				"arguments": tool.args.String(),
			},
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *respStream) finish() error {
	if s.finished {
		return nil
	}
	if err := s.closeReasoning(); err != nil {
		return err
	}
	if err := s.closeMessage(); err != nil {
		return err
	}
	if err := s.closeTools(); err != nil {
		return err
	}
	status, reason := completionStatus(s.finishReason)
	object := s.snapshot(status)
	if reason != "" {
		object["incomplete_details"] = map[string]any{"reason": reason}
	}
	s.finished = true
	return s.emit("response.completed", map[string]any{
		"type":     "response.completed",
		"response": object,
	})
}

func (s *respStream) fail(message string) error {
	if !s.started || s.finished {
		return errStreamDone
	}
	s.finished = true
	_ = convert.WriteEvent(s.w, "error", map[string]any{
		"type":    "error",
		"message": message,
	})
	return errStreamDone
}

func (s *respStream) emit(name string, payload any) error {
	return convert.WriteEvent(s.w, name, payload)
}

func (s *respStream) snapshot(status string) map[string]any {
	output := []any{}
	if s.reasoningOn {
		output = append(output, map[string]any{
			"id":     s.reasoningID,
			"type":   "reasoning",
			"status": itemStatus(s.reasoningDone),
			"summary": []any{map[string]any{
				"type": "summary_text",
				"text": s.reasoning.String(),
			}},
		})
	}
	if s.messageOn {
		output = append(output, map[string]any{
			"id":     s.messageID,
			"type":   "message",
			"status": itemStatus(s.messageDone),
			"role":   "assistant",
			"content": []any{map[string]any{
				"type": "output_text",
				"text": s.text.String(),
			}},
		})
	}
	for _, index := range s.toolOrder {
		tool := s.tools[index]
		if tool == nil || !tool.started {
			continue
		}
		output = append(output, map[string]any{
			"id":        tool.id,
			"type":      "function_call",
			"status":    itemStatus(tool.closed),
			"call_id":   tool.callID,
			"name":      tool.name,
			"arguments": tool.args.String(),
		})
	}
	object := map[string]any{
		"id":              s.id,
		"object":          "response",
		"status":          status,
		"model":           s.model,
		"output":          output,
		"qwen_gateway_id": s.gatewayID,
	}
	if usage := usageObject(s.usage); usage != nil {
		object["usage"] = usage
	}
	return object
}

func itemStatus(done bool) string {
	if done {
		return "completed"
	}
	return "in_progress"
}

func completionStatus(finish string) (string, string) {
	switch finish {
	case "length":
		return "incomplete", "max_output_tokens"
	case "content_filter":
		return "incomplete", "content_filter"
	default:
		return "completed", ""
	}
}

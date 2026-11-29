package convert

import "encoding/json"

// ChatMessage is one OpenAI chat message. Content is a string, an array of
// parts, or nil when the message only carries tool calls.
type ChatMessage struct {
	Role             string     `json:"role"`
	Content          any        `json:"content"`
	ReasoningContent string     `json:"reasoning_content,omitempty"`
	ToolCalls        []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string     `json:"tool_call_id,omitempty"`
}

// ToolCall is one function call on an assistant message.
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

// ToolFunction is the name and the raw argument string.
type ToolFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Usage is the subset of chat usage the translators forward.
// Pointers distinguish a present zero from a key the gateway did not send.
type Usage struct {
	PromptTokens        int            `json:"prompt_tokens"`
	CompletionTokens    int            `json:"completion_tokens"`
	PromptTokensDetails *PromptDetails `json:"prompt_tokens_details,omitempty"`
	// TopCachedTokens is the older top-level alias Qwen Code still accepts.
	TopCachedTokens *int `json:"cached_tokens,omitempty"`
}

// PromptDetails is usage.prompt_tokens_details.
// cache_creation_input_tokens is the Model Studio name. cache_write_tokens
// is the alias Qwen Code reads. cache_type is kept when a gateway sends it
// and is not invented when it does not.
type PromptDetails struct {
	CachedTokens             *int    `json:"cached_tokens,omitempty"`
	CacheCreationInputTokens *int    `json:"cache_creation_input_tokens,omitempty"`
	CacheWriteTokens         *int    `json:"cache_write_tokens,omitempty"`
	CacheType                *string `json:"cache_type,omitempty"`
}

// Completion is a non-streaming chat completion.
type Completion struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content          json.RawMessage `json:"content"`
			ReasoningContent string          `json:"reasoning_content"`
			ToolCalls        []ToolCall      `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *Usage `json:"usage"`
}

// Chunk is one streamed chat completion event.
type Chunk struct {
	ID      string `json:"id"`
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *Usage          `json:"usage"`
	Error json.RawMessage `json:"error"`
}

// TextContent returns a completion message's text. Null and non-strings are empty.
func TextContent(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return ""
	}
	return text
}

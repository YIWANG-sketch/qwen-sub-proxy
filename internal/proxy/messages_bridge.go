package proxy

import (
	"io"

	"qwen-sub-proxy/internal/config"
	"qwen-sub-proxy/internal/convert/messages"
)

func responsesPrepareMessages(body []byte, cur config.Settings) (*messages.Prepared, error) {
	return messages.Prepare(body, messages.Options{
		InjectThinking:        cur.ThinkingInject,
		Effort:                cur.ThinkingEffort,
		ApplyOutputCap:        cur.ApplyOutputCap,
		AllowBudgetAboveLimit: !cur.ClampThinkingBudget,
	})
}

func messagesFromChat(model string, body []byte) ([]byte, error) {
	return messages.FromChat(model, body)
}

func messagesTranslateStream(w io.Writer, model string, body io.Reader) error {
	return messages.TranslateStream(w, model, body)
}

func messagesTranslateCompletion(w io.Writer, model string, body []byte) error {
	return messages.TranslateCompletion(w, model, body)
}

package convert

import (
	"regexp"
	"strings"
)

var qwen3Digit = regexp.MustCompile(`^qwen3\.\d`)

// ThinkingBudget is the subscription client's thinking table.
// hasBudget is false when thinking is disabled, so the caller omits thinking_budget.
func ThinkingBudget(model, effort string) (enabled bool, budget int, hasBudget bool) {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "", "medium":
		effort = "medium"
	case "none":
		return false, 0, false
	case "low", "high", "xhigh", "max":
	default:
		effort = "medium"
	}
	wide := strings.HasPrefix(model, "qwen4-max")
	switch effort {
	case "low":
		return true, 4096, true
	case "medium":
		if wide {
			return true, 131072, true
		}
		return true, 16384, true
	case "high":
		if wide {
			return true, 131072, true
		}
		return true, 32768, true
	default:
		if wide {
			return true, 262144, true
		}
		return true, 32768, true
	}
}

// OutputCap is the client-side output limit for a model id.
// A non-qwen model returns 0, which means "do not invent a limit".
// thinking selects the qwen4-max cap: 262144 while thinking, 131072 otherwise.
func OutputCap(model string, thinking bool) int {
	if qwen3Digit.MatchString(model) {
		return 65536
	}
	if strings.HasPrefix(model, "qwen4-max") {
		if thinking {
			return 262144
		}
		return 131072
	}
	if strings.HasPrefix(model, "qwen") {
		return 32768
	}
	return 0
}

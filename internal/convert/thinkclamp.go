package convert

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"sort"
	"strconv"
)

// outputLimitKeys are the chat fields that cap completion tokens on the wire.
// The gateway reports both as max_completion_tokens. The smaller positive
// value is the one a thinking_budget must sit strictly below.
var outputLimitKeys = []string{"max_tokens", "max_completion_tokens"}

// FitThinkingBudget enforces thinking_budget < max token limit on a chat
// object. A budget that already fits is left alone. When it does not, the
// budget becomes limit-1 (at least 1). The strictest positive limit of 1
// cannot hold that budget, so the field is removed. Zero and negative limits
// are ignored. The max token fields are not raised. changed is false when the
// object was already acceptable or either side was absent.
func FitThinkingBudget(root map[string]any) (changed bool) {
	if root == nil {
		return false
	}
	budget, ok := nonNegativeInt(root["thinking_budget"])
	if !ok {
		return false
	}
	limit, ok := strictestOutputLimit(root)
	if !ok {
		return false
	}
	if budget < limit {
		return false
	}
	if limit <= 1 {
		delete(root, "thinking_budget")
		return true
	}
	root["thinking_budget"] = limit - 1
	return true
}

// ClampThinkingBudgetJSON rewrites only a conflicting top-level thinking_budget
// in a chat JSON object. Bytes are returned unchanged when the body is not a
// single JSON object or the budget already fits under the output limit.
// A successful edit replaces the number in place, or deletes the field when
// the limit cannot hold a positive budget. The rest of the document, including
// key order and unrelated whitespace, stays as the client sent it.
func ClampThinkingBudgetJSON(body []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil || root == nil {
		return body
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return body
	}
	if !FitThinkingBudget(root) {
		return body
	}
	budget, keep := int64(0), false
	if value, ok := root["thinking_budget"]; ok {
		parsed, isInt := value.(int64)
		if !isInt {
			encoded, err := Marshal(root)
			if err != nil {
				return body
			}
			return encoded
		}
		budget, keep = parsed, true
	}
	next, ok := rewriteThinkingBudget(body, budget, keep)
	if !ok {
		encoded, err := Marshal(root)
		if err != nil {
			return body
		}
		return encoded
	}
	return next
}

func strictestOutputLimit(root map[string]any) (int64, bool) {
	var limit int64
	found := false
	for _, key := range outputLimitKeys {
		value, ok := nonNegativeInt(root[key])
		if !ok || value <= 0 {
			continue
		}
		if !found || value < limit {
			limit = value
			found = true
		}
	}
	return limit, found
}

func nonNegativeInt(value any) (int64, bool) {
	switch n := value.(type) {
	case int:
		if n < 0 {
			return 0, false
		}
		return int64(n), true
	case int64:
		if n < 0 {
			return 0, false
		}
		return n, true
	case float64:
		if n < 0 || n > float64(1<<53) || n != math.Trunc(n) {
			return 0, false
		}
		return int64(n), true
	case json.Number:
		if i, err := n.Int64(); err == nil && i >= 0 {
			return i, true
		}
		f, err := n.Float64()
		if err != nil || f < 0 || f > float64(1<<53) || f != math.Trunc(f) {
			return 0, false
		}
		return int64(f), true
	default:
		return 0, false
	}
}

type budgetEdit struct {
	start  int
	end    int
	insert []byte
}

func rewriteThinkingBudget(body []byte, budget int64, keep bool) ([]byte, bool) {
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, false
	}
	var edits []budgetEdit
	replacement := []byte(":" + strconv.FormatInt(budget, 10))
	for dec.More() {
		keyStart := int(dec.InputOffset())
		keyTok, err := dec.Token()
		if err != nil {
			return nil, false
		}
		afterKey := int(dec.InputOffset())
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, false
		}
		valueEnd := int(dec.InputOffset())
		name, _ := keyTok.(string)
		if name != "thinking_budget" || !jsonNumberLiteral(raw) {
			continue
		}
		if keep {
			edits = append(edits, budgetEdit{start: afterKey, end: valueEnd, insert: replacement})
			continue
		}
		start, end := fieldDeleteRange(body, keyStart, valueEnd)
		edits = append(edits, budgetEdit{start: start, end: end})
	}
	if _, err := dec.Token(); err != nil {
		return nil, false
	}
	if len(edits) == 0 {
		return nil, false
	}
	sort.Slice(edits, func(i, j int) bool { return edits[i].start > edits[j].start })
	out := body
	for _, edit := range edits {
		if edit.start < 0 || edit.end > len(out) || edit.start > edit.end {
			return nil, false
		}
		next := make([]byte, 0, len(out)-(edit.end-edit.start)+len(edit.insert))
		next = append(next, out[:edit.start]...)
		next = append(next, edit.insert...)
		next = append(next, out[edit.end:]...)
		out = next
	}
	return out, true
}

func jsonNumberLiteral(raw []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var number json.Number
	if err := dec.Decode(&number); err != nil || number == "" {
		return false
	}
	return true
}

// fieldDeleteRange drops one object field. A field that is not first includes
// the comma that precedes it. A first field also takes the comma that follows
// it, so the surrounding object stays valid.
func fieldDeleteRange(body []byte, keyStart, valueEnd int) (int, int) {
	if keyStart < len(body) && body[keyStart] == ',' {
		return keyStart, valueEnd
	}
	j := valueEnd
	for j < len(body) && (body[j] == ' ' || body[j] == '\n' || body[j] == '\t' || body[j] == '\r') {
		j++
	}
	if j < len(body) && body[j] == ',' {
		return keyStart, j + 1
	}
	return keyStart, valueEnd
}

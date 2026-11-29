package convert

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestThinkingBudget(t *testing.T) {
	cases := []struct {
		model, effort string
		enabled       bool
		budget        int
		has           bool
	}{
		{"qwen3.8-max", "medium", true, 16384, true},
		{"qwen3.8-flash", "low", true, 4096, true},
		{"qwen3.7-plus", "high", true, 32768, true},
		{"qwen3.8-max", "max", true, 32768, true},
		{"qwen4-max", "medium", true, 131072, true},
		{"qwen4-max", "high", true, 131072, true},
		{"qwen4-max-preview", "xhigh", true, 262144, true},
		{"qwen4-max", "none", false, 0, false},
	}
	for _, tc := range cases {
		enabled, budget, has := ThinkingBudget(tc.model, tc.effort)
		if enabled != tc.enabled || budget != tc.budget || has != tc.has {
			t.Fatalf("%s %s -> %v %d %v, want %v %d %v", tc.model, tc.effort, enabled, budget, has, tc.enabled, tc.budget, tc.has)
		}
	}
}

func TestOutputCap(t *testing.T) {
	if got := OutputCap("qwen3.8-max", true); got != 65536 {
		t.Fatalf("qwen3.8 = %d", got)
	}
	if got := OutputCap("qwen4-max", true); got != 262144 {
		t.Fatalf("qwen4 thinking = %d", got)
	}
	if got := OutputCap("qwen4-max", false); got != 131072 {
		t.Fatalf("qwen4 plain = %d", got)
	}
	if got := OutputCap("qwen4.0-max-preview", true); got != 32768 {
		t.Fatalf("other qwen4 = %d", got)
	}
	if got := OutputCap("other", true); got != 0 {
		t.Fatalf("other = %d", got)
	}
}

func TestFitThinkingBudget(t *testing.T) {
	cases := []struct {
		name   string
		root   map[string]any
		budget int64
		keep   bool
	}{
		{
			name:   "qwen4 high against 64000",
			root:   map[string]any{"thinking_budget": 131072, "max_completion_tokens": 64000},
			budget: 63999,
			keep:   true,
		},
		{
			name:   "max_tokens same conflict",
			root:   map[string]any{"thinking_budget": int64(131072), "max_tokens": 64000},
			budget: 63999,
			keep:   true,
		},
		{
			name:   "equal values",
			root:   map[string]any{"thinking_budget": 64000, "max_completion_tokens": 64000},
			budget: 63999,
			keep:   true,
		},
		{
			name:   "strictest of two limits",
			root:   map[string]any{"thinking_budget": 500, "max_tokens": 100, "max_completion_tokens": 64000},
			budget: 99,
			keep:   true,
		},
		{
			name:   "already below",
			root:   map[string]any{"thinking_budget": 4096, "max_completion_tokens": 64000},
			budget: 4096,
			keep:   true,
		},
		{
			name:   "limit two keeps one",
			root:   map[string]any{"thinking_budget": 9, "max_tokens": 2},
			budget: 1,
			keep:   true,
		},
		{
			name: "limit one drops the field",
			root: map[string]any{"thinking_budget": 131072, "max_tokens": 1},
			keep: false,
		},
		{
			name:   "no limit",
			root:   map[string]any{"thinking_budget": 131072},
			budget: 131072,
			keep:   true,
		},
		{
			name:   "non positive limit ignored",
			root:   map[string]any{"thinking_budget": 8, "max_tokens": 0, "max_completion_tokens": -5},
			budget: 8,
			keep:   true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			limits := map[string]any{}
			for _, key := range []string{"max_tokens", "max_completion_tokens"} {
				if value, ok := tc.root[key]; ok {
					limits[key] = value
				}
			}
			FitThinkingBudget(tc.root)
			got, ok := tc.root["thinking_budget"]
			if tc.keep != ok {
				t.Fatalf("keep = %v, want %v (value %v)", ok, tc.keep, got)
			}
			if !tc.keep {
				return
			}
			n, ok := nonNegativeInt(got)
			if !ok || n != tc.budget {
				t.Fatalf("budget = %v, want %d", got, tc.budget)
			}
			for key, want := range limits {
				if tc.root[key] != want {
					t.Fatalf("%s = %v, want %v", key, tc.root[key], want)
				}
			}
		})
	}
}

func TestClampThinkingBudgetJSON(t *testing.T) {
	const production = `{"model":"qwen4-max","stream":false,"max_completion_tokens":64000,"thinking_budget":131072,"messages":[{"role":"user","content":"hi"}]}`
	const productionWant = `{"model":"qwen4-max","stream":false,"max_completion_tokens":64000,"thinking_budget":63999,"messages":[{"role":"user","content":"hi"}]}`
	if got := string(ClampThinkingBudgetJSON([]byte(production))); got != productionWant {
		t.Fatalf("production = %s", got)
	}
	stream := `{"model":"qwen4-max","stream":true,"max_tokens":64000,"thinking_budget":131072}`
	streamWant := `{"model":"qwen4-max","stream":true,"max_tokens":64000,"thinking_budget":63999}`
	if got := string(ClampThinkingBudgetJSON([]byte(stream))); got != streamWant {
		t.Fatalf("stream = %s", got)
	}
	spaced := "{\n  \"thinking_budget\" : 131072,\n  \"max_completion_tokens\": 64000\n}"
	spacedWant := "{\n  \"thinking_budget\":63999,\n  \"max_completion_tokens\": 64000\n}"
	if got := string(ClampThinkingBudgetJSON([]byte(spaced))); got != spacedWant {
		t.Fatalf("spaced = %s", got)
	}
	fraction := `{"max_completion_tokens":64000,"thinking_budget":131072.0,"note":"budget 131072"}`
	fractionWant := `{"max_completion_tokens":64000,"thinking_budget":63999,"note":"budget 131072"}`
	if got := string(ClampThinkingBudgetJSON([]byte(fraction))); got != fractionWant {
		t.Fatalf("fraction = %s", got)
	}
	nested := `{"max_tokens":64000,"extra":{"thinking_budget":131072},"thinking_budget":131072}`
	nestedWant := `{"max_tokens":64000,"extra":{"thinking_budget":131072},"thinking_budget":63999}`
	if got := string(ClampThinkingBudgetJSON([]byte(nested))); got != nestedWant {
		t.Fatalf("nested = %s", got)
	}
	both := `{"max_tokens":100,"max_completion_tokens":64000,"thinking_budget":500}`
	bothWant := `{"max_tokens":100,"max_completion_tokens":64000,"thinking_budget":99}`
	if got := string(ClampThinkingBudgetJSON([]byte(both))); got != bothWant {
		t.Fatalf("both limits = %s", got)
	}
	unchanged := `{"model":"qwen4-max","reasoning_effort":"high","max_completion_tokens":64000,"messages":[]}`
	if got := string(ClampThinkingBudgetJSON([]byte(unchanged))); got != unchanged {
		t.Fatalf("effort only = %s", got)
	}
	fits := `{"max_completion_tokens":64000,"thinking_budget":4096}`
	if got := string(ClampThinkingBudgetJSON([]byte(fits))); got != fits {
		t.Fatalf("already legal = %s", got)
	}
	if got := ClampThinkingBudgetJSON([]byte(`not json`)); string(got) != `not json` {
		t.Fatalf("invalid = %s", got)
	}
	if got := string(ClampThinkingBudgetJSON([]byte(`[]`))); got != `[]` {
		t.Fatalf("array = %s", got)
	}
	dup := `{"thinking_budget":1,"max_tokens":10,"thinking_budget":131072}`
	dupWant := `{"thinking_budget":9,"max_tokens":10,"thinking_budget":9}`
	if got := string(ClampThinkingBudgetJSON([]byte(dup))); got != dupWant {
		t.Fatalf("duplicate = %s", got)
	}

	dropped := []string{
		`{"max_tokens":1,"thinking_budget":131072}`,
		`{"thinking_budget":131072,"max_tokens":1}`,
		`{"model":"qwen4-max","thinking_budget":9,"max_completion_tokens":1,"stream":true}`,
	}
	for _, body := range dropped {
		got := ClampThinkingBudgetJSON([]byte(body))
		var root map[string]any
		if err := json.Unmarshal(got, &root); err != nil {
			t.Fatalf("dropped %s: %v (%s)", body, err, got)
		}
		if _, ok := root["thinking_budget"]; ok {
			t.Fatalf("dropped %s still has budget: %s", body, got)
		}
		if bytes.Contains(got, []byte("131072")) || bytes.Contains(got, []byte(`"thinking_budget"`)) {
			t.Fatalf("dropped %s left the field: %s", body, got)
		}
	}
	limitTwo := `{"max_tokens":2,"thinking_budget":9}`
	if got := string(ClampThinkingBudgetJSON([]byte(limitTwo))); got != `{"max_tokens":2,"thinking_budget":1}` {
		t.Fatalf("limit two = %s", got)
	}
}

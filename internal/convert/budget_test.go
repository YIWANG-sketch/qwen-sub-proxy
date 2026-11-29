package convert

import "testing"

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

package cachectrl

import (
	"bytes"
	"strings"
	"testing"
)

func TestOffIsByteIdentical(t *testing.T) {
	body := []byte("{\n  \"model\": \"m\", \"messages\": [{\"role\":\"user\",\"content\":\"a<b\"}]\n}")
	for _, mode := range []string{"", "off", "nope"} {
		out := Apply(body, Options{Mode: mode})
		if !bytes.Equal(out, body) {
			t.Fatalf("mode %q rewrote the body: %s", mode, out)
		}
	}
	out := Apply([]byte(`not json`), Options{Mode: "auto"})
	if string(out) != `not json` {
		t.Fatalf("invalid json was rewritten: %s", out)
	}
}

func TestAutoStampsSystemAndStreamingTail(t *testing.T) {
	body := []byte(`{"tools":[{"type":"function","function":{"parameters":{"z":1,"a":2},"name":"t"}}],"model":"qwen3.8-max","messages":[{"role":"system","content":"sys"},{"role":"user","content":"a<b"}]}`)
	out := Apply(body, Options{Mode: "auto", TTL: "1h"})
	text := string(out)
	if !strings.Contains(text, `"z":1,"a":2`) || strings.Contains(text, `\u003c`) {
		t.Fatalf("rewrote nested order or escaped text: %s", text)
	}
	if strings.Index(text, `"tools"`) > strings.Index(text, `"model"`) {
		t.Fatalf("top-level keys moved: %s", text)
	}
	if strings.Count(text, `"cache_control"`) != 1 {
		t.Fatalf("marker count = %d\n%s", strings.Count(text, `"cache_control"`), text)
	}
	if strings.Contains(text, `"ttl"`) {
		t.Fatalf("qwen3.8 was given ttl: %s", text)
	}
	if strings.Contains(text, `"content":"sys"`) {
		t.Fatalf("system stayed a string: %s", text)
	}

	stream := Apply([]byte(`{"model":"qwen4-max","stream":true,"messages":[{"role":"system","content":"sys"},{"role":"user","content":"hi"}]}`), Options{Mode: "auto", TTL: "1h"})
	if strings.Count(string(stream), `"cache_control"`) != 2 || !strings.Contains(string(stream), `"ttl":"1h"`) {
		t.Fatalf("stream markers = %s", stream)
	}
}

func TestAutoLeavesClientMarkersUntouched(t *testing.T) {
	body := []byte(`{"model":"qwen4-max","stream":true,"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`)
	out := Apply(body, Options{Mode: "auto", TTL: "1h"})
	if !bytes.Equal(out, body) {
		t.Fatalf("client marker was rewritten:\n%s", out)
	}
}

func TestAutoSkipsAToolPropertyNamedCacheControl(t *testing.T) {
	body := []byte(`{"model":"m","messages":[{"role":"system","content":"rules"},{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"parameters":{"properties":{"cache_control":{"type":"string"}}}}}]}`)
	out := Apply(body, Options{Mode: "auto"})
	if strings.Count(string(out), `"cache_control"`) != 2 {
		t.Fatalf("tool schema blocked or duplicated injection: %s", out)
	}
}

package ordered

import (
	"bytes"
	"testing"
)

func TestRoundTripKeepsKeyOrderNumbersAndAngles(t *testing.T) {
	in := []byte(`{"z":1,"a":{"b":2,"a":3},"n":1.0,"s":"a<b&c"}`)
	value, err := Parse(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := value.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out, in) {
		t.Fatalf("marshal = %s", out)
	}
}

func TestSetKeepsPositionAndDeleteRemovesTheKey(t *testing.T) {
	value, err := Parse([]byte(`{"z":1,"a":2}`))
	if err != nil {
		t.Fatal(err)
	}
	value.Set("a", Int(9))
	value.Set("m", Str("x"))
	value.Delete("z")
	out, err := value.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != `{"a":9,"m":"x"}` {
		t.Fatalf("marshal = %s", out)
	}
}

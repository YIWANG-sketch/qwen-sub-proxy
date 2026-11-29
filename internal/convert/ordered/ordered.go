// Package ordered parses and emits JSON objects without sorting keys.
// Prefix caches key off a stable byte prefix, so a rewrite that only adds
// a field must leave every other key where the client put it.
package ordered

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
)

// Value is one JSON value. Object keys stay in input order.
type Value struct {
	kind byte // 'l' literal, 'o' object, 'a' array
	lit  []byte
	keys []string
	obj  map[string]*Value
	arr  []*Value
}

// Parse decodes one JSON value. Numbers keep the literal text the client sent.
func Parse(data []byte) (*Value, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	value, err := parseValue(dec)
	if err != nil {
		return nil, err
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing json")
	}
	return value, nil
}

// MustParse parses a constant. It panics when the constant is not valid JSON.
func MustParse(data string) *Value {
	value, err := Parse([]byte(data))
	if err != nil {
		panic(err)
	}
	return value
}

// IsObject reports whether v is a JSON object.
func (v *Value) IsObject() bool { return v != nil && v.kind == 'o' }

// IsArray reports whether v is a JSON array.
func (v *Value) IsArray() bool { return v != nil && v.kind == 'a' }

// Array returns the elements of a JSON array.
func (v *Value) Array() []*Value {
	if v == nil || v.kind != 'a' {
		return nil
	}
	return v.arr
}

// Get returns an object member, or nil when the key is absent.
func (v *Value) Get(key string) *Value {
	if v == nil || v.kind != 'o' {
		return nil
	}
	return v.obj[key]
}

// Set inserts or replaces a member. A new key is appended. An existing key
// keeps its position.
func (v *Value) Set(key string, child *Value) {
	if v == nil || v.kind != 'o' || child == nil {
		return
	}
	if v.obj == nil {
		v.obj = map[string]*Value{}
	}
	if _, ok := v.obj[key]; ok {
		v.obj[key] = child
		return
	}
	v.keys = append(v.keys, key)
	v.obj[key] = child
}

// Delete removes a member and leaves the other keys in place.
func (v *Value) Delete(key string) {
	if v == nil || v.kind != 'o' {
		return
	}
	if _, ok := v.obj[key]; !ok {
		return
	}
	delete(v.obj, key)
	kept := v.keys[:0]
	for _, name := range v.keys {
		if name != key {
			kept = append(kept, name)
		}
	}
	v.keys = kept
}

// AsString returns a JSON string literal.
func (v *Value) AsString() (string, bool) {
	if v == nil || v.kind != 'l' || len(v.lit) == 0 || v.lit[0] != '"' {
		return "", false
	}
	var text string
	if err := json.Unmarshal(v.lit, &text); err != nil {
		return "", false
	}
	return text, true
}

// AsBool returns a JSON boolean literal.
func (v *Value) AsBool() (bool, bool) {
	if v == nil || v.kind != 'l' {
		return false, false
	}
	switch string(v.lit) {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return false, false
	}
}

// Marshal emits compact JSON. '&', '<' and '>' are left as characters.
func (v *Value) Marshal() ([]byte, error) {
	if v == nil {
		return nil, errors.New("nil json")
	}
	var buf bytes.Buffer
	if err := v.write(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Str encodes a JSON string.
func Str(text string) *Value {
	return &Value{kind: 'l', lit: encodeString(text)}
}

// Bool encodes a JSON boolean.
func Bool(value bool) *Value {
	if value {
		return &Value{kind: 'l', lit: []byte("true")}
	}
	return &Value{kind: 'l', lit: []byte("false")}
}

// Int encodes a JSON integer.
func Int(value int64) *Value {
	return &Value{kind: 'l', lit: []byte(strconv.FormatInt(value, 10))}
}

// Raw wraps a literal that is already JSON.
func Raw(literal string) *Value {
	return &Value{kind: 'l', lit: []byte(literal)}
}

// KV is one object member in source order.
type KV struct {
	Key   string
	Value *Value
}

// Field builds one object member.
func Field(key string, value *Value) KV {
	return KV{Key: key, Value: value}
}

// Obj builds an object.
func Obj(pairs ...KV) *Value {
	value := &Value{kind: 'o', obj: map[string]*Value{}}
	for _, pair := range pairs {
		value.Set(pair.Key, pair.Value)
	}
	return value
}

// Arr builds an array.
func Arr(items ...*Value) *Value {
	return &Value{kind: 'a', arr: items}
}

func parseValue(dec *json.Decoder) (*Value, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			return parseObject(dec)
		case '[':
			return parseArray(dec)
		default:
			return nil, fmt.Errorf("unexpected delimiter")
		}
	case string:
		return Str(t), nil
	case json.Number:
		return Raw(t.String()), nil
	case bool:
		return Bool(t), nil
	case nil:
		return Raw("null"), nil
	default:
		return nil, fmt.Errorf("unexpected token %T", tok)
	}
}

func parseObject(dec *json.Decoder) (*Value, error) {
	value := &Value{kind: 'o', obj: map[string]*Value{}}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, errors.New("object key is not a string")
		}
		child, err := parseValue(dec)
		if err != nil {
			return nil, err
		}
		if _, exists := value.obj[key]; exists {
			value.obj[key] = child
			continue
		}
		value.keys = append(value.keys, key)
		value.obj[key] = child
	}
	end, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := end.(json.Delim)
	if !ok || delim != '}' {
		return nil, errors.New("object did not end")
	}
	return value, nil
}

func parseArray(dec *json.Decoder) (*Value, error) {
	value := &Value{kind: 'a'}
	for dec.More() {
		child, err := parseValue(dec)
		if err != nil {
			return nil, err
		}
		value.arr = append(value.arr, child)
	}
	end, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := end.(json.Delim)
	if !ok || delim != ']' {
		return nil, errors.New("array did not end")
	}
	return value, nil
}

func (v *Value) write(buf *bytes.Buffer) error {
	switch v.kind {
	case 'l':
		buf.Write(v.lit)
		return nil
	case 'o':
		buf.WriteByte('{')
		for i, key := range v.keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			buf.Write(encodeString(key))
			buf.WriteByte(':')
			if err := v.obj[key].write(buf); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
		return nil
	case 'a':
		buf.WriteByte('[')
		for i, child := range v.arr {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := child.write(buf); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
		return nil
	default:
		return errors.New("empty json value")
	}
}

func encodeString(text string) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(text); err != nil {
		return []byte(`""`)
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}

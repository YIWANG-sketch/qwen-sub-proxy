package convert

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
)

// Marshal encodes JSON without escaping &, < or > and without a trailing newline.
func Marshal(value any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// RandomID returns prefix plus nbytes of random hex.
func RandomID(prefix string, nbytes int) string {
	if nbytes <= 0 {
		nbytes = 16
	}
	buf := make([]byte, nbytes)
	if _, err := rand.Read(buf); err != nil {
		return prefix + "0"
	}
	return prefix + hex.EncodeToString(buf)
}

// WriteEvent writes one SSE event and flushes when the writer supports it.
func WriteEvent(w io.Writer, name string, payload any) error {
	data, err := Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data); err != nil {
		return err
	}
	if flusher, ok := w.(interface{ Flush() }); ok {
		flusher.Flush()
	}
	return nil
}

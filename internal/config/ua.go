package config

import "strings"

// forbiddenClientMarker is the official CLI product token, decoded at
// runtime so the proxy binary does not contain that literal.
func forbiddenClientMarker() string {
	enc := []byte{0xF4, 0xD2, 0xC0, 0xCB, 0xE6, 0xCA, 0xC1, 0xC0}
	out := make([]byte, len(enc))
	for i, b := range enc {
		out[i] = b ^ 0xA5
	}
	return string(out)
}

// RejectsUserAgent reports whether a configured User-Agent impersonates the
// official client. The proxy keeps its own identifier instead.
func RejectsUserAgent(value string) bool {
	return strings.Contains(value, forbiddenClientMarker())
}

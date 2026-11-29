package convert

import (
	"bufio"
	"errors"
	"io"
	"strings"
)

// ScanSSE reads an event stream and calls fn for every event. A nil error
// from fn continues. fn's error is returned as-is, including io.EOF, which
// stops the scan without being wrapped.
func ScanSSE(r io.Reader, fn func(event, data string) error) error {
	reader := bufio.NewReader(r)
	var event string
	var data []string
	flush := func() error {
		if event == "" && len(data) == 0 {
			return nil
		}
		err := fn(event, strings.Join(data, "\n"))
		event = ""
		data = nil
		return err
	}
	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimRight(line, "\r\n")
			switch {
			case line == "":
				if ferr := flush(); ferr != nil {
					return ferr
				}
			case strings.HasPrefix(line, ":"):
			case strings.HasPrefix(line, "data:"):
				data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			case strings.HasPrefix(line, "event:"):
				event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if ferr := flush(); ferr != nil {
					return ferr
				}
				return nil
			}
			return err
		}
	}
}

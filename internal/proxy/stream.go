package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"time"
)

// streamBody copies an upstream SSE body to the client and flushes after
// every chunk so the client sees tokens as they are produced. An abnormal end
// of the upstream stream is reported as an SSE error event, otherwise the
// client could not tell a truncated stream from a completed one.
func streamBody(w http.ResponseWriter, body io.Reader) {
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 4096)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				writeStreamError(w, flusher, err)
			}
			return
		}
	}
}

// streamBodyWatched copies an SSE body and cancels the upstream request when
// the stream is idle or older than the configured lifetime. Zero durations
// keep the unwatched copy used by the default configuration.
func streamBodyWatched(ctx context.Context, cancel context.CancelFunc, w http.ResponseWriter, body io.Reader, idle, maxLife time.Duration) {
	if cancel == nil || (idle <= 0 && maxLife <= 0) {
		streamBody(w, body)
		return
	}
	var read atomic.Int64
	done := make(chan struct{})
	defer close(done)
	go func() {
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		start := time.Now()
		last := time.Now()
		var seen int64
		for {
			select {
			case <-ctx.Done():
				return
			case <-done:
				return
			case <-ticker.C:
				count := read.Load()
				if count != seen {
					seen = count
					last = time.Now()
				}
				if maxLife > 0 && time.Since(start) > maxLife {
					cancel()
					return
				}
				if idle > 0 && time.Since(last) > idle {
					cancel()
					return
				}
			}
		}
	}()
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 4096)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			read.Add(int64(n))
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && ctx.Err() == nil {
				writeStreamError(w, flusher, err)
			}
			return
		}
	}
}

// countingReader records how many bytes a converted stream has pulled so an
// idle watchdog can cancel the upstream request.
type countingReader struct {
	r io.Reader
	n atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.n.Add(int64(n))
	}
	return n, err
}

// watchStreamLimits cancels the upstream request when the counted reader goes
// idle or the stream outlives maxLife. A zero duration disables that limit.
func watchStreamLimits(ctx context.Context, cancel context.CancelFunc, counter *atomic.Int64, idle, maxLife time.Duration) func() {
	if cancel == nil || counter == nil || (idle <= 0 && maxLife <= 0) {
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		start := time.Now()
		last := time.Now()
		var seen int64
		for {
			select {
			case <-ctx.Done():
				return
			case <-done:
				return
			case <-ticker.C:
				count := counter.Load()
				if count != seen {
					seen = count
					last = time.Now()
				}
				if maxLife > 0 && time.Since(start) > maxLife {
					cancel()
					return
				}
				if idle > 0 && time.Since(last) > idle {
					cancel()
					return
				}
			}
		}
	}()
	return func() {
		select {
		case <-done:
		default:
			close(done)
		}
	}
}

// writeStreamError emits a final SSE error event.
func writeStreamError(w http.ResponseWriter, flusher http.Flusher, err error) {
	payload, marshalErr := json.Marshal(errorEnvelope{Error: errorBody{
		Message: "upstream stream ended unexpectedly: " + err.Error(),
		Type:    "upstream_error",
		Code:    "stream_interrupted",
	}})
	if marshalErr != nil {
		return
	}
	_, _ = w.Write([]byte("data: " + string(payload) + "\n\n"))
	if flusher != nil {
		flusher.Flush()
	}
}

package draftstream

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

type Source func(ctx context.Context) (draft json.RawMessage, done bool, err error)

type Options struct {
	Poll, Bound time.Duration
	Clock       clock.Clock
}

func Serve(w http.ResponseWriter, r *http.Request, o Options, read Source) {
	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	send := func(event string, data []byte) bool {
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
			return false
		}
		if flusher != nil {
			flusher.Flush()
		}
		return true
	}
	ctx := r.Context()
	end := o.Clock.Now().Add(o.Bound)
	sent := []byte("null")
	for {
		draft, done, err := read(ctx)
		if err != nil {
			return
		}
		var compact bytes.Buffer
		if len(draft) == 0 || json.Compact(&compact, draft) != nil {
			compact.Reset()
			compact.WriteString("null")
		}
		if !done && !bytes.Equal(compact.Bytes(), sent) {
			sent = bytes.Clone(compact.Bytes())
			if !send("draft", sent) {
				return
			}
		}
		if done || !o.Clock.Now().Before(end) {
			send("end", []byte("{}"))
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-o.Clock.After(o.Poll):
		}
	}
}

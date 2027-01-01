// Package draftstream serves a model aid's draft as it is written: a text/event-stream whose
// frames are `event: draft` with the whole draft so far as JSON, each time it changes, and one
// last `event: end`. A reader that connects again gets the whole draft at once, so it needs no
// resume id. The route keeps its own authorization and the Source that reads its row.
package draftstream

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
)

// Source reads the run's draft so far (JSON null for none) and whether the run is done.
type Source func(ctx context.Context) (draft json.RawMessage, done bool, err error)

// Poll is how often a stream looks for more of a draft.
const Poll = 200 * time.Millisecond

// Options are how Serve reads: each Poll, for at most Bound, on Clock.
type Options struct {
	Poll, Bound time.Duration
	Clock       clock.Clock
}

// Serve answers r with the event stream of read's draft: a draft frame each time the draft
// differs from the last one sent (a run's first null is none), and an end frame once read says
// the run is done or Bound has passed. Each read is followed by one frame at most, so read can
// judge the reader again before every frame, however long the client took over the last one. The
// header goes out before the first read: net/http reads the rest of the request's body before it
// sends one, and a client can hold that body back. The read that ends the stream sends no draft:
// the reader keeps the last one until it reads the run's state, rather than a cleared draft for a
// moment first. It returns when the reader goes or w cannot be flushed, and, where read fails, with
// no end frame, so the reader reads the run's row itself.
func Serve(w http.ResponseWriter, r *http.Request, o Options, read Source) {
	stream := http.NewResponseController(w)
	httpanswer.Declare(w, httpanswer.EventStream)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	// A proxy that buffers the response holds the words back until the run ends.
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	send := func(event string, data []byte) bool {
		httpanswer.BeginFrame(w)
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
			return false
		}
		return stream.Flush() == nil
	}
	if stream.Flush() != nil {
		return
	}
	ctx := r.Context()
	end := o.Clock.Now().Add(o.Bound)
	sent := []byte("null")
	for {
		draft, done, err := read(ctx)
		if err != nil {
			return
		}
		if done || !o.Clock.Now().Before(end) {
			send("end", []byte("{}"))
			return
		}
		var compact bytes.Buffer
		if len(draft) == 0 || json.Compact(&compact, draft) != nil {
			compact.Reset()
			compact.WriteString("null")
		}
		if !bytes.Equal(compact.Bytes(), sent) {
			sent = bytes.Clone(compact.Bytes())
			if !send("draft", sent) {
				return
			}
		}
		if o.Clock.Sleep(ctx, o.Poll) != nil {
			return
		}
	}
}

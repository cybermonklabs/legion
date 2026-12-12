package kvwatchtest

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
)

// HeldStreamRead is a JetStream that holds the one read of a bucket's stream (Stream, the
// STREAM.INFO a watcher reads) that comes first after Hold: Reached closes as that read begins,
// the read goes on to the server only once the test lets it go (Let, which the test's cleanup
// calls too), whatever its context, and Returned closes as it returns. Every other read goes
// straight through. A watcher reads its stream through it when the test builds the watcher's
// handle on it (bus.NewKeyValue).
type HeldStreamRead struct {
	jetstream.JetStream
	armed                      atomic.Bool
	reached, release, returned chan struct{}
	once                       sync.Once
}

// NewHeldStreamRead is streams with nothing held yet, whose held read t's cleanup lets go.
func NewHeldStreamRead(t testing.TB, streams jetstream.JetStream) *HeldStreamRead {
	h := &HeldStreamRead{JetStream: streams,
		reached: make(chan struct{}), release: make(chan struct{}), returned: make(chan struct{})}
	t.Cleanup(h.Let)
	return h
}

// Hold makes the next read of the stream the one held. A HeldStreamRead holds one read in all, so
// a test calls Hold once.
func (h *HeldStreamRead) Hold() { h.armed.Store(true) }

// Let lets the held read go. A second Let does nothing.
func (h *HeldStreamRead) Let() { h.once.Do(func() { close(h.release) }) }

// Reached closes as the held read begins, before it is sent.
func (h *HeldStreamRead) Reached() <-chan struct{} { return h.reached }

// Returned closes as the held read returns, once Let let it go.
func (h *HeldStreamRead) Returned() <-chan struct{} { return h.returned }

// Stream is jetstream.JetStream's, held as HeldStreamRead says.
func (h *HeldStreamRead) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	if !h.armed.CompareAndSwap(true, false) {
		return h.JetStream.Stream(ctx, name)
	}
	defer close(h.returned)
	close(h.reached)
	<-h.release
	return h.JetStream.Stream(ctx, name)
}

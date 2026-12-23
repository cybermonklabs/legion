package kvwatchtest

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
)

type HeldStreamRead struct {
	jetstream.JetStream
	armed                      atomic.Bool
	reached, release, returned chan struct{}
	once                       sync.Once
}

func NewHeldStreamRead(t testing.TB, streams jetstream.JetStream) *HeldStreamRead {
	h := &HeldStreamRead{JetStream: streams,
		reached: make(chan struct{}), release: make(chan struct{}), returned: make(chan struct{})}
	t.Cleanup(h.Let)
	return h
}

func (h *HeldStreamRead) Hold() { h.armed.Store(true) }

func (h *HeldStreamRead) Let() { h.once.Do(func() { close(h.release) }) }

func (h *HeldStreamRead) Reached() <-chan struct{} { return h.reached }

func (h *HeldStreamRead) Returned() <-chan struct{} { return h.returned }

func (h *HeldStreamRead) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	if !h.armed.CompareAndSwap(true, false) {
		return h.JetStream.Stream(ctx, name)
	}
	defer close(h.returned)
	close(h.reached)
	<-h.release
	return h.JetStream.Stream(ctx, name)
}

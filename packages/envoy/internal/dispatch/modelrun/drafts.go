package modelrun

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

type Drafts struct {
	every time.Duration
	clock clock.Clock
	write func(ctx context.Context, draft json.RawMessage, first bool) error

	mu       sync.Mutex
	held     json.RawMessage
	last     time.Time
	trailing clock.Timer
	armed    int
	shown    bool
	failed   error
}

func NewDrafts(every time.Duration, c clock.Clock, write func(ctx context.Context, draft json.RawMessage, first bool) error) *Drafts {
	return &Drafts{every: every, clock: c, write: write}
}

func (d *Drafts) Put(ctx context.Context, draft json.RawMessage) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.held = draft
	if d.trailing != nil {
		return
	}
	if wait := d.last.Add(d.every).Sub(d.clock.Now()); !d.last.IsZero() && wait > 0 {
		d.armed++
		armed := d.armed
		d.trailing = d.clock.AfterFunc(wait, func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.trailing == nil || d.armed != armed {
				return
			}
			d.trailing = nil
			d.writeHeld(ctx)
		})
		return
	}
	d.writeHeld(ctx)
}

func (d *Drafts) Reset(ctx context.Context) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopTrailing()
	d.held = nil
	d.last = d.clock.Now()
	d.keep(d.write(ctx, json.RawMessage("null"), false))
}

func (d *Drafts) Flush(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopTrailing()
	d.writeHeld(ctx)
	return d.failed
}

func (d *Drafts) writeHeld(ctx context.Context) {
	if d.held == nil {
		return
	}
	draft, first := d.held, !d.shown
	d.held, d.shown, d.last = nil, true, d.clock.Now()
	d.keep(d.write(ctx, draft, first))
}

func (d *Drafts) stopTrailing() {
	if d.trailing != nil {
		d.trailing.Stop()
		d.trailing = nil
		d.armed++
	}
}

func (d *Drafts) keep(err error) {
	if err != nil && d.failed == nil {
		d.failed = err
	}
}

func Beat(ctx context.Context, every time.Duration, c clock.Clock, write func(context.Context) error) (stop func()) {
	done, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-c.After(every):
				_ = write(ctx)
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() { close(done) })
		<-ended
	}
}

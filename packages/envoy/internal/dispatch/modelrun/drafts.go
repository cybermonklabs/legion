package modelrun

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

// Drafts writes a run's draft as the model writes it, at most once each period: a model streams a
// snapshot about every 50 ms, and a reader polls the draft, so each snapshot need not be a write.
// It is safe for one writer of drafts and its own timer at once.
type Drafts struct {
	every time.Duration
	clock clock.Clock
	write func(ctx context.Context, draft json.RawMessage, first bool) error

	mu sync.Mutex
	// held is the newest draft not yet written, nil for none.
	held json.RawMessage
	// last is when the last write was made, zero before the first.
	last time.Time
	// trailing is the write armed for held once the period since last has passed, nil for none,
	// and armed counts the writes armed, so a write that fires after it was stopped does nothing.
	trailing clock.Timer
	armed    int
	// shown is whether a draft, not a reset, has been written.
	shown bool
	// failed is the first error a write answered.
	failed error
}

// NewDrafts is a Drafts that writes through write each period of every on c. write is told first
// for the run's first draft, the one whose time is its first words'.
func NewDrafts(every time.Duration, c clock.Clock, write func(ctx context.Context, draft json.RawMessage, first bool) error) *Drafts {
	return &Drafts{every: every, clock: c, write: write}
}

// Put holds draft as the newest one and writes it now where the period since the last write has
// passed, else once it passes.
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

// Reset starts the run's next try: it drops the draft held and writes null, so no draft of the try
// before is shown after it.
func (d *Drafts) Reset(ctx context.Context) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopTrailing()
	d.held = nil
	d.last = d.clock.Now()
	d.keep(d.write(ctx, json.RawMessage("null"), false))
}

// Flush writes the draft held, if any, and answers the first error a write answered.
func (d *Drafts) Flush(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopTrailing()
	d.writeHeld(ctx)
	return d.failed
}

// writeHeld writes the draft held, under d.mu.
func (d *Drafts) writeHeld(ctx context.Context) {
	if d.held == nil {
		return
	}
	draft, first := d.held, !d.shown
	d.held, d.shown, d.last = nil, true, d.clock.Now()
	d.keep(d.write(ctx, draft, first))
}

// stopTrailing stops the write armed for the draft held, under d.mu.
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

// Beat writes a run's heartbeat each period of every on c, the first one period from now, until
// stop is called or ctx ends; stop returns once no write is in progress. A write that fails is
// tried again at the next beat.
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

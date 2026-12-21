package router

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"
)

// lanes send the copy steps Run routes. Each partition a routed source concerns has a lane, a
// goroutine that sends the partition's copy steps in source order, each once the owner has
// confirmed the one before (copyTo), beside every other partition's: no copy step waits for another
// partition's confirmation, so after a takeover the sources of different partitions resume
// together. A lane holds at most Config.Batch copy steps its owner has not confirmed (room), the
// most the owner's window takes above its checkpoint. The router's goroutine routes and commits
// meanwhile, sharing with the lanes only what Router.mu guards; it commits and acknowledges no
// source until each owner it concerns has confirmed it (advance).
type lanes struct {
	r      *Router
	ctx    context.Context
	cancel context.CancelFunc
	runs   sync.WaitGroup
	// byPartition is each partition's lane, under Router.mu.
	byPartition map[uint32]*lane
	// changed holds a value once a lane has confirmed a copy step or stopped since the router last
	// took it.
	changed chan struct{}
	// err is why the first lane that stopped stopped, under Router.mu.
	err error
}

// lane is one partition's copy steps its owner has not confirmed, in source order, the first in
// flight, under Router.mu; wake holds a value once a step was added since the lane last took it.
type lane struct {
	steps []copyStep
	wake  chan struct{}
}

// copyStep is the copy step of the source at seq to a partition, naming after, the last source
// routed to the partition before it (Route.After).
type copyStep struct{ seq, after uint64 }

// pendingSource is a source Run routed, and how many owners it concerns have not confirmed it.
type pendingSource struct {
	seq  uint64
	left int
}

// startLanes starts Run's lanes, which run until ctx ends or stop.
func (r *Router) startLanes(ctx context.Context) *lanes {
	ctx, cancel := context.WithCancel(ctx)
	l := &lanes{r: r, ctx: ctx, cancel: cancel, byPartition: map[uint32]*lane{}, changed: make(chan struct{}, 1)}
	r.lanes = l
	return l
}

// stop ends the lanes and waits for each.
func (l *lanes) stop() {
	l.cancel()
	l.runs.Wait()
	l.r.lanes = nil
}

// add puts step on partition's lane, starting the lane where the partition has none; under
// Router.mu.
func (l *lanes) add(partition uint32, step copyStep) {
	ln, ok := l.byPartition[partition]
	if !ok {
		ln = &lane{wake: make(chan struct{}, 1)}
		l.byPartition[partition] = ln
		l.runs.Add(1)
		go l.run(partition, ln)
	}
	ln.steps = append(ln.steps, step)
	select {
	case ln.wake <- struct{}{}:
	default:
	}
}

// run sends partition's copy steps until the lanes end or a step fails, which stops every lane.
func (l *lanes) run(partition uint32, ln *lane) {
	defer l.runs.Done()
	for {
		l.r.mu.Lock()
		idle := len(ln.steps) == 0
		var step copyStep
		if !idle {
			step = ln.steps[0]
		}
		l.r.mu.Unlock()
		if idle {
			select {
			case <-ln.wake:
				continue
			case <-l.ctx.Done():
				return
			}
		}
		err := l.r.copyTo(l.ctx, partition, step.seq, step.after)
		l.r.mu.Lock()
		if err != nil {
			if l.err == nil {
				l.err = err
			}
		} else {
			ln.steps = ln.steps[1:]
			l.r.confirm(step.seq)
		}
		l.r.mu.Unlock()
		select {
		case l.changed <- struct{}{}:
		default:
		}
		if err != nil {
			l.cancel()
			return
		}
	}
}

// room reports whether each lane holds fewer than Config.Batch copy steps its owner has not
// confirmed, so the router may route another source.
func (l *lanes) room() bool {
	l.r.mu.Lock()
	defer l.r.mu.Unlock()
	for _, ln := range l.byPartition {
		if len(ln.steps) >= l.r.cfg.batch() {
			return false
		}
	}
	return true
}

// failed is why the first lane that stopped stopped, nil while every lane runs.
func (l *lanes) failed() error {
	l.r.mu.Lock()
	defer l.r.mu.Unlock()
	return l.err
}

// await waits until a lane confirms a copy step or stops, at most wait, and answers ctx's error
// once ctx ends.
func (l *lanes) await(ctx context.Context, wait time.Duration) error {
	select {
	case <-l.changed:
	case <-l.r.clock.After(wait):
	case <-ctx.Done():
	}
	return ctx.Err()
}

// drain waits until the owners have confirmed every copy step of the lanes, and answers why the
// first lane that stopped stopped, or ctx's error once ctx ends.
func (l *lanes) drain(ctx context.Context) error {
	for {
		l.r.mu.Lock()
		err, idle := l.err, true
		for _, ln := range l.byPartition {
			idle = idle && len(ln.steps) == 0
		}
		l.r.advance()
		l.r.mu.Unlock()
		switch {
		case err != nil:
			return err
		case idle:
			return nil
		}
		select {
		case <-l.changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// confirm counts an owner's confirmation of the source at seq; under mu.
func (r *Router) confirm(seq uint64) {
	if i, ok := slices.BinarySearchFunc(r.pending, seq, func(src pendingSource, seq uint64) int { return cmp.Compare(src.seq, seq) }); ok {
		r.pending[i].left--
	}
}

// advance moves copied past each source at the front of pending that every owner it concerns has
// confirmed; under mu.
func (r *Router) advance() {
	n := 0
	for n < len(r.pending) && r.pending[n].left == 0 {
		r.copied = r.pending[n].seq
		n++
	}
	r.pending = r.pending[n:]
}

// confirmedLast is the last source partition's owner has confirmed of those routed to it; under
// mu.
func (r *Router) confirmedLast(partition uint32) uint64 {
	if r.lanes != nil {
		if ln := r.lanes.byPartition[partition]; ln != nil && len(ln.steps) > 0 {
			return ln.steps[0].after
		}
	}
	return r.last[partition]
}

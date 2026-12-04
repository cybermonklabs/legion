//go:build testhooks

package testgate

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// gate is the process's one test gate. Close's doc says why it counts its closers.
var gate = processGate{open: map[string]int{}, waiting: map[string]int{}}

// processGate is the gate's state; mu guards every field.
//
// Each caller that waits makes the channel it waits on, and the change it waits for closes it, so
// a pass that neither waits nor is waited for makes and closes no channel. A pass may run inside a
// synctest bubble (duty's schedule tests run Exclusive in one), and a channel made in a bubble is
// that bubble's: a pass of another bubble, or of none, that closed it would crash the test binary.
type processGate struct {
	mu sync.Mutex
	// closers counts the Close calls standing: each closed the gate, and neither an Open nor its
	// own bound has undone it. The gate is closed while closers is above 0.
	closers int
	// closing counts the Close calls still waiting for the open entries to leave (WaitingOn).
	closing int
	// open counts the entries inside the gate by their label, and waiting the Enter calls that the
	// closed gate holds, by theirs. A label leaves its map when its count falls to 0.
	open    map[string]int
	waiting map[string]int
	// left holds a channel for each Close waiting for an entry to leave, and opened one for each
	// Enter the closed gate holds. An entry that leaves closes every channel of left, and the gate
	// that opens every channel of opened; each list is then emptied.
	left   []chan struct{}
	opened []chan struct{}
}

// insideKey marks a context as inside the gate: Enter's context, and every context derived from
// it.
type insideKey struct{}

// Enter waits while the gate is closed, counts the entry under label, and returns a context
// marked as inside the gate with the leave that ends the entry, which the caller calls once its
// pass has ended. A pass enters at its top, before it takes a connection, a lock or a lease, and
// runs on the context Enter returns.
//
// An Enter on a context marked as inside the gate passes at once, even while the gate is closed or
// a Close waits: a pass that calls another gated pass inside it, a leased pass that takes a second
// lease, does not wait on itself, which would hold the gate's Close until its bound. Such an entry
// is counted too, so a Close waits for it as for the entry it is inside.
//
// If ctx ends while the gate holds the call, Enter returns ctx, unmarked, and a leave that does
// nothing: no entry was counted, and the pass finds its context ended.
func Enter(ctx context.Context, label string) (context.Context, func()) {
	g := &gate
	g.mu.Lock()
	if ctx.Value(insideKey{}) == nil {
		if g.closers > 0 {
			g.waiting[label]++
			for g.closers > 0 && ctx.Err() == nil {
				opened := make(chan struct{})
				g.opened = append(g.opened, opened)
				g.mu.Unlock()
				select {
				case <-opened:
				case <-ctx.Done():
				}
				g.mu.Lock()
			}
			uncount(g.waiting, label)
			if g.closers > 0 {
				g.mu.Unlock()
				return ctx, func() {}
			}
		}
		ctx = context.WithValue(ctx, insideKey{}, struct{}{})
	}
	g.open[label]++
	g.mu.Unlock()
	var leave sync.Once
	return ctx, func() {
		leave.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			uncount(g.open, label)
			g.left = wake(g.left)
		})
	}
}

// Close closes the gate and waits until no entry is open, then returns nil and leaves the gate
// closed until Open. An Enter that comes while the gate is closed waits, unless its context is
// marked as inside the gate (Enter).
//
// The gate counts its closers. A Go test binary runs several in-process servers, and they share
// this one gate, since it is the process's; each server's reset closes it. So the gate is closed
// while at least one Close stands, one that closed it and that no Open has undone since, and each
// Open undoes one Close. One server's Open then does not open the gate under another server's
// reset, which still runs: the gate opens only once every reset that closed it has opened it.
//
// At ctx's end, while an entry is still open, Close undoes its own close and returns an error
// that wraps ctx's and names the labels of the entries still open, and those of the Enter calls
// the gate held then. A held call inside an open entry, whose context has lost its mark, is what
// keeps that entry open, so the error names it too. Undone, the close counts no more: the gate is
// open again unless another Close stands, and Open is not to be called for it.
func Close(ctx context.Context) error {
	g := &gate
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closers++
	g.closing++
	defer func() { g.closing-- }()
	for len(g.open) > 0 {
		if ctx.Err() != nil {
			open, held := labels(g.open), labels(g.waiting)
			g.undoCloseLocked()
			err := fmt.Errorf("close the test gate: %w while entries were still open: %s", ctx.Err(), quoted(open))
			if len(held) > 0 {
				err = fmt.Errorf("%w; held at the gate: %s", err, quoted(held))
			}
			return err
		}
		left := make(chan struct{})
		g.left = append(g.left, left)
		g.mu.Unlock()
		select {
		case <-left:
		case <-ctx.Done():
		}
		g.mu.Lock()
	}
	return nil
}

// Open undoes one Close that returned nil: the gate opens once no Close stands, and the Enter
// calls it held go in. With no Close standing it does nothing.
func Open() {
	g := &gate
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closers > 0 {
		g.undoCloseLocked()
	}
}

// WaitingOn returns the labels of the entries a running Close waits for, each once and in sorted
// order, and nil when no Close waits. A test reads it to learn that a reset waits for a pass it
// holds.
func WaitingOn() []string {
	g := &gate
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closing == 0 {
		return nil
	}
	return labels(g.open)
}

// Waiters returns the labels of the Enter calls the closed gate holds, each once and in sorted
// order, and nil when it holds none. A test reads it to learn that a pass has reached the gate and
// waits there, rather than not yet having come to it.
func Waiters() []string {
	g := &gate
	g.mu.Lock()
	defer g.mu.Unlock()
	return labels(g.waiting)
}

// undoCloseLocked takes one closer away, and opens the gate to the Enter calls it holds once none
// stands. g.mu is held.
func (g *processGate) undoCloseLocked() {
	if g.closers--; g.closers == 0 {
		g.opened = wake(g.opened)
	}
}

// wake closes each channel of waiters, and answers the list emptied.
func wake(waiters []chan struct{}) []chan struct{} {
	for _, waiter := range waiters {
		close(waiter)
	}
	return nil
}

// uncount takes one from label's count in counts, and drops label once its count is 0.
func uncount(counts map[string]int, label string) {
	if counts[label]--; counts[label] <= 0 {
		delete(counts, label)
	}
}

// labels returns the labels counts holds, sorted, and nil when it holds none.
func labels(counts map[string]int) []string {
	if len(counts) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(counts))
}

// quoted joins labels, each quoted, with commas.
func quoted(labels []string) string {
	each := make([]string, len(labels))
	for i, label := range labels {
		each[i] = strconv.Quote(label)
	}
	return strings.Join(each, ", ")
}

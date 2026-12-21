// Package plantinert stands in for a package beside api whose calls through func values run
// nothing a rule reads, which the census reads from its summary.
package plantinert

import (
	"context"
	"errors"
	"time"
)

var errStale = errors.New("stale")

// Bounded calls a context's cancel function, the result of a call outside the module.
func Bounded(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	return ctx.Err()
}

type watch struct{ stop context.CancelFunc }

// Watched calls through a field that holds a cancel function, stored from the call that gives it.
func Watched(ctx context.Context) error {
	w := &watch{}
	ctx, w.stop = context.WithCancel(ctx)
	w.stop()
	return ctx.Err()
}

// Clock reads the time through a field that only time.Now is written to.
type Clock struct{ now func() time.Time }

func NewClock() *Clock { return &Clock{now: time.Now} }

func (c *Clock) Stale(at time.Time) error {
	if c.now().Before(at) {
		return errStale
	}
	return nil
}

// Since calls its parameter, which Late passes time.Now, a function outside the module.
func Since(now func() time.Time, at time.Time) bool { return now().After(at) }

func Late(at time.Time) bool { return Since(time.Now, at) }

type order struct{ less func(a, b string) bool }

// Ordered calls through a field that holds a literal the summary keeps none of.
func Ordered(a, b string) bool {
	o := order{less: func(a, b string) bool { return a < b }}
	return o.less(a, b)
}

// Depth calls a literal that calls itself through the variable it is assigned to.
func Depth(names []string) int {
	var depth func(rest []string) int
	depth = func(rest []string) int {
		if len(rest) == 0 {
			return 0
		}
		return 1 + depth(rest[1:])
	}
	return depth(names)
}

// Names calls a local function literal that runs nothing a rule reads.
func Names(names []string) error {
	var kept []string
	add := func(name string) { kept = append(kept, name) }
	for _, name := range names {
		add(name)
	}
	if len(kept) == 0 {
		return errStale
	}
	return nil
}

// Each calls its parameter, which its one caller passes a literal that runs nothing a rule reads.
func Each(names []string, yield func(string) bool) bool {
	for _, name := range names {
		if !yield(name) {
			return false
		}
	}
	return true
}

func Count(names []string) int {
	count := 0
	Each(names, func(string) bool {
		count++
		return true
	})
	return count
}

type relay struct{ stop context.CancelFunc }

// Relayed calls through a field that holds the cancel function a local copied into it.
func Relayed(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	r := &relay{stop: cancel}
	r.stop()
	return ctx.Err()
}

// options are what a Client is built with: hook is a test seam, which only the package's test file
// sets.
type options struct{ hook func() }

// Client holds the options' hook, copied, and other, a test seam only a setter no non-test code
// calls sets.
type Client struct {
	hook  func()
	other func()
}

func Options() options { return options{} }

func NewClient(o options) *Client { return &Client{hook: o.hook} }

func (c *Client) SetOtherForTest(f func()) { c.other = f }

// Run calls the hook copied from the options and the other hook.
func (c *Client) Run() error {
	if c.hook != nil {
		c.hook()
	}
	if c.other != nil {
		c.other()
	}
	return errStale
}

// Gate holds open, which the census table names a test seam, though Wire, no test, calls its
// setter: the census reports the entry.
type Gate struct{ open func() }

func (g *Gate) SetOpenForTest(f func()) { g.open = f }

func Wire(g *Gate) { g.SetOpenForTest(func() {}) }

func (g *Gate) Pass() error {
	if g.open != nil {
		g.open()
	}
	return errStale
}

// Earliest calls an instantiation of a generic function in place, which names the function.
func Earliest(names []string) bool {
	_, ok := first[string](names, func(string) bool { return true })
	return ok
}

func first[T any](items []T, keep func(T) bool) (T, bool) {
	for _, item := range items {
		if keep(item) {
			return item, true
		}
	}
	var zero T
	return zero, false
}

// Timeouts arms a context's deadline; realTimeouts, the one type of the module that implements it,
// arms context's own.
type Timeouts interface {
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

type realTimeouts struct{}

func (realTimeouts) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, d)
}

func NewTimeouts() Timeouts { return realTimeouts{} }

func withShownTimeout(c Timeouts, ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	clocked, cancel := c.WithTimeout(ctx, d)
	return clocked, cancel
}

// Timed calls the cancel function a deadline the clock interface arms gives back.
func Timed(ctx context.Context, c Timeouts) error {
	ctx, cancel := withShownTimeout(c, ctx, time.Second)
	defer cancel()
	return ctx.Err()
}

type timeoutsKey struct{}

// heldTimeouts is the value WithTimeouts stores: a struct, so no assertion of a context's value
// names the Timeouts interface, which would let a value of any type be one.
type heldTimeouts struct{ timeouts Timeouts }

func WithTimeouts(ctx context.Context, t Timeouts) context.Context {
	return context.WithValue(ctx, timeoutsKey{}, heldTimeouts{timeouts: t})
}

// TimedFrom is Timed with the Timeouts ctx carries.
func TimedFrom(ctx context.Context) error {
	if held, ok := ctx.Value(timeoutsKey{}).(heldTimeouts); ok && held.timeouts != nil {
		return Timed(ctx, held.timeouts)
	}
	return nil
}

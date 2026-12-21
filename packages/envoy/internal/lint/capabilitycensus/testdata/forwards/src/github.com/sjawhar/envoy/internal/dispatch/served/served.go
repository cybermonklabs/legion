// Package served is linked by the server and not by package api: what it does to the forms that
// carry no mapped error the server's pass reads.
package served

import (
	"context"
	"errors"
	"net/http"
	"syscall"

	"github.com/sjawhar/envoy/internal/dispatch/indexer"
)

// ErrServed is a package-level error of the module.
var ErrServed = errors.New("served")

// installTransport hands net/http a RoundTripper, which can be code of the module.
func installTransport(rt http.RoundTripper) { http.DefaultTransport = rt }

// lockFork changes syscall.ForkLock only through its lock, which hands it nothing.
func lockFork() {
	syscall.ForkLock.RLock()
	syscall.ForkLock.RUnlock()
}

// resetServed assigns ErrServed after its declaration.
func resetServed() { ErrServed = errors.New("served again") }

// servedContext implements context.Context by the context it embeds, whose Err answers only
// context's own errors.
type servedContext struct{ context.Context }

// erringContext implements context.Context with an Err of its own, and no type of package api's
// program does.
type erringContext struct{ context.Context }

func (erringContext) Err() error { return ErrServed }

// titler is an indexer.Titler of a package package api's program does not hold.
type titler struct{}

func (titler) Title(ctx context.Context, key string) error { return ErrServed }

// install converts a titler to indexer.Titler, writes indexer.OnTitle and queues a step on an
// indexer.Queue, none of which package api's pass sees.
func install(ctx context.Context) error {
	var t indexer.Titler = titler{}
	indexer.OnTitle = func(context.Context) error { return ErrServed }
	var q indexer.Queue
	q.Add(func(context.Context) error { return ErrServed })
	return t.Title(ctx, "")
}

// Options are what main wires into package served: Now and Then main sets in wire, and Later it
// sets in later, through Wiring, which Wire copies.
type Options struct {
	Now, Then, Later func() string
}

// Wiring is what Wire copies into Options.
type Wiring struct{ Later func() string }

func Wire(w Wiring) Options { return Options{Later: w.Later} }

// pinger is an indexer.Pinger of a package package api's program does not hold, whose Ping runs
// something a rule reads.
type pinger struct{}

func (pinger) Ping() error {
	resetServed()
	return ErrServed
}

// pager is an indexer.Pager, a conversion no walk of package api meets, as is the write of
// indexer.OnPage.
type pager struct{}

func (pager) Page() error { return ErrServed }

func pages() error {
	indexer.OnPage = func() error { return ErrServed }
	return indexer.PageAll(pager{})
}

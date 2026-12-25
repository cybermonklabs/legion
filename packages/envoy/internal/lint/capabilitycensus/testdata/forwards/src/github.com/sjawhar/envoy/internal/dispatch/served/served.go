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

// Options are what main wires into package served: Now and Then main sets in wire, Later it sets
// in later, through Wiring, which Wire copies, and Made it sets in made to a call's result.
type Options struct {
	Now, Then, Later, Made func() string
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

// bell is an indexer.Bell whose Ring runs something a rule reads; no walk of the census reaches a
// call of Bell's method, so its conversion counts for none.
type bell struct{}

func (bell) Ring() error {
	resetServed()
	return ErrServed
}

// gong is an indexer.Gong whose Strike runs something a rule reads, which a judge's walk calls.
type gong struct{}

func (gong) Strike() error {
	resetServed()
	return ErrServed
}

// quietTitler is an indexer.Titler whose Title runs nothing a rule reads.
type quietTitler struct{}

func (quietTitler) Title(context.Context, string) error { return nil }

// wrappedTitler is an indexer.Titler whose Title the indexer.Titler it embeds answers: it runs
// whatever the field holds.
type wrappedTitler struct{ indexer.Titler }

// quiet runs nothing, so no summary keeps it.
func quiet() {}

// rings converts a bell, a gong, a quietTitler and a wrappedTitler, writes indexer.OnQuiet with
// functions that run nothing, a literal and quiet, and queues a step that runs nothing: of these
// only the gong's and the wrappedTitler's conversions count.
func rings(ctx context.Context) error {
	var t indexer.Titler = quietTitler{}
	indexer.OnQuiet = func() {}
	indexer.OnQuiet = quiet
	var q indexer.Queue
	q.Add(func(context.Context) error { return nil })
	if err := indexer.RingAll(bell{}); err != nil {
		return err
	}
	if err := indexer.StrikeOne(gong{}); err != nil {
		return err
	}
	var wrapped indexer.Titler = wrappedTitler{t}
	return wrapped.Title(ctx, "")
}

// notes builds both kinds of indexer.Notes: only NewNotes' literal runs what this call hands it.
func notes() error {
	if err := indexer.NewNotes(func() error { return ErrServed }).Run(); err != nil {
		return err
	}
	return indexer.KeyNotes(nil, "key").Run()
}

// chime is an indexer.Chime whose Chime runs something a rule reads; only the handler of a GET
// route no walk of the census runs calls Chime's method, so its conversion counts for none.
type chime struct{}

func (chime) Chime() error {
	resetServed()
	return ErrServed
}

func chimes() error { return indexer.ChimeAll(chime{}) }

// gates hands indexer.Gate, which no run of package api's program reaches, a literal that runs
// something a rule reads and one that runs nothing: only the first counts.
func gates() {
	indexer.Gate(func() error { return ErrServed })
	indexer.Gate(func() error { return nil })
}

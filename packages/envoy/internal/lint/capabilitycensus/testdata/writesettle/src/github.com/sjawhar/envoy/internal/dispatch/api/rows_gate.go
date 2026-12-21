package api

import (
	"context"
	"io"

	"example.com/strategy"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/queued"
	"github.com/sjawhar/envoy/internal/dispatch/settings"
)

// noteStep writes key to w, an io.Writer: the walk enters the Write of each type of the module
// that implements it and that a function the walk ran converts to an interface. A writer that can
// mark a step is asserted to an interface of this package and marks it: the walk enters the mark of
// such a type only once the type is admitted, as for an interface of another module.
func noteStep(w io.Writer, key string) error {
	if marker, ok := w.(interface{ markStep(key string) }); ok {
		marker.markStep(key)
	}
	_, err := w.Write([]byte(key))
	return err
}

// stepBuffer counts what a judge notes. The judge converts it, so the walk enters its Write.
type stepBuffer struct{ n int }

func (b *stepBuffer) Write(p []byte) (int, error) {
	b.n += len(p)
	return len(p), nil
}

// ledgerWriter writes what it is handed to the ledger. Only handleSteps, the handler of another
// route, converts it, so no walk of the capability route enters its Write.
type ledgerWriter struct{}

func (ledgerWriter) Write(p []byte) (int, error) {
	_, err := sharedPool.Exec(context.Background(), `insert into ledger (entry) values ($1)`, string(p))
	return len(p), err
}

func (ledgerWriter) markStep(key string) {
	_, _ = sharedPool.Exec(context.Background(), `insert into step_marks (key) values ($1)`, key)
}

// queueSteps queues a read of the steps whose rows a function of the module scans.
func queueSteps() error {
	queued.QueueSteps(&pgx.Batch{})
	return nil
}

// window is the strategy's window, whose getter calls nothing.
var window = settings.Window{}

// stepSink puts each key it takes in a table. A package-level declaration converts it to a
// strategy.Sink, but it is no strategy.SealedSink, so sealStep's Put never runs it.
type stepSink struct{}

func (stepSink) Put(key string) {
	_, _ = sharedPool.Exec(context.Background(), `insert into step_sinks (key) values ($1)`, key)
}

var _ strategy.Sink = stepSink{}

// sealStep puts key in s, a strategy.SealedSink: a call of Sink's Put through the interface that
// embeds it.
func sealStep(s strategy.SealedSink, key string) error {
	s.Put(key)
	return nil
}

// stashRow is the row stash answers. Its Scan writes, so a Scan that reaches it writes: the
// judges' Scans of rows read on the server's pool (rows_built.go), whose rows the census cannot
// tell, reach it.
type stashRow struct{ key string }

func (r stashRow) Scan(dest ...any) error {
	_, err := sharedPool.Exec(context.Background(), `insert into stash_reads (key) values ($1)`, r.key)
	return err
}

// stash answers a stashRow. No route runs it, so the type gate admits what it converts on every
// walk.
func stash(key string) pgx.Row {
	_, _ = sharedPool.Exec(context.Background(), `update stash set seen = true where key = $1`, key)
	return stashRow{key: key}
}

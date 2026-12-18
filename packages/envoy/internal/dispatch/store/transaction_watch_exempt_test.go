package store

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An exempt call sent with an argument leaves no record however long its statement runs. pgx
// prepares such a statement on its first run, in a candidate of its own that ends at the prepare's
// ReadyForQuery before the statement runs in a second; the exemption is the call's, so it covers
// both. The same statement sent unmarked beside it, on a store of its own, is logged open past 5 s
// and ended.
func TestAnExemptCallWithAnArgumentLogsNothingPast5s(t *testing.T) {
	t.Parallel()
	databaseURL := watchedDatabase(t)
	ctx := t.Context()
	exempt, exemptLog := openWatched(t, databaseURL, false)
	watched, watchedLog := openWatched(t, databaseURL, false)
	hold := longtx.After + time.Second
	statement, seconds := heldStatement(hold, false)
	answered := make(chan error, 2)
	go func() {
		_, err := exempt.Pool.Exec(withoutTransactionWatch(ctx), statement, seconds)
		answered <- err
	}()
	go func() {
		_, err := watched.Pool.Exec(ctx, statement, seconds)
		answered <- err
	}()
	for range 2 {
		if err := testwait.Receive(t, "a held statement to answer", answered); err != nil {
			t.Fatal(err)
		}
	}
	if lines := readLines(t, exemptLog.text.String(), time.Time{}, endOfTime); len(lines) > 0 {
		t.Errorf("the exempt call sent with an argument, held %v, logged %d lines:\n%s", hold, len(lines), exemptLog.text.String())
	}
	lines := readLines(t, watchedLog.text.String(), time.Time{}, endOfTime)
	kinds := map[longtx.Kind]bool{}
	for _, line := range lines {
		kinds[line.Kind] = true
	}
	if !kinds[longtx.OpenLine] || !kinds[longtx.EndLine] {
		t.Errorf("the same statement sent unmarked, held %v, has no open and end record:\n%s", hold, watchedLog.text.String())
	}
}

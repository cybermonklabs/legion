package search

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const searchIndexWriteOutAfter = 10 * time.Minute

const (
	searchIndexWriteOutFailedLine  = "dispatch: writing the search indexes out failed; a later poll tries again"
	searchIndexWriteOutRankingLine = "dispatch: reading whether the database ranks with bm25 indexes failed; this process writes no search index out"
)

type searchIndexWriter interface {
	SearchItemsUnwritten(ctx context.Context) (store.SearchItemsUnwritten, error)
	WriteOutSearchIndexes(ctx context.Context, unwritten store.SearchItemsUnwritten) error
}

// RunSearchIndexWriteOut writes the bm25 indexes of search_items out of their memory and clears the notes
// of the rows that this wrote (store.WriteOutSearchIndexes), for as long as ctx lasts. It returns at once on
// a database that ranks without these indexes (store.RankerBuiltin).
//
// It polls at the interval of RunSearchIndexCompaction, and writes out once store.SearchItemsUnwrittenDue
// notes can be cleared, or searchIndexWriteOutAfter after this process first saw one. The one keyword
// list looks each noted row up and scores it itself, so the number of notes bounds that work. That is
// why the write-outs are a job of their own: a step of the joins takes up to store.SearchIndexStepTimeout,
// and a job that also ran the steps would write nothing out until the step ends.
//
// Where a key fill moved rows, which it does not note, the next pass writes the indexes out at once. The
// migration that made the notes says the same of the rows saved before it. A process cannot know which of
// these moves another one has written out, so its first pass writes out after any of them.
//
// Where an index of the names is not written out (store.ErrSearchNamesNotWritten), the process writes out
// again until it is, after the pauses of a failed pass.
//
// Every process whose roles include worker runs it, and each write-out tries its lease for its own
// transactions, so a process that finds the lease held tries again at its next poll. So does one that
// finds search_items being rebuilt (store.ErrSearchItemsRebuilt): the notes stay, and a move that the pass
// read stays due. A database without the notes has nothing to write out.
func RunSearchIndexWriteOut(ctx context.Context, database *store.Store) {
	if ranksWithSearchIndexes(ctx, database, searchIndexWriteOutRankingLine) {
		runSearchIndexWriteOutOn(ctx, clock.Real(), database)
	}
}

func runSearchIndexWriteOutOn(ctx context.Context, c clock.Clock, writer searchIndexWriter) {
	runSearchIndexPasses(ctx, c, newSearchIndexWriteOut(c, writer).run)
}

type searchIndexWriteOut struct {
	clock     clock.Clock
	writer    searchIndexWriter
	unwritten time.Time
	moved     int64
	names     bool
}

func newSearchIndexWriteOut(c clock.Clock, writer searchIndexWriter) *searchIndexWriteOut {
	return &searchIndexWriteOut{clock: c, writer: writer}
}

func (p *searchIndexWriteOut) run(ctx context.Context) (ok bool) {
	unwritten, err := p.writer.SearchItemsUnwritten(ctx)
	if due := p.names || unwritten.Moved != p.moved; err == nil && (due || unwritten.Rows > 0) {
		now := p.clock.Now()
		if p.unwritten.IsZero() {
			p.unwritten = now
		}
		if !due && unwritten.Rows < store.SearchItemsUnwrittenDue && now.Before(p.unwritten.Add(searchIndexWriteOutAfter)) {
			return true
		}
		err = p.writer.WriteOutSearchIndexes(ctx, unwritten)
	}
	names := errors.Is(err, store.ErrSearchNamesNotWritten)
	switch {
	case err == nil, names:
		p.unwritten, p.moved, p.names = time.Time{}, unwritten.Moved, names
		return !names
	case errors.Is(err, store.ErrSearchIndexStepHeld), errors.Is(err, store.ErrSearchIndexStepBusy),
		errors.Is(err, store.ErrSearchItemsRebuilt), errors.Is(err, store.ErrNoSearchItemsUnwritten):
		return true
	case ctx.Err() == nil:
		slog.Error(searchIndexWriteOutFailedLine, "error", err)
	}
	return false
}

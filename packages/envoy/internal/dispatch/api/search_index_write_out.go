package api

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
	WriteOutSearchIndexes(ctx context.Context, unwritten store.SearchItemsUnwritten, besideSteps bool) (names []string, err error)
	WriteOutSearchNames(ctx context.Context, names []string, besideSteps bool) (left []string, err error)
}

// RunSearchIndexWriteOut runs the write-outs (searchIndexWriteOut) as a job of their own, beside the steps, at
// the interval of RunSearchIndexCompaction and for as long as ctx lasts. A step of the joins takes up to
// store.SearchIndexStepTimeout, and a job that also ran the steps would write nothing out until the step ends.
//
// It returns at once without upkeep.JoinsInSteps, where RunSearchIndexCompaction writes out, and on a
// database that ranks without these indexes (store.RankerBuiltin). Every process whose roles include worker
// runs it, and each write-out tries its lease for its own transactions, so a process that finds the lease
// held tries again at its next poll. With upkeep.StepsApart that lease is the one of the steps, and
// RunSearchIndexCompaction writes out as well, after each of its steps.
func RunSearchIndexWriteOut(ctx context.Context, database *store.Store, upkeep SearchIndexUpkeep) {
	if upkeep.JoinsInSteps && ranksWithSearchIndexes(ctx, database, searchIndexWriteOutRankingLine) {
		runSearchIndexWriteOutOn(ctx, clock.Real(), database, upkeep)
	}
}

func runSearchIndexWriteOutOn(ctx context.Context, c clock.Clock, writer searchIndexWriter, upkeep SearchIndexUpkeep) {
	runSearchIndexPasses(ctx, c, newSearchIndexWriteOut(c, writer, upkeep).run)
}

// searchIndexWriteOut writes the bm25 indexes of search_items out of their memory and clears the notes of the
// rows that this wrote (store.WriteOutSearchIndexes), where that is due: once enough notes can be cleared, or
// searchIndexWriteOutAfter after this process first saw one. For the first write-out of the process one note
// is enough: where the migration of the notes ran in its form of release 79.2.0, search_items_moved has not
// moved, so nothing else makes the first pass write out. The one keyword list looks each noted row up and
// scores it itself, so the number of notes bounds that work.
//
// Where a key fill moved rows, which it does not note, the next pass writes the indexes out at once. The
// migration that made the notes says the same of the rows saved before it. A process cannot know which of
// these moves another one has written out, so its first pass writes out after any of them.
//
// Where upkeep.OneList is false, no search reads the notes, while new searches of an index wait behind a
// write-out that waits for a long one. So a pass then writes out only at store.SearchItemsUnwrittenKept
// notes, whatever the sequence says. The first pass of a process with the one list writes out at once what
// that left, where the sequence has moved or the notes are many.
//
// A write-out clears the notes also where an index of the names is not written out. The process then
// writes that index out again, alone, every searchIndexCompactionFailedPause until it is.
//
// A pass that finds its lease held, search_items being rebuilt (store.ErrSearchItemsRebuilt) or an index that
// still joins in its writes (store.ErrSearchIndexJoinsInWrites) leaves the notes, and a move that it read
// stays due. A database without the notes has nothing to write out.
type searchIndexWriteOut struct {
	clock      clock.Clock
	writer     searchIndexWriter
	upkeep     SearchIndexUpkeep
	wrote      bool
	unwritten  time.Time
	moved      int64
	names      []string
	namesAgain time.Time
}

func newSearchIndexWriteOut(c clock.Clock, writer searchIndexWriter, upkeep SearchIndexUpkeep) *searchIndexWriteOut {
	return &searchIndexWriteOut{clock: c, writer: writer, upkeep: upkeep}
}

func (p *searchIndexWriteOut) run(ctx context.Context) (ok bool) {
	unwritten, err := p.writer.SearchItemsUnwritten(ctx)
	if err == nil {
		err = p.writeOut(ctx, unwritten)
	}
	switch {
	case err == nil, errors.Is(err, store.ErrSearchIndexStepHeld), errors.Is(err, store.ErrSearchIndexStepBusy), errors.Is(err, store.ErrSearchItemsRebuilt),
		errors.Is(err, store.ErrSearchIndexJoinsInWrites), errors.Is(err, store.ErrNoSearchItemsUnwritten):
		return true
	case ctx.Err() == nil:
		slog.Error(searchIndexWriteOutFailedLine, "error", err)
	}
	return false
}

func (p *searchIndexWriteOut) writeOut(ctx context.Context, unwritten store.SearchItemsUnwritten) (err error) {
	if p.upkeep.StepsApart && unwritten.JoinsInWrites() {
		return store.ErrSearchIndexJoinsInWrites
	}
	names, besideSteps := p.names, p.upkeep.writesOutBesideSteps()
	switch {
	case p.due(unwritten):
		if names, err = p.writer.WriteOutSearchIndexes(ctx, unwritten, besideSteps); err != nil {
			return err
		}
		p.wrote, p.unwritten, p.moved = true, time.Time{}, unwritten.Moved
	case len(names) == 0 || p.clock.Now().Before(p.namesAgain):
		return nil
	default:
		if names, err = p.writer.WriteOutSearchNames(ctx, names, besideSteps); err != nil {
			return err
		}
	}
	p.names, p.namesAgain = names, p.clock.Now().Add(searchIndexCompactionFailedPause)
	return nil
}

func (p *searchIndexWriteOut) due(unwritten store.SearchItemsUnwritten) bool {
	if !p.upkeep.OneList {
		return unwritten.Rows >= store.SearchItemsUnwrittenKept
	}
	enough := store.SearchItemsUnwrittenDueBetweenSteps
	if p.upkeep.JoinsInSteps {
		enough = store.SearchItemsUnwrittenDue
	}
	now := p.clock.Now()
	switch {
	case unwritten.Rows == 0:
		p.unwritten = time.Time{}
	case p.unwritten.IsZero():
		p.unwritten = now
	}
	return unwritten.Moved != p.moved || unwritten.Rows >= enough ||
		unwritten.Rows > 0 && (!p.wrote || !now.Before(p.unwritten.Add(searchIndexWriteOutAfter)))
}

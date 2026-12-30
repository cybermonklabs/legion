package api

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	searchIndexCompactionInterval = 5 * time.Second
	searchIndexCompactionRetryMax = time.Minute
	searchIndexCompactionAskAgain = 10 * time.Minute
	searchIndexCompactionPause    = time.Hour
	searchIndexCompactionCuts     = 2
	searchIndexStepSlow           = 5 * time.Second
	searchIndexWriteOutAfter      = 10 * time.Minute
)

const (
	searchIndexStepLine              = "dispatch: joined segments of a search index"
	searchIndexStepCutLine           = "dispatch: a step that joins segments of a search index was cut off; its join starts from the beginning"
	searchIndexStepBusyLine          = "dispatch: a step that joins segments of a search index waited for a lock until its lock timeout; a later poll tries again"
	searchIndexStepFailedLine        = "dispatch: a step that joins segments of a search index failed; a later poll tries again"
	searchIndexCompactionPausedLine  = "dispatch: the steps that join segments of a search index were cut off twice in a row; this process joins none of that index until the pause ends"
	searchIndexCompactionReadLine    = "dispatch: reading which search indexes have segments to join failed; a later poll tries again"
	searchIndexWriteOutFailedLine    = "dispatch: writing the search indexes out failed; a later poll tries again"
	searchIndexCompactionRankingLine = "dispatch: reading whether the database ranks with bm25 indexes failed; this process joins no segments of the search indexes"
)

type searchIndexCompactor interface {
	SearchIndexLevels(ctx context.Context) ([]store.SearchIndexLevels, error)
	SearchIndexOwesJoin(ctx context.Context, index string) (bool, error)
	CompactSearchIndex(ctx context.Context, index string) (store.SearchIndexStep, error)
	SearchItemsUnwritten(ctx context.Context) (store.SearchItemsUnwritten, error)
	WriteOutSearchIndexes(ctx context.Context, unwritten store.SearchItemsUnwritten) error
}

// RunSearchIndexCompaction joins the segments of the bm25 indexes of search_items for as long as
// ctx lasts, and returns at once on a database that ranks without them (store.RankerBuiltin). Every
// searchIndexCompactionInterval it reads how many segments each index has, asks which index has
// some to join, and runs steps (store.CompactSearchIndex) until none has.
//
// The question is slow on a large index (store.SearchIndexOwesJoin). After a no, the process asks
// it again of the same index only once the counts have changed, or searchIndexCompactionAskAgain
// has passed: segments that lost rows can be due for a join with no change of a count. It asks one
// index at a time, right before its step, so where another process's step runs it asks no further
// than the first index that has some to join. It asks nothing of an index that it has paused.
//
// It makes the joins inside writes rarer and does not end them. These indexes keep pg_textsearch's
// default, under which a write that spills joins segments itself unless a step of another session
// runs or waits on that index. Such a join holds the search items lock, so nothing else is written
// until it ends, and the role's default ends a long one unfinished (store.RoleStatementTimeout).
//
// Every process whose roles include worker runs it (cmd/dispatch/roles.go), with no lease for the
// pass: each step tries the lease of the steps for its own transaction, and a process that finds it
// held asks again at its next poll.
//
// An index whose question or step fails is left until the next pass, which comes later after each
// pass that failed, and the pass goes on with the others.
//
// Where steps on one index are cut off searchIndexCompactionCuts times in a row, the process leaves
// that index for searchIndexCompactionPause and goes on with the others, since each try costs its
// whole limit and may never end. Each process counts for itself, so each makes that many tries in
// a pause's length.
//
// Before the joins, each pass writes the indexes out and clears the notes of the rows that this wrote
// (store.WriteOutSearchIndexes), once store.SearchItemsUnwrittenDue notes can be cleared, or
// searchIndexWriteOutAfter after this process first saw one. The one keyword list scores each noted
// row by its text, so the number of notes bounds that work.
func RunSearchIndexCompaction(ctx context.Context, database *store.Store) {
	ranking, err := database.SearchRanking(ctx, database.Pool)
	if err != nil {
		slog.Error(searchIndexCompactionRankingLine, "error", err)
		return
	}
	if ranking.Ranker() == store.RankerBM25 {
		runSearchIndexCompactionOn(ctx, clock.Real(), database)
	}
}

func runSearchIndexCompactionOn(ctx context.Context, c clock.Clock, compactor searchIndexCompactor) {
	pass := newSearchIndexCompaction(c, compactor)
	retry := duty.Backoff{First: searchIndexCompactionInterval, Max: searchIndexCompactionRetryMax}
	for ctx.Err() == nil {
		wait := searchIndexCompactionInterval
		if pass.run(ctx) {
			retry.Reset()
		} else {
			wait = retry.Next()
		}
		if c.Sleep(ctx, duty.Jittered(wait)) != nil {
			return
		}
	}
}

type searchIndexCompaction struct {
	clock     clock.Clock
	compactor searchIndexCompactor
	settled   map[string]searchIndexSettled
	cuts      map[string]int
	paused    map[string]time.Time
	unwritten time.Time
}

type searchIndexSettled struct {
	levels []int32
	at     time.Time
}

func newSearchIndexCompaction(c clock.Clock, compactor searchIndexCompactor) *searchIndexCompaction {
	return &searchIndexCompaction{clock: c, compactor: compactor,
		settled: map[string]searchIndexSettled{}, cuts: map[string]int{}, paused: map[string]time.Time{}}
}

func (p *searchIndexCompaction) run(ctx context.Context) (ok bool) {
	wrote := p.writeOut(ctx)
	return p.join(ctx) && wrote
}

func (p *searchIndexCompaction) writeOut(ctx context.Context) (ok bool) {
	unwritten, err := p.compactor.SearchItemsUnwritten(ctx)
	if err == nil && unwritten.Rows > 0 {
		now := p.clock.Now()
		if p.unwritten.IsZero() {
			p.unwritten = now
		}
		if unwritten.Rows < store.SearchItemsUnwrittenDue && now.Before(p.unwritten.Add(searchIndexWriteOutAfter)) {
			return true
		}
		err = p.compactor.WriteOutSearchIndexes(ctx, unwritten)
	}
	switch {
	case err == nil:
		p.unwritten = time.Time{}
		return true
	case errors.Is(err, store.ErrSearchIndexStepHeld), errors.Is(err, store.ErrSearchIndexStepBusy):
		return true
	case ctx.Err() == nil:
		slog.Error(searchIndexWriteOutFailedLine, "error", err)
	}
	return false
}

func (p *searchIndexCompaction) join(ctx context.Context) (ok bool) {
	failed := map[string]bool{}
	for joined := true; joined; {
		joined = false
		indexes, err := p.compactor.SearchIndexLevels(ctx)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error(searchIndexCompactionReadLine, "error", err)
			}
			return false
		}
		for _, index := range indexes {
			if failed[index.Index] {
				continue
			}
			owes, err := p.owesJoin(ctx, index)
			if err != nil {
				if ctx.Err() != nil {
					return false
				}
				slog.Error(searchIndexCompactionReadLine, "index", index.Index, "error", err)
				failed[index.Index] = true
				continue
			}
			if !owes {
				continue
			}
			step, err := p.compactor.CompactSearchIndex(ctx, index.Index)
			switch {
			case ctx.Err() != nil:
				return false
			case errors.Is(err, store.ErrSearchIndexStepHeld):
				return len(failed) == 0
			case errors.Is(err, store.ErrSearchIndexStepBusy):
				slog.Info(searchIndexStepBusyLine, "index", index.Index, "took", step.Took, "error", err)
			case errors.Is(err, store.ErrSearchIndexStepCut):
				p.cut(index.Index, step, err)
				joined = true
			case err != nil:
				slog.Error(searchIndexStepFailedLine, "index", index.Index, "error", err)
				failed[index.Index] = true
			default:
				delete(p.cuts, index.Index)
				joined = joined || step.Ran
				level := slog.LevelDebug
				if step.Took > searchIndexStepSlow {
					level = slog.LevelInfo
				}
				slog.Log(ctx, level, searchIndexStepLine, "index", index.Index, "took", step.Took,
					"levels_before", step.LevelsBefore, "levels", step.Levels, "cut", false)
			}
		}
	}
	return len(failed) == 0
}

func (p *searchIndexCompaction) owesJoin(ctx context.Context, index store.SearchIndexLevels) (bool, error) {
	now := p.clock.Now()
	if index.Levels == nil || now.Before(p.paused[index.Index]) {
		return false, nil
	}
	if last, known := p.settled[index.Index]; known && slices.Equal(last.levels, index.Levels) && now.Before(last.at.Add(searchIndexCompactionAskAgain)) {
		return false, nil
	}
	owes, err := p.compactor.SearchIndexOwesJoin(ctx, index.Index)
	if err == nil && !owes {
		p.settled[index.Index] = searchIndexSettled{levels: index.Levels, at: now}
	}
	return owes, err
}

func (p *searchIndexCompaction) cut(index string, step store.SearchIndexStep, err error) {
	slog.Warn(searchIndexStepCutLine, "index", index, "took", step.Took,
		"levels_before", step.LevelsBefore, "levels", step.Levels, "cut", true, "error", err)
	p.cuts[index]++
	if p.cuts[index] < searchIndexCompactionCuts {
		return
	}
	delete(p.cuts, index)
	p.paused[index] = p.clock.Now().Add(searchIndexCompactionPause)
	slog.Error(searchIndexCompactionPausedLine, "index", index, "took", step.Took, "pause", searchIndexCompactionPause)
}

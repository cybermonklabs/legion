package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SearchIndexCompactionInterval is how long the search index compactor waits after each pass
// before it reads the bm25 indexes of search_items again, jittered (duty.Jittered) so processes
// that booted together do not poll in step. An idle poll is one statement that reads each index's
// metapage and segment headers. A pass compacts until no index owes a pass, so the wait bounds only
// how long a spill's debt waits before the next poll finds it. On a production-shaped copy, under a
// refresh rewriting every issue's row 50 at a time beside the worker's writes, the busiest index
// (search_items_bm25) spilled about 1.7 times a second with nothing compacting it (813 level-0
// segments in 8 minutes), so level 0 gains about 8 segments between two polls: the count at which
// an inline index compacts (pg_textsearch.segments_per_level). A search's p95 read 326 ms at 80 to
// 159 level-0 segments over the nine indexes against 306 ms at fewer than 15.
const SearchIndexCompactionInterval = 5 * time.Second

// searchIndexCompactionPassLimit bounds one pass, so a pass that keeps finding debt while writes go
// on ends with its line once a minute rather than at the end of the writes.
const searchIndexCompactionPassLimit = time.Minute

// searchIndexCompactor is what the compactor reads and compacts through: *store.Store, or a test's
// wrapper of one that counts the calls.
type searchIndexCompactor interface {
	SearchIndexLevels(ctx context.Context) ([]store.SearchIndexLevels, error)
	CompactSearchIndex(ctx context.Context, index string) (store.SearchIndexCompaction, error)
}

// RunSearchIndexCompaction compacts the bm25 indexes of search_items for as long as ctx lasts: a
// pass (compactSearchIndexes), then SearchIndexCompactionInterval, then another. The indexes are
// built with compaction = 'manual' (store/search_indexes.go, migration 20261221071117), so a write
// that spills compacts nothing, and this is what compacts them.
//
// Every process runs it, with no lease, as every process runs the search items worker: each step is
// a transaction of its own on the shared pool that first tries store.SearchIndexCompactionKey, so
// one process compacts at a time, and another that finds the key held ends its pass and polls again
// after its wait. A lease would cost a connection of store.LeasePoolSize held for a loop that holds
// nothing between its statements. A process killed in mid-step leaves its pass published and its
// key free once its backend's transaction ends, and the next poll of any process carries on.
func RunSearchIndexCompaction(ctx context.Context, database *store.Store) {
	runSearchIndexCompactionOn(ctx, clock.Real(), database)
}

// runSearchIndexCompactionOn is RunSearchIndexCompaction with its waits on c and its statements
// through compactor.
func runSearchIndexCompactionOn(ctx context.Context, c clock.Clock, compactor searchIndexCompactor) {
	for ctx.Err() == nil {
		compactSearchIndexes(ctx, c, compactor)
		if err := c.Sleep(ctx, duty.Jittered(SearchIndexCompactionInterval)); err != nil {
			return
		}
	}
}

// Why a pass ends (searchIndexCompactionPass.ended).
const (
	compactionPassOwedNothing = "no index owes a pass"
	compactionPassHeld        = "another process holds the compactor's key"
	compactionPassBusy        = "a step waited past its lock timeout"
	compactionPassLimit       = "the pass reached its limit"
	compactionPassFailed      = "a read or a step failed"
	compactionPassStopped     = "the process stops"
)

// searchIndexCompactionPassLine is the line each pass ends with: at INFO for a pass that compacted
// or ended for a reason other than finding nothing owed, at DEBUG for an idle poll.
const searchIndexCompactionPassLine = "dispatch: search index compaction pass"

// searchIndexCompactionStepLine is the line each step writes, at INFO.
const searchIndexCompactionStepLine = "dispatch: compacted a search index"

// compactSearchIndexes is one pass: it reads the bm25 indexes of search_items
// (store.SearchIndexLevels), runs one step on each that owes a pass (store.CompactSearchIndex), and
// reads them again, until none owes one, a step finds another process's key held or its lock wait
// times out, a read or a step fails, ctx ends, or searchIndexCompactionPassLimit has passed.
//
// Each step writes searchIndexCompactionStepLine with the index, its level 0 count just before and
// just after its pass, how long its statement took, whether a pass ran, and its level counts after
// it. The pass writes searchIndexCompactionPassLine with its steps, their total and longest time,
// how long it took, the largest level 0 of any index when it began and when it ended, and why it
// ended. Nothing compacts these indexes while the compactor does not, so a compactor that falls
// behind shows in the log as a level 0 that rises from one step's line to the next, and one that
// fails logs each failure at ERROR, both before any search slows.
func compactSearchIndexes(ctx context.Context, c clock.Clock, compactor searchIndexCompactor) {
	started := c.Now()
	var steps, ran int
	var stepped, longest time.Duration
	l0Before, l0After := int32(-1), int32(-1)
	ended := compactionPassOwedNothing
pass:
	for {
		if ctx.Err() != nil {
			ended = compactionPassStopped
			break
		}
		levels, err := compactor.SearchIndexLevels(ctx)
		if err != nil {
			if ctx.Err() != nil {
				ended = compactionPassStopped
				break
			}
			slog.Error("dispatch: read the bm25 indexes of search_items to compact them", "error", err)
			ended = compactionPassFailed
			break
		}
		var owing []string
		l0After = 0
		for _, index := range levels {
			l0After = max(l0After, index.L0())
			if index.Owing {
				owing = append(owing, index.Index)
			}
		}
		if l0Before < 0 {
			l0Before = l0After
		}
		if len(owing) == 0 {
			break
		}
		if c.Now().Sub(started) >= searchIndexCompactionPassLimit {
			ended = compactionPassLimit
			break
		}
		for _, index := range owing {
			step, err := compactor.CompactSearchIndex(ctx, index)
			switch {
			case errors.Is(err, store.ErrSearchIndexCompactionHeld):
				ended = compactionPassHeld
				break pass
			case errors.Is(err, store.ErrSearchIndexCompactionBusy):
				slog.Info("dispatch: a search index compaction step waited past its lock timeout; the next poll tries again", "index", index, "error", err)
				ended = compactionPassBusy
				break pass
			case err != nil:
				if ctx.Err() != nil {
					ended = compactionPassStopped
				} else {
					slog.Error("dispatch: a search index compaction step failed; the next poll tries again", "index", index, "error", err)
					ended = compactionPassFailed
				}
				break pass
			}
			steps++
			if step.Ran {
				ran++
			}
			stepped += step.Took
			longest = max(longest, step.Took)
			slog.Info(searchIndexCompactionStepLine, "index", index, "l0_before", step.L0Before(), "l0_after", step.L0(),
				"took", step.Took.Round(time.Millisecond).String(), "ran", step.Ran, "levels", step.Levels)
		}
	}
	level := slog.LevelInfo
	if steps == 0 && ended == compactionPassOwedNothing {
		level = slog.LevelDebug
	}
	slog.Log(ctx, level, searchIndexCompactionPassLine, "steps", steps, "ran", ran,
		"stepped", stepped.Round(time.Millisecond).String(), "longest_step", longest.Round(time.Millisecond).String(),
		"took", c.Now().Sub(started).Round(time.Millisecond).String(),
		"max_l0_before", l0Before, "max_l0_after", l0After, "ended", ended)
}

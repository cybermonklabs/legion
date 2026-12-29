package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	searchIndexCompactionInterval = 5 * time.Second
	searchIndexCompactionRetryMax = time.Minute
	searchIndexCompactionPause    = time.Hour
	searchIndexCompactionCuts     = 2
	searchIndexStepSlow           = 5 * time.Second
)

const (
	searchIndexStepLine              = "dispatch: joined segments of a search index"
	searchIndexStepCutLine           = "dispatch: a step that joins segments of a search index was cut off; its join starts from the beginning"
	searchIndexStepBusyLine          = "dispatch: a step that joins segments of a search index waited for a lock until its lock timeout; a later poll tries again"
	searchIndexStepFailedLine        = "dispatch: a step that joins segments of a search index failed; a later poll tries again"
	searchIndexCompactionPausedLine  = "dispatch: the steps that join segments of a search index were cut off twice in a row; this process joins none of that index until the pause ends"
	searchIndexCompactionReadLine    = "dispatch: reading which search indexes have segments to join failed; a later poll tries again"
	searchIndexCompactionRankingLine = "dispatch: reading whether the database ranks with bm25 indexes failed; the search index compaction reads it again"
)

type searchIndexCompactor interface {
	SearchIndexLevels(ctx context.Context) ([]store.SearchIndexLevels, error)
	CompactSearchIndex(ctx context.Context, index string) (store.SearchIndexStep, error)
}

// RunSearchIndexCompaction joins the segments of the bm25 indexes of search_items for as long as
// ctx lasts, and returns at once on a database that ranks without them (store.RankerBuiltin). It
// asks every searchIndexCompactionInterval which index has segments to join, and runs steps
// (store.CompactSearchIndex) until none has.
//
// It makes the joins inside writes rarer and does not end them. These indexes keep pg_textsearch's
// default, under which a write that spills joins segments itself unless a step of another session
// runs or waits on that index. Such a join holds the search items lock, so nothing else is written
// until it ends, and the role's default ends a long one unfinished (store.RoleStatementTimeout).
//
// Every process whose roles include worker runs it (cmd/dispatch/roles.go), with no lease: each
// step tries the key of the steps for its own transaction, and a process that finds it held asks
// again at its next poll.
//
// Where steps on one index are cut off searchIndexCompactionCuts times in a row, the process leaves
// that index for searchIndexCompactionPause and goes on with the others, since each try costs its
// whole limit and may never end. Each process counts for itself, so each makes that many tries in
// a pause's length.
func RunSearchIndexCompaction(ctx context.Context, database *store.Store) {
	retry := duty.Backoff{First: searchIndexCompactionInterval, Max: searchIndexCompactionRetryMax}
	c := clock.Real()
	for {
		ranking, err := database.SearchRanking(ctx, database.Pool)
		if err == nil {
			if ranking.Ranker() == store.RankerBM25 {
				runSearchIndexCompactionOn(ctx, c, database)
			}
			return
		}
		if ctx.Err() != nil {
			return
		}
		slog.Error(searchIndexCompactionRankingLine, "error", err)
		if c.Sleep(ctx, retry.Next()) != nil {
			return
		}
	}
}

func runSearchIndexCompactionOn(ctx context.Context, c clock.Clock, compactor searchIndexCompactor) {
	pass := searchIndexCompaction{clock: c, compactor: compactor, cuts: map[string]int{}, paused: map[string]time.Time{}}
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
	cuts      map[string]int
	paused    map[string]time.Time
}

func (p *searchIndexCompaction) run(ctx context.Context) (ok bool) {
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
			if !index.Owing || p.clock.Now().Before(p.paused[index.Index]) {
				continue
			}
			step, err := p.compactor.CompactSearchIndex(ctx, index.Index)
			switch {
			case ctx.Err() != nil:
				return false
			case errors.Is(err, store.ErrSearchIndexStepHeld):
				return true
			case errors.Is(err, store.ErrSearchIndexStepBusy):
				slog.Info(searchIndexStepBusyLine, "index", index.Index, "took", step.Took, "error", err)
			case errors.Is(err, store.ErrSearchIndexStepCut):
				p.cut(index.Index, step, err)
				joined = true
			case err != nil:
				slog.Error(searchIndexStepFailedLine, "index", index.Index, "error", err)
				return false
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
	return true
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

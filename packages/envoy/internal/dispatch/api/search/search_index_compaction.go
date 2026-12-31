package search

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
	searchIndexCompactionInterval    = 5 * time.Second
	searchIndexCompactionRetryMax    = time.Minute
	searchIndexCompactionAskAgain    = 10 * time.Minute
	searchIndexCompactionFailedPause = time.Minute
	searchIndexCompactionPause       = time.Hour
	searchIndexCompactionCuts        = 2
	searchIndexVacuumLong            = 30 * time.Minute
	searchIndexStepSlow              = 5 * time.Second
)

const (
	searchIndexStepLine              = "dispatch: joined segments of a search index"
	searchIndexStepCutLine           = "dispatch: a step that joins segments of a search index was cut off; its join starts from the beginning"
	searchIndexStepBusyLine          = "dispatch: a step that joins segments of a search index waited for a lock until its lock timeout; a later poll tries again"
	searchIndexVacuumLongLine        = "dispatch: this process has long left a search index to a VACUUM or an ANALYZE of search_items, or to several in turn; it joins none of that index's segments while it finds one there"
	searchIndexStepFailedLine        = "dispatch: a step that joins segments of a search index failed; a later poll tries again"
	searchIndexCompactionPausedLine  = "dispatch: the steps that join segments of a search index were cut off twice in a row; this process joins none of that index until the pause ends"
	searchIndexCompactionReadLine    = "dispatch: reading which search indexes have segments to join failed; a later poll tries again"
	searchIndexJoinsInWritesLine     = "dispatch: leaving the joins of a search index to the steps failed, so its writes still join segments; a later poll tries again"
	searchIndexCompactionRankingLine = "dispatch: reading whether the database ranks with bm25 indexes failed; this process joins no segments of the search indexes"
)

type searchIndexCompactor interface {
	SearchIndexNames(ctx context.Context) ([]string, error)
	SearchIndexLevels(ctx context.Context, index string) (store.SearchIndexLevels, error)
	LeaveSearchIndexJoinsToSteps(ctx context.Context, index string) error
	SearchIndexOwesJoin(ctx context.Context, index string) (bool, error)
	CompactSearchIndex(ctx context.Context, index string) (store.SearchIndexStep, error)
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
// than the first index that has some to join. It neither counts nor asks an index that it has paused.
//
// As it counts, a pass leaves the joins of each index to the steps (store.LeaveSearchIndexJoinsToSteps).
// Until then an index keeps pg_textsearch's default, under which a write that spills joins segments
// itself unless a step of another session runs or waits on that index. Such a join holds the search
// items lock, so nothing else is written until it ends, and the role's default ends a long one
// unfinished (store.RoleStatementTimeout). An index that is built or restored later is left to the
// steps at the next pass. No migration and no index build sets the option, so it stands only on a
// database that a worker has served.
//
// Every process whose roles include worker runs it (cmd/dispatch/roles.go), with no lease for the
// pass: each step tries the lease of the steps for its own transaction, and a process that finds it
// held asks again at its next poll.
//
// An index whose counts, option, question or step fails is paused for searchIndexCompactionFailedPause, and
// the process goes on with the others. The first read of the counts after that takes it up again,
// also inside a pass that still joins segments of the others. The process counts every index before it
// asks one, so it says which cannot be counted also where another process's step ends its pass at an
// earlier index. Where the indexes cannot even be listed, the pass ends, and the next one comes later
// after each such pass.
//
// A pass leaves an index alone where a VACUUM or an ANALYZE has its lock or waits for it
// (store.ErrSearchIndexStepBesideVacuum), and looks again at the next poll. searchIndexVacuumLong
// after it first found one there, it says so once.
//
// Where steps on one index are cut off searchIndexCompactionCuts times in a row, the process leaves
// that index for searchIndexCompactionPause and goes on with the others, since each try costs its
// whole limit and may never end. Each process counts for itself, so each makes that many tries in
// a pause's length.
func RunSearchIndexCompaction(ctx context.Context, database *store.Store) {
	if ranksWithSearchIndexes(ctx, database, searchIndexCompactionRankingLine) {
		runSearchIndexCompactionOn(ctx, clock.Real(), database)
	}
}

func ranksWithSearchIndexes(ctx context.Context, database *store.Store, failedLine string) bool {
	ranking, err := database.SearchRanking(ctx, database.Pool)
	if err != nil {
		slog.Error(failedLine, "error", err)
		return false
	}
	return ranking.Ranker() == store.RankerBM25
}

func runSearchIndexCompactionOn(ctx context.Context, c clock.Clock, compactor searchIndexCompactor) {
	runSearchIndexPasses(ctx, c, newSearchIndexCompaction(c, compactor).run)
}

func runSearchIndexPasses(ctx context.Context, c clock.Clock, pass func(context.Context) (ok bool)) {
	retry := duty.Backoff{First: searchIndexCompactionInterval, Max: searchIndexCompactionRetryMax}
	for ctx.Err() == nil {
		wait := searchIndexCompactionInterval
		if pass(ctx) {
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
	vacuumed  map[string]searchIndexVacuum
}

type searchIndexVacuum struct {
	since time.Time
	told  bool
}

type searchIndexSettled struct {
	levels []int32
	at     time.Time
}

func newSearchIndexCompaction(c clock.Clock, compactor searchIndexCompactor) *searchIndexCompaction {
	return &searchIndexCompaction{clock: c, compactor: compactor,
		settled: map[string]searchIndexSettled{}, cuts: map[string]int{}, paused: map[string]time.Time{}, vacuumed: map[string]searchIndexVacuum{}}
}

func (p *searchIndexCompaction) run(ctx context.Context) (ok bool) {
	for joined := true; joined; {
		joined = false
		indexes, err := p.count(ctx)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error(searchIndexCompactionReadLine, "error", err)
			}
			return false
		}
		for _, index := range indexes {
			owes, err := p.owesJoin(ctx, index)
			if err != nil {
				if ctx.Err() != nil {
					return false
				}
				p.failed(searchIndexCompactionReadLine, index.Index, err)
				continue
			}
			if !owes {
				delete(p.vacuumed, index.Index)
				continue
			}
			step, err := p.compactor.CompactSearchIndex(ctx, index.Index)
			if !errors.Is(err, store.ErrSearchIndexStepBesideVacuum) && !errors.Is(err, store.ErrSearchIndexStepHeld) {
				delete(p.vacuumed, index.Index)
			}
			switch {
			case ctx.Err() != nil:
				return false
			case errors.Is(err, store.ErrSearchIndexStepHeld):
				return true
			case errors.Is(err, store.ErrSearchIndexStepBesideVacuum):
				p.leaveToVacuum(index.Index)
			case errors.Is(err, store.ErrSearchIndexStepBusy):
				slog.Info(searchIndexStepBusyLine, "index", index.Index, "took", step.Took, "error", err)
			case errors.Is(err, store.ErrSearchIndexStepCut):
				p.cut(index.Index, step, err)
				joined = true
			case err != nil:
				p.failed(searchIndexStepFailedLine, index.Index, err)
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

func (p *searchIndexCompaction) count(ctx context.Context) (counted []store.SearchIndexLevels, err error) {
	names, err := p.compactor.SearchIndexNames(ctx)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		if p.clock.Now().Before(p.paused[name]) {
			continue
		}
		delete(p.paused, name)
		index, err := p.compactor.SearchIndexLevels(ctx, name)
		line := searchIndexCompactionReadLine
		if err == nil && index.JoinsInWrites {
			err, line = p.compactor.LeaveSearchIndexJoinsToSteps(ctx, name), searchIndexJoinsInWritesLine
		}
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case err != nil:
			p.failed(line, name, err)
		default:
			counted = append(counted, index)
		}
	}
	return counted, nil
}

func (p *searchIndexCompaction) owesJoin(ctx context.Context, index store.SearchIndexLevels) (bool, error) {
	now := p.clock.Now()
	if last, known := p.settled[index.Index]; known && slices.Equal(last.levels, index.Levels) && now.Before(last.at.Add(searchIndexCompactionAskAgain)) {
		return false, nil
	}
	owes, err := p.compactor.SearchIndexOwesJoin(ctx, index.Index)
	if err == nil && !owes {
		p.settled[index.Index] = searchIndexSettled{levels: index.Levels, at: now}
	}
	return owes, err
}

func (p *searchIndexCompaction) leaveToVacuum(index string) {
	vacuum, known := p.vacuumed[index]
	if !known {
		vacuum.since = p.clock.Now()
	}
	if waited := p.clock.Now().Sub(vacuum.since); waited >= searchIndexVacuumLong && !vacuum.told {
		vacuum.told = true
		slog.Warn(searchIndexVacuumLongLine, "index", index, "for", waited)
	}
	p.vacuumed[index] = vacuum
}

func (p *searchIndexCompaction) failed(line, index string, err error) {
	slog.Error(line, "index", index, "pause", searchIndexCompactionFailedPause, "error", err)
	p.paused[index] = p.clock.Now().Add(searchIndexCompactionFailedPause)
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

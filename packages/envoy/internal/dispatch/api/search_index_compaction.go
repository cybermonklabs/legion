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
	searchIndexCompactionInterval    = 5 * time.Second
	searchIndexCompactionRetryMax    = time.Minute
	searchIndexCompactionAskAgain    = 10 * time.Minute
	searchIndexCompactionFailedPause = time.Minute
	searchIndexCompactionPause       = time.Hour
	searchIndexCompactionCuts        = 2
	searchIndexVacuumLong            = 30 * time.Minute
	searchIndexStepSlow              = 5 * time.Second
	searchIndexGiveBackLimit         = time.Second
	searchIndexGiveBackCalls         = 256
	searchIndexGiveBackJoinLimit     = 5 * time.Second
	searchIndexGiveBackJoinEach      = 32
	searchIndexGiveBackFirstJoinEach = 8
)

const (
	searchIndexStepLine              = "dispatch: joined segments of a search index"
	searchIndexStepCutLine           = "dispatch: a step that joins segments of a search index was cut off; its join starts from the beginning"
	searchIndexStepGaveWayLine       = "dispatch: a step that joins segments of a search index was cancelled, as one is for a session that waits for it; a later poll starts its join from the beginning"
	searchIndexStepEndedLine         = "dispatch: cancelled another process's step that joins segments of a search index, because a session waited for it"
	searchIndexStepLookLine          = "dispatch: looking for a session that waits for a step on a search index failed; a later poll looks again"
	searchIndexStepBusyLine          = "dispatch: a step that joins segments of a search index waited for a lock until its lock timeout; a later poll tries again"
	searchIndexVacuumLongLine        = "dispatch: this process has long left a search index to a VACUUM or an ANALYZE of search_items, or to several in turn; it joins none of that index's segments while it finds one there"
	searchIndexStepFailedLine        = "dispatch: a step that joins segments of a search index failed; a later poll tries again"
	searchIndexCompactionPausedLine  = "dispatch: the steps that join segments of a search index were cut off twice in a row; this process joins none of that index until the pause ends"
	searchIndexJoinsToStepsLine      = "dispatch: leaving the joins of a search index to the steps failed; a later poll tries again, and no search index is written out until then"
	searchIndexGiveBackLongLine      = "dispatch: a search index still has old pages of a large join after many short steps that give them back; its next step gives them back in one go, and searches and saves wait for it"
	searchIndexGiveBackSyncLine      = "dispatch: PostgreSQL reads with io_method=sync, where a step that is cut off can lose pages, so one step gave the old pages of a large join back in one go, and searches and saves waited for it"
	searchIndexCompactionReadLine    = "dispatch: reading which search indexes have segments to join failed; a later poll tries again"
	searchIndexCompactionRankingLine = "dispatch: reading whether the database ranks with bm25 indexes failed; this process joins no segments of the search indexes"
)

type searchIndexCompactor interface {
	SearchIndexNames(ctx context.Context) ([]string, error)
	SearchIndexLevels(ctx context.Context, index string) (store.SearchIndexLevels, error)
	SearchIndexOwesJoin(ctx context.Context, index string) (bool, error)
	CompactSearchIndex(ctx context.Context, index string) (store.SearchIndexStep, error)
	EndSearchIndexStepWaitedFor(ctx context.Context) (bool, error)
	CompactFullSearchIndex(ctx context.Context, counted store.SearchIndexLevels, limit time.Duration) (store.SearchIndexStep, error)
	LeaveSearchIndexJoinsToSteps(ctx context.Context) error
	searchIndexWriter
}

// SearchIndexUpkeep is how a worker keeps the bm25 indexes of search_items. OneList is whether its searches
// can rank the one keyword list, which reads the notes of the rows that are not written out yet.
//
// JoinsInSteps is whether only the steps join segments. RunSearchIndexCompaction then sets that on every
// index and takes a step only where many segments wait, and RunSearchIndexWriteOut writes the indexes out
// beside the steps. Without it the indexes keep pg_textsearch's default, and RunSearchIndexCompaction writes
// them out itself, between its steps.
//
// StepsApart goes with JoinsInSteps. No write-out then runs beside a step, and every step is small
// (store.SearchIndexSmallStepDue). pg_textsearch ends a write-out with a pass over the whole index that flushes
// each changed page, and no save goes into the index until the pass ends. Beside a join of some GB the pass
// found the pages that the join had just written, up to 45,048 flushes of the log in 15 s, and new text waited
// for 40 s. Both jobs write out, under the lease of the steps: a job that only tried for the lease could find it
// held each time, so the job of the steps writes out after each of them. A save must not write an index out
// itself either, so the server needs pg_textsearch.memtable_pages_threshold well above what is saved during a
// step, and pg_textsearch.bulk_load_threshold = 0.
type SearchIndexUpkeep struct {
	OneList      bool
	JoinsInSteps bool
	StepsApart   bool
}

func (u SearchIndexUpkeep) writesOutBesideSteps() bool { return u.JoinsInSteps && !u.StepsApart }

// RunSearchIndexCompaction joins the segments of the bm25 indexes of search_items for as long as
// ctx lasts, and returns at once on a database that ranks without them (store.RankerBuiltin). Every
// searchIndexCompactionInterval it reads how many segments each index has, asks which index has
// some to join, and runs steps (store.CompactSearchIndex) until none has. With upkeep.JoinsInSteps it takes
// a step only where a level of an index is full (store.CompactFullSearchIndex), and gives the old pages of a
// large join back in short calls (searchIndexCompaction.step).
//
// The question is slow on a large index (store.SearchIndexOwesJoin). After a no, the process asks
// it again of the same index only once the counts have changed, or searchIndexCompactionAskAgain
// has passed: segments that lost rows can be due for a join with no change of a count. It asks one
// index at a time, right before its step, so where another process's step runs it asks no further
// than the first index that has some to join. It neither counts nor asks an index that it has paused.
//
// Without upkeep.JoinsInSteps it makes the joins inside writes rarer and does not end them. The indexes then
// keep pg_textsearch's default, under which a write that spills joins segments itself unless a step of
// another session runs or waits on that index. Such a join holds the search items lock, so where the worker
// has one writer nothing else is written until it ends, and the role's default ends a long one unfinished
// (store.RoleStatementTimeout). A pass then also writes the indexes out, before its joins and after each of their steps
// (searchIndexWriteOut).
//
// With upkeep.JoinsInSteps each pass, after its look for a session that waits for a step, sets the option
// that ends those joins on every index that lacks it (store.LeaveSearchIndexJoinsToSteps). The option stays
// when a worker without upkeep.JoinsInSteps follows: its steps then make every join, which is all that the
// option changes for it.
//
// Every process whose roles include worker runs it (cmd/dispatch/roles.go), with no lease for the
// pass: each step tries the lease of the steps for its own transaction, and a process that finds it
// held asks again at its next poll. At the start of each poll, whatever the indexes owe, it ends
// the step of another process for which a session waits (store.EndSearchIndexStepWaitedFor), since
// that process may be gone. The same look tells of a step that hangs.
//
// An index whose counts, question or step fails is paused for searchIndexCompactionFailedPause, and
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
// a pause's length. A step that was cancelled before its limit (store.ErrSearchIndexStepGaveWay)
// neither counts as a cut nor starts the count again, and a later poll tries its index again.
func RunSearchIndexCompaction(ctx context.Context, database *store.Store, upkeep SearchIndexUpkeep) {
	if ranksWithSearchIndexes(ctx, database, searchIndexCompactionRankingLine) {
		runSearchIndexCompactionOn(ctx, clock.Real(), database, upkeep)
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

func runSearchIndexCompactionOn(ctx context.Context, c clock.Clock, compactor searchIndexCompactor, upkeep SearchIndexUpkeep) {
	runSearchIndexPasses(ctx, c, newSearchIndexCompaction(c, compactor, upkeep).run)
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
	upkeep    SearchIndexUpkeep
	writeOut  *searchIndexWriteOut // nil where the write-outs run beside the steps
	settled   map[string]searchIndexSettled
	levels    map[string][]int32
	giveBacks map[string]int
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

func newSearchIndexCompaction(c clock.Clock, compactor searchIndexCompactor, upkeep SearchIndexUpkeep) *searchIndexCompaction {
	p := &searchIndexCompaction{clock: c, compactor: compactor, upkeep: upkeep,
		settled: map[string]searchIndexSettled{}, levels: map[string][]int32{}, giveBacks: map[string]int{}, cuts: map[string]int{}, paused: map[string]time.Time{}, vacuumed: map[string]searchIndexVacuum{}}
	if !upkeep.writesOutBesideSteps() {
		p.writeOut = newSearchIndexWriteOut(c, compactor, upkeep)
	}
	return p
}

func (p *searchIndexCompaction) run(ctx context.Context) (ok bool) {
	p.endStepWaitedFor(ctx)
	left := !p.upkeep.JoinsInSteps || p.leaveJoinsToSteps(ctx)
	if p.writeOut == nil {
		return p.join(ctx, func() {}) && left
	}
	wrote := p.writeOut.run(ctx)
	joined := p.join(ctx, func() { wrote = wrote && p.writeOut.run(ctx) })
	return joined && wrote && left
}

func (p *searchIndexCompaction) leaveJoinsToSteps(ctx context.Context) (ok bool) {
	err := p.compactor.LeaveSearchIndexJoinsToSteps(ctx)
	if err == nil || errors.Is(err, store.ErrSearchIndexStepHeld) || errors.Is(err, store.ErrSearchIndexStepBusy) {
		return true
	}
	if ctx.Err() == nil {
		slog.Error(searchIndexJoinsToStepsLine, "error", err)
	}
	return false
}

func (p *searchIndexCompaction) join(ctx context.Context, afterStep func()) (ok bool) {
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
			step, err := p.step(ctx, index)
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
			case errors.Is(err, store.ErrSearchIndexStepGaveWay):
				slog.Info(searchIndexStepGaveWayLine, "index", index.Index, "took", step.Took, "error", err)
			case errors.Is(err, store.ErrSearchIndexStepBusy):
				slog.Info(searchIndexStepBusyLine, "index", index.Index, "took", step.Took, "error", err)
			case errors.Is(err, store.ErrSearchIndexStepShort):
				p.giveBacks[index.Index]--
				p.paused[index.Index] = p.clock.Now().Add(searchIndexCompactionInterval / 2)
				if p.giveBacks[index.Index] == 0 {
					slog.Warn(searchIndexGiveBackLongLine, "index", index.Index)
				}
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
			afterStep()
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
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case err != nil:
			p.failed(searchIndexCompactionReadLine, name, err)
		default:
			p.noteLargeJoin(index)
			counted = append(counted, index)
		}
	}
	return counted, nil
}

func (p *searchIndexCompaction) endStepWaitedFor(ctx context.Context) {
	ended, err := p.compactor.EndSearchIndexStepWaitedFor(ctx)
	if ended {
		slog.Info(searchIndexStepEndedLine)
	}
	if err != nil && ctx.Err() == nil {
		slog.Warn(searchIndexStepLookLine, "error", err)
	}
}

// owesJoin is whether a step joins segments of index now. Where only the steps join, one is worth it only at
// a full level, because a search waits while a step publishes its join. While old pages of a large join can
// wait, the next join has to be one of small segments: a short step cannot end another.
func (p *searchIndexCompaction) owesJoin(ctx context.Context, index store.SearchIndexLevels) (bool, error) {
	if p.upkeep.JoinsInSteps {
		levels, full := index.Levels, store.SearchIndexLevelFull
		if p.giveBacks[index.Index] > 0 {
			levels = levels[:1]
		}
		if p.upkeep.StepsApart {
			full = store.SearchIndexSmallStepDue
		}
		if !full(levels) {
			return false, nil
		}
	}
	now := p.clock.Now()
	if last, known := p.settled[index.Index]; known && now.Before(last.at.Add(searchIndexCompactionAskAgain)) && slices.Equal(last.levels, index.Levels) {
		return false, nil
	}
	owes, err := p.compactor.SearchIndexOwesJoin(ctx, index.Index)
	if err == nil && !owes {
		p.settled[index.Index] = searchIndexSettled{levels: index.Levels, at: now}
	}
	return owes, err
}

// step takes one step on index. Where only the steps join, the step after a large join first gives the old
// pages back, 16 MB at a time, and each time it waits for the searches that score on the index while every
// later search and save waits for it. For a join of 3.7 GB that took 157 s, and a text that was saved
// meanwhile was found after up to 65 s. So that step has searchIndexGiveBackLimit, and where it is cut off it is
// called again at the next pass, until a call ends by itself. Pages that it gave back stay so, and such a cut
// does not count towards the two that pause an index. Each call gives back 16 MB at least, so
// searchIndexGiveBackCalls are enough for the largest join. After as many the step has its whole limit again.
//
// The call that gives the last pages back also joins eight segments, and no call gives pages back without a
// join to make. Eight small ones took up to 1.7 s, so every call that searchIndexGiveBackJoinEach divides has
// searchIndexGiveBackJoinLimit. Before the first of those it is every one that searchIndexGiveBackFirstJoinEach
// divides: a join of segments of up to 64 MB is frequent and leaves pages for about six calls, and a process that
// starts can find no old pages at all. The small segments then wait for about a minute and not for four.
func (p *searchIndexCompaction) step(ctx context.Context, counted store.SearchIndexLevels) (store.SearchIndexStep, error) {
	index := counted.Index
	if !p.upkeep.JoinsInSteps {
		return p.compactor.CompactSearchIndex(ctx, index)
	}
	counted.Small = p.upkeep.StepsApart
	limit := time.Duration(0)
	if left := p.giveBacks[index]; left > 0 {
		limit = searchIndexGiveBackLimit
		call := searchIndexGiveBackCalls - left + 1
		if call%searchIndexGiveBackJoinEach == 0 || call < searchIndexGiveBackJoinEach && call%searchIndexGiveBackFirstJoinEach == 0 {
			limit = searchIndexGiveBackJoinLimit
		}
	}
	step, err := p.compactor.CompactFullSearchIndex(ctx, counted, limit)
	if step.NotShort {
		delete(p.giveBacks, index)
		slog.Warn(searchIndexGiveBackSyncLine, "index", index, "took", step.Took)
	}
	return step, err
}

// noteLargeJoin reads from the counts that old pages of a large join can wait in index: where the number of
// segments of more than 64 MB at a level has changed since this process last counted, and, at its first count,
// where such a segment stands. The number falls where eight of up to 512 MB become one of that size again. The
// pages wait until eight small segments stand again, and nothing else tells a process that starts meanwhile of
// them. It also reads that a later step has joined new segments, which a step does only after it has given all old
// pages back.
func (p *searchIndexCompaction) noteLargeJoin(index store.SearchIndexLevels) {
	before := p.levels[index.Index]
	p.levels[index.Index] = index.Levels
	for level, segments := range index.Levels {
		stood := int32(0)
		if level < len(before) {
			stood = before[level]
		}
		if level >= 2 && segments != stood {
			p.giveBacks[index.Index] = searchIndexGiveBackCalls
			return
		}
	}
	if len(before) > 0 && index.Levels[0] < before[0] {
		delete(p.giveBacks, index.Index)
	}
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

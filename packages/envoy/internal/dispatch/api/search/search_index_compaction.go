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
	searchIndexGiveBackLimit         = time.Second
	searchIndexGiveBackCalls         = 256
	searchIndexGiveBackFewCalls      = 32
	searchIndexGiveBackJoinLimit     = 5 * time.Second
	searchIndexGiveBackJoinEach      = 32
	searchIndexGiveBackFewJoinEach   = 8
	searchIndexLargeJoinQuiet        = 5 * time.Minute
	searchIndexLargeJoinMost         = 32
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
	CompactFullSearchIndex(ctx context.Context, index string, limit time.Duration) (store.SearchIndexStep, error)
	CompactLargeSegments(ctx context.Context, index string, stood int32) (store.SearchIndexStep, error)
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
type SearchIndexUpkeep struct {
	OneList      bool
	JoinsInSteps bool
}

// RunSearchIndexCompaction joins the segments of the bm25 indexes of search_items for as long as
// ctx lasts, and returns at once on a database that ranks without them (store.RankerBuiltin). Every
// searchIndexCompactionInterval it reads how many segments each index has, asks which index has
// some to join, and runs steps (store.CompactSearchIndex) until none has. With upkeep.JoinsInSteps it takes
// a step only where a level of an index is full (store.CompactFullSearchIndex) or, mostly in quiet times, where
// enough new segments of more than 512 MB stand (store.CompactLargeSegments), and gives the old pages of a large
// join back in short calls (searchIndexCompaction.step).
//
// The question is slow on a large index (store.SearchIndexOwesJoin). After a no, the process asks
// it again of the same index only once the counts have changed, or searchIndexCompactionAskAgain
// has passed: segments that lost rows can be due for a join with no change of a count. It asks one
// index at a time, right before its step, so where another process's step runs it asks no further
// than the first index that has some to join. It neither counts nor asks an index that it has paused.
//
// Without upkeep.JoinsInSteps it makes the joins inside writes rarer and does not end them. The indexes then
// keep pg_textsearch's default, under which a write that spills joins segments itself unless a step of
// another session runs or waits on that index. Such a join holds the search items lock, so nothing else is
// written until it ends, and the role's default ends a long one unfinished (store.RoleStatementTimeout). A
// pass then also writes the indexes out, before its joins and after each of their steps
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
	writeOut  *searchIndexWriteOut // nil with SearchIndexUpkeep.JoinsInSteps
	settled   map[string]searchIndexSettled
	levels    map[string][]int32
	giveBacks map[string]int
	large     map[string]int32 // segments of more than 512 MB after the last join of such
	joined    time.Time        // when a step last joined small segments of any index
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
	p := &searchIndexCompaction{clock: c, compactor: compactor,
		settled: map[string]searchIndexSettled{}, levels: map[string][]int32{}, giveBacks: map[string]int{}, large: map[string]int32{}, cuts: map[string]int{}, paused: map[string]time.Time{}, vacuumed: map[string]searchIndexVacuum{}}
	if !upkeep.JoinsInSteps {
		p.writeOut = newSearchIndexWriteOut(c, compactor, upkeep)
	}
	return p
}

func (p *searchIndexCompaction) run(ctx context.Context) (ok bool) {
	p.endStepWaitedFor(ctx)
	if p.writeOut == nil {
		left := p.leaveJoinsToSteps(ctx)
		return p.join(ctx, func() {}) && left
	}
	wrote := p.writeOut.run(ctx)
	joined := p.join(ctx, func() { wrote = wrote && p.writeOut.run(ctx) })
	return joined && wrote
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
			p.noteLargeSegments(index)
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
	if p.writeOut == nil {
		levels := index.Levels
		if p.giveBacks[index.Index] > 0 {
			levels = levels[:1]
		}
		if !store.SearchIndexLevelFull(levels) && (p.giveBacks[index.Index] > 0 || !p.largeJoinDue(index)) {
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
// searchIndexGiveBackCalls are enough for the largest join, and searchIndexGiveBackFewCalls for one of segments
// of up to 64 MB. After as many the step has its whole limit again.
//
// The call that gives the last pages back also joins eight segments, and no call gives pages back without a
// join to make. Eight small ones took up to 1.7 s, so one call in searchIndexGiveBackJoinEach has
// searchIndexGiveBackJoinLimit. After a join of segments of up to 64 MB, which is frequent and leaves pages for
// about six calls, it is one in searchIndexGiveBackFewJoinEach, so that the small segments do not wait for long.
func (p *searchIndexCompaction) step(ctx context.Context, counted store.SearchIndexLevels) (store.SearchIndexStep, error) {
	index := counted.Index
	if p.writeOut != nil {
		return p.compactor.CompactSearchIndex(ctx, index)
	}
	if !store.SearchIndexLevelFull(counted.Levels) {
		return p.joinLarge(ctx, counted)
	}
	limit := time.Duration(0)
	if left := p.giveBacks[index]; left > 0 {
		limit = searchIndexGiveBackLimit
		if left%searchIndexGiveBackJoinEach == 1 || left <= searchIndexGiveBackFewCalls && left%searchIndexGiveBackFewJoinEach == 1 {
			limit = searchIndexGiveBackJoinLimit
		}
	}
	step, err := p.compactor.CompactFullSearchIndex(ctx, index, limit)
	if step.NotShort {
		delete(p.giveBacks, index)
		slog.Warn(searchIndexGiveBackSyncLine, "index", index, "took", step.Took)
	}
	return step, err
}

// largeJoinDue is whether segments of more than 512 MB of index are joined now. Such a join takes minutes. Meanwhile
// no step joins small segments of any index, and those of this one then wait for its old pages too, so beside many
// writes it would leave more small segments than it takes large ones away. So it waits until no step has joined
// small ones for searchIndexLargeJoinQuiet. Where searchIndexLargeJoinMost stand it does not, since under a load
// that never rests their number would grow without end.
func (p *searchIndexCompaction) largeJoinDue(index store.SearchIndexLevels) bool {
	if !store.SearchIndexLargeJoinDue(index.Levels, p.large[index.Index]) {
		return false
	}
	return p.clock.Now().Sub(p.joined) >= searchIndexLargeJoinQuiet || store.SearchIndexLargeSegments(index.Levels) >= searchIndexLargeJoinMost
}

// joinLarge joins the newest segments of more than 512 MB. Whether the step ended, was cut off or found nothing to
// join, the next one waits for store.SearchIndexLargeJoinNew more of them: a second try at once would cost its whole
// limit again, and two cuts would rest the small segments too. Where the step did not run, or was cancelled for a
// session that waited for it, a later pass tries it.
func (p *searchIndexCompaction) joinLarge(ctx context.Context, counted store.SearchIndexLevels) (store.SearchIndexStep, error) {
	step, err := p.compactor.CompactLargeSegments(ctx, counted.Index, p.large[counted.Index])
	if err == nil && store.SearchIndexLargeJoinDue(step.LevelsBefore, p.large[counted.Index]) || errors.Is(err, store.ErrSearchIndexStepCut) {
		p.large[counted.Index] = store.SearchIndexLargeSegments(counted.Levels)
	}
	return step, err
}

// noteLargeSegments keeps the lowest number of segments of more than 512 MB since the last join of such, which is
// what that join left, whichever process made it. A process that counts for the first time does not know it. It
// takes the next join for due where eight stand, at the price of one join too many for each start.
func (p *searchIndexCompaction) noteLargeSegments(index store.SearchIndexLevels) {
	now := store.SearchIndexLargeSegments(index.Levels)
	stood, known := p.large[index.Index]
	if !known {
		stood = now - store.SearchIndexLargeJoinNew
	}
	p.large[index.Index] = min(stood, now)
}

// noteLargeJoin reads from the counts that old pages of a large join can wait in index: where the number of
// segments of more than 64 MB at a level has changed since this process last counted, and, at its first count,
// where such a segment stands. The number falls where eight of up to 512 MB become one of that size again, and one
// more of that size comes from eight of up to 64 MB, which leave fewer pages. The pages wait until eight small
// segments stand again, and nothing else tells a process that starts meanwhile of them. It also reads that a later
// step has joined new segments, which a step does only after it has given all old pages back, and when that was
// (largeJoinDue).
func (p *searchIndexCompaction) noteLargeJoin(index store.SearchIndexLevels) {
	before := p.levels[index.Index]
	p.levels[index.Index] = index.Levels
	joined := len(before) > 0 && index.Levels[0] < before[0]
	if joined {
		p.joined = p.clock.Now()
	}
	for level, segments := range index.Levels {
		stood := int32(0)
		if level < len(before) {
			stood = before[level]
		}
		if level < 2 || segments == stood {
			continue
		}
		p.giveBacks[index.Index] = searchIndexGiveBackCalls
		if level == 2 && segments > stood && len(before) > 0 {
			p.giveBacks[index.Index] = searchIndexGiveBackFewCalls
		}
		return
	}
	if joined {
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

package api

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// spillForCompaction writes n comment rows of search_items, numbered from from, and after each
// spills the memtables of search_items_bm25 and search_items_bm25_comment (bm25_spill_index), so
// each gains a level-0 segment a row: the indexes are built with compaction = 'manual', so nothing
// compacts them. It answers search_items_bm25's levels after, and fails t unless it owes a pass.
func spillForCompaction(t *testing.T, database *store.Store, from, n int) store.SearchIndexLevels {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for i := from; i < from+n; i++ {
		text := fmt.Sprintf("compaction probe %d alpha beta gamma", i)
		if _, err := conn.Exec(ctx, `
			insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
			values ('comment', $1, now(), 'comment', $1, $2, to_tsvector('english', $2))`, fmt.Sprintf("compaction-probe-%d", i), text); err != nil {
			t.Fatalf("write search item %d: %v", i, err)
		}
		if _, err := conn.Exec(ctx, `select bm25_spill_index('search_items_bm25'), bm25_spill_index('search_items_bm25_comment')`); err != nil {
			t.Fatalf("spill after search item %d: %v", i, err)
		}
	}
	levels := compactionLevelsOf(t, database, "search_items_bm25")
	if !levels.Owing || levels.L0() < int32(n) {
		t.Fatalf("after %d spills search_items_bm25 reads %+v; want %d or more segments at level 0 and a pass owed", n, levels, n)
	}
	return levels
}

// compactionLevelsOf is index's levels as store.SearchIndexLevels reads them.
func compactionLevelsOf(t *testing.T, database *store.Store, index string) store.SearchIndexLevels {
	t.Helper()
	levels, err := database.SearchIndexLevels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(levels, func(l store.SearchIndexLevels) bool { return l.Index == index })
	if at < 0 {
		t.Fatalf("SearchIndexLevels read no %s among %+v", index, levels)
	}
	return levels[at]
}

// requireNothingOwed fails t unless no bm25 index of search_items owes a pass.
func requireNothingOwed(t *testing.T, database *store.Store, when string) {
	t.Helper()
	levels, err := database.SearchIndexLevels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range levels {
		if index.Owing {
			t.Fatalf("%s: %s reads %v and owes a pass; want none owed", when, index.Index, index.Levels)
		}
	}
}

// compactionRecords is the records of recorder whose message is message.
func compactionRecords(recorder *logtest.Recorder, message string) []slog.Record {
	var records []slog.Record
	for _, record := range recorder.Records() {
		if record.Message == message {
			records = append(records, record)
		}
	}
	return records
}

// recordAttrs is record's attributes by key.
func recordAttrs(record slog.Record) map[string]slog.Value {
	attrs := map[string]slog.Value{}
	record.Attrs(func(attr slog.Attr) bool {
		attrs[attr.Key] = attr.Value
		return true
	})
	return attrs
}

// One pass compacts until no index owes a pass, and brings level 0 of search_items_bm25 down from
// the nine segments the test spilled. Each step logs its line with the index, its level 0 just
// before and just after its pass, how long it took, whether a pass ran and its levels after it, so
// a compactor that falls behind shows as a level 0 rising from one line to the next: the first step
// of search_items_bm25 reads the nine segments before it and fewer after it. The pass logs its own
// line at INFO with its steps, the largest level 0 when it began and when it ended, and why it
// ended.
func TestTheSearchIndexCompactorBringsLevelZeroDownAndLogsEachStepAndItsPass(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the pass's lines.
	database := storetest.Open(t)
	before := spillForCompaction(t, database, 0, 9)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	compactSearchIndexes(context.Background(), clock.Real(), database)
	after := compactionLevelsOf(t, database, "search_items_bm25")
	if after.L0() >= before.L0() {
		t.Fatalf("the pass left search_items_bm25 at %v from %v; want level 0 brought down", after.Levels, before.Levels)
	}
	requireNothingOwed(t, database, "after the pass")
	steps := compactionRecords(records, searchIndexCompactionStepLine)
	var first map[string]slog.Value
	for _, step := range steps {
		attrs := recordAttrs(step)
		for _, key := range []string{"index", "l0_before", "l0_after", "took", "ran", "levels"} {
			if _, ok := attrs[key]; !ok {
				t.Fatalf("a step's line %v holds no %s", attrs, key)
			}
		}
		if _, err := time.ParseDuration(attrs["took"].String()); err != nil {
			t.Fatalf("a step's line reads took %q, which is no duration: %v", attrs["took"], err)
		}
		if attrs["l0_after"].Int64() > attrs["l0_before"].Int64() {
			t.Fatalf("a step's line %v reads more level-0 segments after its pass than before it, with nothing writing", attrs)
		}
		if first == nil && attrs["index"].String() == "search_items_bm25" {
			first = attrs
		}
	}
	if first == nil || !first["ran"].Bool() || first["l0_before"].Int64() != int64(before.L0()) || first["l0_after"].Int64() >= int64(before.L0()) {
		t.Fatalf("the first step line of search_items_bm25 reads %v among %d step lines; want a pass that ran, l0_before %d and l0_after below it",
			first, len(steps), before.L0())
	}
	passes := compactionRecords(records, searchIndexCompactionPassLine)
	if len(passes) != 1 || passes[0].Level != slog.LevelInfo {
		t.Fatalf("the pass logged %d pass lines (%v); want one at INFO", len(passes), passes)
	}
	attrs := recordAttrs(passes[0])
	if attrs["steps"].Int64() != int64(len(steps)) || attrs["ended"].String() != compactionPassOwedNothing ||
		attrs["max_l0_before"].Int64() < int64(before.L0()) || attrs["max_l0_after"].Int64() >= int64(before.L0()) {
		t.Fatalf("the pass's line reads %v; want %d steps, ended %q, and the largest level 0 at least %d before and below it after",
			attrs, len(steps), compactionPassOwedNothing, before.L0())
	}
}

// While another process's step holds store.SearchIndexCompactionKey, a pass steps nothing: its
// first step finds the key held, and the pass ends there, saying so, with every level as it was.
// Once the other step's transaction ends, the next pass compacts.
func TestTheSearchIndexCompactorStepsNothingWhileAnotherProcessHoldsTheKey(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the pass's lines.
	ctx := context.Background()
	database := storetest.Open(t)
	before := spillForCompaction(t, database, 0, 9)
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { holder.Close(context.Background()) })
	other, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Exec(ctx, `select pg_advisory_xact_lock($1)`, store.SearchIndexCompactionKey); err != nil {
		t.Fatalf("hold the compactor's key as another process's step does: %v", err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	compactSearchIndexes(ctx, clock.Real(), database)
	if held := compactionLevelsOf(t, database, "search_items_bm25"); !slices.Equal(held.Levels, before.Levels) {
		t.Fatalf("with the key held the pass moved search_items_bm25 from %v to %v; want nothing compacted", before.Levels, held.Levels)
	}
	passes := compactionRecords(records, searchIndexCompactionPassLine)
	if len(passes) != 1 {
		t.Fatalf("the pass logged %d pass lines; want one", len(passes))
	}
	if attrs := recordAttrs(passes[0]); attrs["ended"].String() != compactionPassHeld || attrs["steps"].Int64() != 0 || passes[0].Level != slog.LevelInfo {
		t.Fatalf("with the key held the pass logged %v at %v; want no step, ended %q, at INFO", attrs, passes[0].Level, compactionPassHeld)
	}
	if err := other.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	compactSearchIndexes(ctx, clock.Real(), database)
	if after := compactionLevelsOf(t, database, "search_items_bm25"); after.L0() >= before.L0() {
		t.Fatalf("once the key was free the pass left search_items_bm25 at %v from %v; want level 0 brought down", after.Levels, before.Levels)
	}
	requireNothingOwed(t, database, "after the key was free")
}

// countingCompactor counts the reads and steps of the compactor it wraps.
type countingCompactor struct {
	inner        searchIndexCompactor
	reads, steps atomic.Int32
}

func (c *countingCompactor) SearchIndexLevels(ctx context.Context) ([]store.SearchIndexLevels, error) {
	c.reads.Add(1)
	return c.inner.SearchIndexLevels(ctx)
}

func (c *countingCompactor) CompactSearchIndex(ctx context.Context, index string) (store.SearchIndexCompaction, error) {
	c.steps.Add(1)
	return c.inner.CompactSearchIndex(ctx, index)
}

// The loop steps until no index owes a pass and then stops stepping, and between two polls it
// waits SearchIndexCompactionInterval on its clock: no busy loop on an idle database. On a fake
// clock, its first pass compacts the nine spilled segments and arms its wait at least an interval
// ahead; it reads nothing more until the test moves the clock there, and its next pass, on a
// database that owes nothing, reads the indexes once, steps nothing, and arms the next wait.
func TestTheSearchIndexCompactorStopsSteppingOnceNothingIsOwedAndWaitsBetweenPolls(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	spillForCompaction(t, database, 0, 9)
	counting := &countingCompactor{inner: database}
	fake := clocktest.New(time.Now())
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runSearchIndexCompactionOn(ctx, fake, counting)
	}()
	defer func() {
		stop()
		testwait.Receive(t, "the compactor to stop with its context", done)
	}()
	armed := fake.AwaitArmed(t, "the compactor's wait after its first pass", 1)
	firstReads, firstSteps := counting.reads.Load(), counting.steps.Load()
	if firstSteps == 0 {
		t.Fatal("the first pass stepped nothing over nine spilled segments")
	}
	requireNothingOwed(t, database, "after the first pass")
	if ahead := armed[0].Sub(fake.Now()); ahead < SearchIndexCompactionInterval {
		t.Fatalf("after its first pass the loop waits %s; want at least SearchIndexCompactionInterval, %s", ahead, SearchIndexCompactionInterval)
	}
	fake.Set(armed[0])
	fake.AwaitArmedWhere(t, "the compactor's wait after its second pass", func(deadlines []time.Time) bool {
		return len(deadlines) == 1 && deadlines[0].After(armed[0])
	})
	if reads, steps := counting.reads.Load(), counting.steps.Load(); reads != firstReads+1 || steps != firstSteps {
		t.Fatalf("over the wait and the second pass the loop read the indexes %d times and stepped %d times; want one read and no step",
			reads-firstReads, steps-firstSteps)
	}
}

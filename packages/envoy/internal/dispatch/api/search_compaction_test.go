package api

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// compactionWords is the vocabulary compactionMarkdown draws from: three syllables a word, so a
// document's lexemes are many and mostly distinct, as a long document's are.
var compactionWords = func() []string {
	syllables := []string{"ka", "lo", "mi", "ner", "sto", "vu", "dra", "pel", "ti", "gon", "ash", "rem", "qui", "bel", "tor", "sa"}
	var words []string
	for _, a := range syllables {
		for _, b := range syllables {
			for _, c := range syllables {
				words = append(words, a+b+c)
			}
		}
	}
	return words
}()

// compactionMarkdown is a document of 12 KB of compactionWords, the same for the same item.
func compactionMarkdown(item int) string {
	random := rand.New(rand.NewPCG(uint64(item), 7))
	var text strings.Builder
	for text.Len() < 12<<10 {
		fmt.Fprintf(&text, "\n## Section %d\n\n", random.IntN(1000))
		for range 60 {
			text.WriteString(compactionWords[random.IntN(len(compactionWords))])
			text.WriteByte(' ')
		}
	}
	return text.String()[:12<<10]
}

// compactionDocuments stores documents from to to-1 of project, each 12 KB, and drains them into
// search_items through db's worker batch. Each spill of a bm25 index's 64-page memtable leaves a
// level-0 segment, about every 22 such documents for the indexes over documents' text.
func compactionDocuments(t *testing.T, db *store.Store, project string, from, to int) {
	t.Helper()
	ctx := context.Background()
	for i := from; i < to; i++ {
		var document string
		if err := db.Pool.QueryRow(ctx, `insert into artifacts (project_key, slug, name, kind, created_by)
			values ($1, $2, $3, 'doc', '{"kind":"user","id":"alice"}') returning id::text`,
			project, fmt.Sprintf("compaction-%d-md", i), fmt.Sprintf("compaction-%d.md", i)).Scan(&document); err != nil {
			t.Fatalf("store document %d: %v", i, err)
		}
		if _, err := db.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, $2, '[]')`,
			document, compactionMarkdown(i)); err != nil {
			t.Fatalf("store document %d's version: %v", i, err)
		}
	}
	drainSearchItems(t, ctx, db)
}

// bm25IndexOf reads index's levels and segments per level on db.
func bm25IndexOf(t *testing.T, db *store.Store, index string) store.BM25Index {
	t.Helper()
	read, err := db.ReadBM25Index(context.Background(), index, bm25CompactionBounds)
	if err != nil {
		t.Fatal(err)
	}
	return read
}

// bm25PassOf is tick's pass of index.
func bm25PassOf(t *testing.T, tick bm25Tick, index string) bm25Pass {
	t.Helper()
	at := slices.IndexFunc(tick.passes, func(pass bm25Pass) bool { return pass.index == index })
	if at < 0 {
		t.Fatalf("the tick made no pass of %s: %+v", index, tick.passes)
	}
	return tick.passes[at]
}

// A larger merge cut off by its statement timeout leaves the index as it was, and the index's next
// ticks pass it over while the back-off lasts, until its level 0 is full: then a tick steps it all
// the same, since pg_textsearch merges the lowest full level first, and the level-0 merge passes
// and keeps the back-off of the larger one. The step's statement timeout is 1 ms here, short
// enough to end a merge of a few level-0 segments of 57 pages each, which takes tens of
// milliseconds; production's 2 s ends one only at production's size.
func TestALargerBM25MergePastItsTimeoutBacksOffWhileLevelZeroMergesRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const project, index = "BMBO", "search_items_bm25_document"
	w := newSearchAtCutWorld(t, project, "Compaction back-off", "The back-off of a larger merge.")
	documents := 60
	compactionDocuments(t, w.database, project, 0, documents)
	for bm25IndexOf(t, w.database, index).Levels[0] < 3 && documents < 240 {
		compactionDocuments(t, w.database, project, documents, documents+30)
		documents += 30
	}
	before := bm25IndexOf(t, w.database, index)
	if before.Levels[0] < 3 || before.LevelZeroFull() {
		t.Fatalf("fixture: %s holds %v at %d segments a level after %d documents, want level 0 holding 3 or more and not full",
			index, before.Levels.Trimmed(), before.PerLevel, documents)
	}
	clk := clocktest.New(time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC))
	c := newBM25Compaction(ctx, w.database, clk)
	c.quiet = 0
	c.steps.Statement = time.Millisecond

	cut := bm25PassOf(t, c.tick(ctx), index)
	if cut.outcome != bm25TimedOut || cut.levelZero || cut.backoff != bm25BackoffFirst {
		t.Fatalf("the cut step of %s was %+v, want a larger merge that timed out and backs off %s", index, cut, bm25BackoffFirst)
	}
	if now := bm25IndexOf(t, w.database, index); !slices.Equal(now.Levels, before.Levels) || !slices.Equal(cut.after.Levels, before.Levels) {
		t.Fatalf("the cut step left %s at %v (pass read %v), want %v as before it", index, now.Levels.Trimmed(), cut.after.Levels.Trimmed(), before.Levels.Trimmed())
	}

	c.steps = bm25CompactionBounds
	if held := bm25PassOf(t, c.tick(ctx), index); held.outcome != bm25BackingOff {
		t.Fatalf("the tick after the cut step made %+v of %s, want it backing off", held, index)
	}
	if now := bm25IndexOf(t, w.database, index); !slices.Equal(now.Levels, before.Levels) {
		t.Fatalf("a tick of %s backing off left it at %v, want %v", index, now.Levels.Trimmed(), before.Levels.Trimmed())
	}

	for !bm25IndexOf(t, w.database, index).LevelZeroFull() && documents < 600 {
		compactionDocuments(t, w.database, project, documents, documents+30)
		documents += 30
	}
	full := bm25PassOf(t, c.tick(ctx), index)
	if !full.levelZero || full.outcome != bm25Passed || full.after.Levels[0] >= full.before.Levels[0] {
		t.Fatalf("the tick of %s with level 0 full made %+v, want a level-0 merge that passed and left level 0 smaller", index, full)
	}
	if backoff, ok := c.backoff[index]; !ok || backoff.wait != bm25BackoffFirst {
		t.Errorf("the level-0 merge left %s's back-off at %+v (%t), want the larger merge's %s still running", index, backoff, ok, bm25BackoffFirst)
	}
}

// A step's back-off starts at a minute and doubles after each timeout, up to an hour, and says
// which kind of merge set it.
func TestABM25BackoffDoublesUpToAnHour(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	var backoff bm25Backoff
	var waits []time.Duration
	for i := range 8 {
		backoff = nextBM25Backoff(backoff, now, i%2 == 1)
		if !backoff.until.Equal(now.Add(backoff.wait)) || backoff.levelZero != (i%2 == 1) {
			t.Fatalf("back-off %d is %+v set at %s", i, backoff, now)
		}
		waits = append(waits, backoff.wait)
	}
	want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour}
	if !slices.Equal(waits, want) {
		t.Errorf("the back-offs were %v, want %v", waits, want)
	}
}

// documentsUntil stores documents of project from from on, 30 at a time, until done reads true of
// index's levels on db or most documents are stored, and answers how many are stored.
func documentsUntil(t *testing.T, db *store.Store, project, index string, from, most int, done func(store.BM25Index) bool) int {
	t.Helper()
	for from < most && !done(bm25IndexOf(t, db, index)) {
		compactionDocuments(t, db, project, from, from+30)
		from += 30
	}
	return from
}

// indexOID is index's oid, which a rebuild replaces.
func indexOID(t *testing.T, db *store.Store, index string) uint32 {
	t.Helper()
	var oid uint32
	if err := db.Pool.QueryRow(context.Background(), `select $1::regclass::oid`, index).Scan(&oid); err != nil {
		t.Fatal(err)
	}
	return oid
}

// compactionAndValidity is index's compaction storage parameter and whether it is valid.
func compactionAndValidity(t *testing.T, db *store.Store, index string) (string, bool) {
	t.Helper()
	var compaction string
	var valid bool
	if err := db.Pool.QueryRow(context.Background(), `select coalesce((select option_value from pg_options_to_table(c.reloptions) where option_name = 'compaction'), ''),
			i.indisvalid
		from pg_class c join pg_index i on i.indexrelid = c.oid where c.relname = $1`, index).Scan(&compaction, &valid); err != nil {
		t.Fatal(err)
	}
	return compaction, valid
}

// The segments a build leaves at level 0 are no debt: a rebuild under a maintenance_work_mem of
// 1 MB leaves many, about a segment for each megabyte of the index, and the tick over the two
// rebuilt text indexes reads each owing less than the threshold and starts no rebuild, each
// level-0 step cut off by a 1 ms statement timeout as a merge of such segments is at production's
// size, so each index backs off. The fixture holds at least segments_per_level - 1 +
// bm25RebuildDebt segments at level 0, so counting them against segments_per_level alone would
// rebuild the index.
func TestARebuiltIndexWithManyLargeLevelZeroSegmentsOwesNoRebuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const project, index = "BMLZ", "search_items_bm25_document"
	rebuiltIndexes := []string{index, "search_items_bm25"}
	w := newSearchAtCutWorld(t, project, "Compaction build segments", "A rebuild's own segments.")
	compactionDocuments(t, w.database, project, 0, 1400)
	conn, err := pgx.ConnectConfig(ctx, w.database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, `set maintenance_work_mem = '1MB'`); err != nil {
		t.Fatal(err)
	}
	for _, rebuilt := range rebuiltIndexes {
		if _, err := conn.Exec(ctx, "reindex index concurrently "+rebuilt); err != nil {
			t.Fatalf("rebuild %s at 1 MB: %v", rebuilt, err)
		}
	}
	rebuilt := bm25IndexOf(t, w.database, index)
	const buildMemory = 1 << 20
	if int(rebuilt.Levels[0]) < rebuilt.PerLevel-1+bm25RebuildDebt || rebuilt.Levels.Segments() != int(rebuilt.Levels[0]) {
		t.Fatalf("fixture: the rebuild left %s at %v, %d bytes; want every segment at level 0 and at least %d of them",
			index, rebuilt.Levels.Trimmed(), rebuilt.Size, rebuilt.PerLevel-1+bm25RebuildDebt)
	}
	c := newBM25Compaction(ctx, w.database, clocktest.New(time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)))
	c.quiet = 0
	c.buildMemory = buildMemory
	c.steps.Statement = time.Millisecond
	tick := c.tick(ctx)
	c.rebuilding.Wait()
	for _, name := range rebuiltIndexes {
		pass := bm25PassOf(t, tick, name)
		if _, backingOff := c.backoff[name]; !backingOff || pass.after.Debt(buildMemory) >= bm25RebuildDebt {
			t.Errorf("the tick over the rebuilt %s (%v, %d bytes, %d build segments) made %s, back-off %t, and read debt %d; want a timed-out step and debt under %d",
				name, pass.after.Levels.Trimmed(), pass.after.Size, pass.after.BuildSegments(buildMemory), pass.outcome, backingOff, pass.after.Debt(buildMemory), bm25RebuildDebt)
		}
	}
	if tick.rebuild != "" {
		t.Errorf("the tick over the rebuilt text indexes started a rebuild of %s; want none", tick.rebuild)
	}
}

// An index whose merges all pass owes no rebuild: from a fresh rebuild, rounds of writes that fill
// level 0, each followed by a tick at production's bounds that merges it, keep every index's debt
// under the threshold, though the index comes to hold bm25RebuildDebt segments more than a fresh
// build, which a debt of every segment past a fresh build's would rebuild. A tick a round leaves
// each level-0 merge's segment at level 1, as merges that pass leave them.
func TestAnIndexWhoseMergesPassOwesNoRebuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const project, index = "BMOK", "search_items_bm25_document"
	w := newSearchAtCutWorld(t, project, "Compaction healthy", "An index whose merges pass.")
	compactionDocuments(t, w.database, project, 0, 30)
	if err := w.database.RebuildSearchIndex(ctx, index, bm25CompactionBounds, 0); err != nil {
		t.Fatalf("rebuild %s: %v", index, err)
	}
	fresh := bm25IndexOf(t, w.database, index)
	c := newBM25Compaction(ctx, w.database, clocktest.New(time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)))
	c.quiet = 0
	documents, most := 30, 0
	full := func(read store.BM25Index) bool { return read.LevelZeroFull() }
	for round := 0; round < 12 && most < bm25RebuildDebt; round++ {
		documents = documentsUntil(t, w.database, project, index, documents, documents+600, full)
		tick := c.tick(ctx)
		if tick.rebuild != "" {
			t.Fatalf("a tick after %d documents started a rebuild of %s: %+v", documents, tick.rebuild, tick.passes)
		}
		for _, pass := range tick.passes {
			if pass.outcome == bm25TimedOut || pass.after.Debt(c.buildMemory) >= bm25RebuildDebt {
				t.Fatalf("after %d documents %s read %+v, debt %d; want every merge passing and debt under %d",
					documents, pass.index, pass, pass.after.Debt(c.buildMemory), bm25RebuildDebt)
			}
		}
		pass := bm25PassOf(t, tick, index)
		most = max(most, pass.after.Levels.Segments()-pass.after.BuildSegments(c.buildMemory))
	}
	if most < bm25RebuildDebt {
		t.Fatalf("fixture: %s came to hold %d segments past the %d of a fresh build (%v at the rebuild) after %d documents, want at least %d, so the test decided nothing",
			index, most, fresh.BuildSegments(c.buildMemory), fresh.Levels.Trimmed(), documents, bm25RebuildDebt)
	}
}

// A burst that outruns the ticks owes no rebuild while its merges pass: writes with no tick between
// them leave level 0 holding 2*segments_per_level + bm25RebuildDebt segments, so the tick's
// level-0 merge, which passes, leaves a debt past the threshold, and the tick starts no rebuild,
// since no step of the index timed out.
func TestABurstWhoseLevelZeroMergesPassStartsNoRebuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const project, index = "BMBU", "search_items_bm25_document"
	w := newSearchAtCutWorld(t, project, "Compaction burst", "A burst that outruns the ticks.")
	burst := func(read store.BM25Index) bool {
		return len(read.Levels) > 0 && int(read.Levels[0]) >= 2*read.PerLevel+bm25RebuildDebt
	}
	documents := documentsUntil(t, w.database, project, index, 0, 1200, burst)
	c := newBM25Compaction(ctx, w.database, clocktest.New(time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)))
	c.quiet = 0
	tick := c.tick(ctx)
	c.rebuilding.Wait()
	pass := bm25PassOf(t, tick, index)
	if pass.outcome != bm25Passed || !pass.levelZero || pass.after.Debt(c.buildMemory) < bm25RebuildDebt {
		t.Fatalf("fixture: after %d documents the tick's step of %s was %+v, debt %d; want a level-0 merge that passed and left a debt of at least %d",
			documents, index, pass, pass.after.Debt(c.buildMemory), bm25RebuildDebt)
	}
	if tick.rebuild != "" {
		t.Errorf("the tick after a burst whose merges pass started a rebuild of %s; %s held %v after its level-0 merge, debt %d",
			tick.rebuild, index, pass.after.Levels.Trimmed(), pass.after.Debt(c.buildMemory))
	}
}

// A level 0 whose merge keeps timing out backs off every step of its index, and its segments pile
// up as debt until the tick starts one concurrent rebuild, which leaves the index valid, compact
// and still manual under a new index of the same name, and records it. While that record is less
// than bm25RebuildInterval old, a loop that starts afresh, as a restarted process does, rebuilds
// the index no more, though its debt passes bm25RebuildDebt again: an hour after, and seven hours
// after, past bm25RebuildUrgentInterval, since the debt stays under bm25RebuildUrgentDebt. Once
// the record is older than bm25RebuildInterval, it does. The other text index's debt is kept out
// of the later rounds by a record of its own.
func TestALevelZeroWhoseMergeKeepsTimingOutStartsARebuildAtMostOnceAnInterval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const project = "BMRB"
	w := newSearchAtCutWorld(t, project, "Compaction rebuild", "The rebuild of an index in debt.")
	db := w.database
	owing := func(index store.BM25Index) bool { return index.Debt(store.SearchIndexBuildMemory) >= bm25RebuildDebt }
	documents := documentsUntil(t, db, project, "search_items_bm25_document", 0, 900, owing)
	start := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	c := newBM25Compaction(ctx, db, clocktest.New(start))
	c.quiet = 0
	c.steps.Statement = time.Millisecond
	tick := c.tick(ctx)
	rebuilt := tick.rebuild
	if rebuilt != "search_items_bm25" && rebuilt != "search_items_bm25_document" {
		t.Fatalf("a tick over level 0 in debt started a rebuild of %q after %d documents, want a text index; passes %+v", rebuilt, documents, tick.passes)
	}
	before := bm25PassOf(t, tick, rebuilt)
	if !before.levelZero || before.outcome != bm25TimedOut || before.backoff != bm25BackoffFirst || !c.backoff[rebuilt].levelZero {
		t.Fatalf("the step of %s was %+v, back-off %+v; want a level-0 merge that timed out and backs off as a level-0 merge", rebuilt, before, c.backoff[rebuilt])
	}
	built := indexOID(t, db, rebuilt)
	c.rebuilding.Wait()
	after := bm25IndexOf(t, db, rebuilt)
	if after.Debt(c.buildMemory) != 0 || after.Levels.Segments() >= before.after.Levels.Segments() {
		t.Errorf("the rebuilt %s holds %v, want no debt and fewer segments than %v", rebuilt, after.Levels.Trimmed(), before.after.Levels.Trimmed())
	}
	if indexOID(t, db, rebuilt) == built {
		t.Errorf("%s is the index built before the tick, so no rebuild replaced it", rebuilt)
	}
	if compaction, valid := compactionAndValidity(t, db, rebuilt); compaction != "manual" || !valid {
		t.Errorf("the rebuilt %s has compaction %q and valid %t, want manual and valid", rebuilt, compaction, valid)
	}
	if held := bm25PassOf(t, c.tick(ctx), rebuilt); held.outcome != bm25BackingOff {
		t.Errorf("the tick after the timed-out level-0 merge made %+v of %s, want every step backing off", held, rebuilt)
	}

	other := "search_items_bm25"
	if rebuilt == other {
		other = "search_items_bm25_document"
	}
	if _, err := db.Pool.Exec(ctx, `insert into search_index_rebuilds (index_name, rebuilt_at) values ($1, now())
		on conflict (index_name) do update set rebuilt_at = excluded.rebuilt_at`, other); err != nil {
		t.Fatal(err)
	}
	documentsUntil(t, db, project, rebuilt, documents, documents+900, owing)
	again := newBM25Compaction(ctx, db, clocktest.New(start.Add(time.Hour)))
	again.quiet = 0
	again.steps.Statement = time.Millisecond
	if second := again.tick(ctx); second.rebuild != "" {
		t.Fatalf("a fresh loop rebuilt %s within %s of %s's rebuild, its debt %d", second.rebuild, bm25RebuildInterval, rebuilt,
			bm25PassOf(t, second, rebuilt).after.Debt(again.buildMemory))
	}
	recorded := func(ago string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, `update search_index_rebuilds set rebuilt_at = now() - $2::interval where index_name = $1`, rebuilt, ago); err != nil {
			t.Fatal(err)
		}
	}
	recorded("7 hours")
	mid := newBM25Compaction(ctx, db, clocktest.New(start.Add(7*time.Hour)))
	mid.quiet = 0
	mid.steps.Statement = time.Millisecond
	if second := mid.tick(ctx); second.rebuild != "" {
		t.Fatalf("a loop seven hours after %s's rebuild, its debt %d under %d, rebuilt %s within %s", rebuilt,
			bm25PassOf(t, second, rebuilt).after.Debt(mid.buildMemory), bm25RebuildUrgentDebt, second.rebuild, bm25RebuildInterval)
	}
	recorded("25 hours")
	later := newBM25Compaction(ctx, db, clocktest.New(start.Add(25*time.Hour)))
	later.quiet = 0
	later.steps.Statement = time.Millisecond
	if third := later.tick(ctx); third.rebuild != rebuilt {
		t.Fatalf("a loop past %s of %s's rebuild started a rebuild of %q, want %s again", bm25RebuildInterval, rebuilt, third.rebuild, rebuilt)
	}
	later.rebuilding.Wait()
}

// An index whose merges time out and whose debt reaches bm25RebuildUrgentDebt is rebuilt once
// bm25RebuildUrgentInterval has passed since its last rebuild, though bm25RebuildInterval has not:
// with both text indexes recorded rebuilt an hour ago a tick starts no rebuild, and with them
// recorded seven hours ago it rebuilds one.
func TestADebtOfFortyEightRebuildsAnIndexSixHoursAfterItsLastRebuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const project = "BMUR"
	w := newSearchAtCutWorld(t, project, "Compaction urgent rebuild", "A debt of forty-eight.")
	db := w.database
	urgent := func(index store.BM25Index) bool {
		return index.Debt(store.SearchIndexBuildMemory) >= bm25RebuildUrgentDebt
	}
	documents := documentsUntil(t, db, project, "search_items_bm25_document", 0, 2400, urgent)
	record := func(ago string) {
		t.Helper()
		for _, index := range []string{"search_items_bm25", "search_items_bm25_document"} {
			if _, err := db.Pool.Exec(ctx, `insert into search_index_rebuilds (index_name, rebuilt_at) values ($1, now() - $2::interval)
				on conflict (index_name) do update set rebuilt_at = excluded.rebuilt_at`, index, ago); err != nil {
				t.Fatal(err)
			}
		}
	}
	tick := func(at time.Duration) bm25Tick {
		t.Helper()
		c := newBM25Compaction(ctx, db, clocktest.New(time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC).Add(at)))
		c.quiet = 0
		c.steps.Statement = time.Millisecond
		got := c.tick(ctx)
		c.rebuilding.Wait()
		return got
	}
	record("1 hour")
	if early := tick(time.Hour); early.rebuild != "" {
		t.Fatalf("a tick an hour after the last rebuilds rebuilt %s after %d documents; want none within %s", early.rebuild, documents, bm25RebuildUrgentInterval)
	}
	record("7 hours")
	late := tick(7 * time.Hour)
	if late.rebuild != "search_items_bm25" && late.rebuild != "search_items_bm25_document" {
		t.Fatalf("a tick seven hours after the last rebuilds, after %d documents, started a rebuild of %q; want a text index; passes %+v", documents, late.rebuild, late.passes)
	}
	if owed := bm25PassOf(t, late, late.rebuild).after.Debt(store.SearchIndexBuildMemory); owed < bm25RebuildUrgentDebt {
		t.Errorf("the rebuilt %s owed %d, want at least %d", late.rebuild, owed, bm25RebuildUrgentDebt)
	}
}

// A step whose session is younger than the quiet period merges nothing and leaves the index's
// back-off alone, and its tick starts no rebuild: with level 0 full, a tick under a quiet period no
// test session reaches leaves the levels as they were, and the tick with no quiet period merges
// level 0.
func TestNoBM25StepRunsOnASessionYoungerThanTheQuietPeriod(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const project, index = "BMQP", "search_items_bm25_document"
	w := newSearchAtCutWorld(t, project, "Compaction quiet period", "No merge on a new session.")
	compactionDocuments(t, w.database, project, 0, 260)
	before := bm25IndexOf(t, w.database, index)
	if !before.LevelZeroFull() {
		t.Fatalf("fixture: %s holds %v, want level 0 full", index, before.Levels.Trimmed())
	}
	c := newBM25Compaction(ctx, w.database, clocktest.New(time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)))
	c.quiet = 1000 * time.Hour
	quiet := c.tick(ctx)
	if pass := bm25PassOf(t, quiet, index); pass.outcome != bm25Quiet || quiet.rebuild != "" || len(c.backoff) != 0 {
		t.Fatalf("a tick under a quiet period of %s made %+v, back-offs %v, and started a rebuild of %q; want no step, no back-off and no rebuild",
			c.quiet, pass, c.backoff, quiet.rebuild)
	}
	if read := bm25IndexOf(t, w.database, index); !slices.Equal(read.Levels, before.Levels) {
		t.Fatalf("%s holds %v after the quiet tick, was %v: a step ran on a young session", index, read.Levels.Trimmed(), before.Levels.Trimmed())
	}
	c.quiet = 0
	if pass := bm25PassOf(t, c.tick(ctx), index); pass.outcome != bm25Passed || !pass.levelZero {
		t.Errorf("the tick with no quiet period made %+v of %s, want a level-0 merge that passed", pass, index)
	}
}

// The shared pool closes a connection only once it has lived longer than bm25CompactionQuiet, and
// keeps an idle one longer than the wait between two ticks, so a connection the ticks reuse comes
// out of the quiet period and steps run on it until it is rotated. A pool that closed connections
// within the quiet period would keep every step's session young, and the loop would never merge.
func TestPoolRotationLeavesTimeForBM25StepsAfterTheQuietPeriod(t *testing.T) {
	t.Parallel()
	config, err := store.PoolConfig("postgres://dispatch@127.0.0.1:5432/dispatch")
	if err != nil {
		t.Fatal(err)
	}
	if config.MaxConnLifetime <= bm25CompactionQuiet || config.MaxConnIdleTime <= bm25CompactionInterval {
		t.Errorf("the shared pool closes a connection after %s of life or %s idle; want longer than the %s quiet period and the %s between ticks",
			config.MaxConnLifetime, config.MaxConnIdleTime, bm25CompactionQuiet, bm25CompactionInterval)
	}
}

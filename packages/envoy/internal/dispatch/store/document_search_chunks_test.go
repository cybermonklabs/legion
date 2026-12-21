package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func buildAllOwedDocumentSearch(t *testing.T, ctx context.Context, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, `update document_search_owed set next_attempt_at = clock_timestamp()`); err != nil {
		t.Fatalf("make every owed document due: %v", err)
	}
	for range 10000 {
		build, err := store.BuildOwedDocumentSearch(ctx)
		if err != nil {
			t.Fatalf("build the owed document search: %v", err)
		}
		if !build.Claimed {
			return
		}
	}
	t.Fatal("the owed document search builds never ended")
}

func stepDocumentSearchChunksUntil(t *testing.T, ctx context.Context, store *Store, earlier func(context.Context, Queryer) (bool, error),
	what string, done func(DocumentSearchChunksStep) bool) {
	t.Helper()
	for range 1000 {
		step, err := store.StepDocumentSearchChunks(ctx, earlier)
		if err != nil {
			t.Fatalf("step the document search passes to %s: %v", what, err)
		}
		if done(step) {
			return
		}
	}
	t.Fatalf("the document search passes never reached %s", what)
}

func cutDocumentSearchOver(t *testing.T, ctx context.Context, store *Store) {
	t.Helper()
	stepDocumentSearchChunksUntil(t, ctx, store, noEarlierBuild, "the cutover", func(step DocumentSearchChunksStep) bool { return step.Cut })
}

func specDocument(t *testing.T, ctx context.Context, store *Store, key string) string {
	t.Helper()
	var id string
	if err := store.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, key).Scan(&id); err != nil {
		t.Fatalf("read the spec document of %s: %v", key, err)
	}
	return id
}

// documentSearchStateShape reads whether the document's state is at its newest version, its digests
// are its plan's, its chunks are exactly its non-empty buckets, their lexemes are exactly the
// version's, and no build or owed row is left.
func documentSearchStateShape(t *testing.T, ctx context.Context, store *Store, document string) [5]bool {
	t.Helper()
	var shape [5]bool
	if err := store.Pool.QueryRow(ctx, `
		select s.number = (select max(number) from artifact_versions where artifact_id = s.artifact_id and markdown is not null),
			s.digests = (select p.plan_digests from document_search_plan(s.artifact_id, s.number, $2::integer) p),
			(select count(*) from document_search_chunks c where c.artifact_id = s.artifact_id)
				= (select count(*) from unnest(s.digests) d where d is not null),
			(select array_agg(l order by l collate "C") from document_search_chunks c cross join unnest(tsvector_to_array(c.lexemes)) l
				where c.artifact_id = s.artifact_id and c.buckets = s.buckets and c.digest = s.digests[c.bucket + 1])
				is not distinct from (select array_agg(l order by l collate "C") from artifact_versions v
				cross join unnest(tsvector_to_array(v.search)) l where v.artifact_id = s.artifact_id and v.number = s.number),
			(select count(*) from document_search_builds where artifact_id = s.artifact_id)
				+ (select count(*) from document_search_owed where artifact_id = s.artifact_id) = 0
		from document_search_state s where s.artifact_id = $1::uuid`, document, DocumentSearchLexemeBudget,
	).Scan(&shape[0], &shape[1], &shape[2], &shape[3], &shape[4]); err != nil {
		t.Fatalf("read the search state of %s: %v", document, err)
	}
	return shape
}

func stateNumber(t *testing.T, ctx context.Context, store *Store, document string) int {
	t.Helper()
	var number int
	if err := store.Pool.QueryRow(ctx, `select coalesce((select number from document_search_state where artifact_id = $1::uuid), 0)`,
		document).Scan(&number); err != nil {
		t.Fatalf("read the state number of %s: %v", document, err)
	}
	return number
}

// stallDocumentSearch makes each write of event on table for document sleep seconds first.
func stallDocumentSearch(t *testing.T, ctx context.Context, store *Store, table, event, document string, seconds int) func() {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, fmt.Sprintf(`create or replace function document_search_test_stall() returns trigger
		language plpgsql as $$ begin perform pg_sleep(%d); return new; end $$`, seconds)); err != nil {
		t.Fatalf("create the stall: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `create trigger document_search_test_stall before `+event+` on `+table+` for each row
		when (new.artifact_id = '`+document+`'::uuid) execute function document_search_test_stall()`); err != nil {
		t.Fatalf("install the stall on %s: %v", table, err)
	}
	return func() {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, `drop trigger document_search_test_stall on `+table); err != nil {
			t.Fatalf("drop the stall on %s: %v", table, err)
		}
	}
}

// A build that dies inside a chunk pass or inside its swap (a stall past the 5 s
// transaction_timeout) rolls back whole: the pass leaves no chunk of its buckets, the swap the
// previous state. Any later unit resumes, and the document ends at its plan with no chunk left over.
func TestADocumentSearchBuildKilledMidPassOrMidSwapResumesToItsPlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	key := seedSpecIssue(t, ctx, store, 1, "Plan", wideSpec("Plan", 3000))
	document := specDocument(t, ctx, store, key)
	buildAllOwedDocumentSearch(t, ctx, store)
	cutDocumentSearchOver(t, ctx, store)
	saveSpecVersion(t, ctx, store, key, wideSpec("Revised", 6000))
	if build, err := store.BuildOwedDocumentSearch(ctx); err != nil || !build.Planned || build.Swapped {
		t.Fatalf("the first unit of a 6,000-word version answered %+v, %v; want its plan alone", build, err)
	}
	var before int
	if err := store.Pool.QueryRow(ctx, `select count(*) from document_search_chunks where artifact_id = $1::uuid`, document).Scan(&before); err != nil {
		t.Fatal(err)
	}
	unstall := stallDocumentSearch(t, ctx, store, "document_search_chunks", "insert", document, 6)
	if build, err := store.BuildOwedDocumentSearch(ctx); err == nil {
		t.Fatalf("a chunk pass stalled past the transaction's 5 s answered %+v; want it ended by its transaction_timeout", build)
	}
	unstall()
	var after int
	if err := store.Pool.QueryRow(ctx, `select count(*) from document_search_chunks where artifact_id = $1::uuid`, document).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("the killed pass left %d chunks where %d stood; want none of its buckets", after, before)
	}
	unstall = stallDocumentSearch(t, ctx, store, "document_search_state", "update", document, 6)
	if _, err := store.Pool.Exec(ctx, `update document_search_owed set next_attempt_at = clock_timestamp()`); err != nil {
		t.Fatal(err)
	}
	var swapErr error
	for range 100 {
		build, err := store.BuildOwedDocumentSearch(ctx)
		if err != nil {
			swapErr = err
			break
		}
		if !build.Claimed {
			break
		}
	}
	unstall()
	if swapErr == nil || stateNumber(t, ctx, store, document) != 1 {
		t.Fatalf("a swap stalled past 5 s answered %v with the state at %d; want it ended and the state at 1", swapErr, stateNumber(t, ctx, store, document))
	}
	buildAllOwedDocumentSearch(t, ctx, store)
	if shape := documentSearchStateShape(t, ctx, store, document); shape != [5]bool{true, true, true, true, true} {
		t.Fatalf("after the resumed build the state is [latest plan no-orphan union nothing-left] = %v; want all true", shape)
	}
}

// Before the cutover a version insert writes document_search at once, which a build that reads it
// alone finds; the cutover waits while a process of such a build is in the fleet, and after it a
// version writes its owed row alone.
func TestBeforeTheCutoverAVersionWritesDocumentSearchAndTheCutoverWaitsForAnEarlierBuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	key := seedSpecIssue(t, ctx, store, 1, "Plan", "The zebrafish migrates north.")
	document := specDocument(t, ctx, store, key)
	legacyFinds := func(word string) bool {
		t.Helper()
		var found bool
		if err := store.Pool.QueryRow(ctx, `select exists (select from document_search where artifact_id = $1::uuid
			and search @@ plainto_tsquery('english', $2))`, document, word).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	if !legacyFinds("zebrafish") {
		t.Fatal("a version before the cutover is not in document_search; want the earlier build to find it at once")
	}
	for range 20 {
		if step, err := store.StepDocumentSearchChunks(ctx, anEarlierBuild); err != nil || step.Cut {
			t.Fatalf("a step beside an earlier build answered %+v, %v; want no cutover", step, err)
		}
	}
	saveSpecVersion(t, ctx, store, key, "The axolotl stays in the lake.")
	if !legacyFinds("axolotl") {
		t.Fatal("a second version before the cutover is not in document_search")
	}
	cutDocumentSearchOver(t, ctx, store)
	saveSpecVersion(t, ctx, store, key, "The okapi hides in the forest.")
	if legacyFinds("okapi") {
		t.Fatal("a version after the cutover wrote document_search; want its owed row alone")
	}
	var owed int
	if err := store.Pool.QueryRow(ctx, `select number from document_search_owed where artifact_id = $1::uuid`, document).Scan(&owed); err != nil || owed != 3 {
		t.Fatalf("the owed row after the cutover names %d (%v); want version 3", owed, err)
	}
}

// A claim keeps the document from every other build loop for its window: a second loop that runs
// while the first builds the document claims nothing, and opens no transaction for it.
func TestAClaimKeepsASecondBuildLoopFromTheDocumentTheFirstBuilds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	key := seedSpecIssue(t, ctx, store, 1, "Plan", "The zebrafish migrates north.")
	document := specDocument(t, ctx, store, key)
	buildAllOwedDocumentSearch(t, ctx, store)
	cutDocumentSearchOver(t, ctx, store)
	saveSpecVersion(t, ctx, store, key, "The axolotl stays in the lake.")
	unstall := stallDocumentSearch(t, ctx, store, "document_search_builds", "insert", document, 2)
	defer unstall()
	first := make(chan DocumentSearchBuild, 1)
	go func() {
		build, err := store.BuildOwedDocumentSearch(ctx)
		if err != nil {
			t.Errorf("the first loop's unit: %v", err)
		}
		first <- build
	}()
	testwait.Until(t, "the first loop's unit inside its plan", func() (bool, bool) {
		var planning bool
		err := store.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity where datname = current_database()
			and wait_event = 'PgSleep' and query ilike '%document_search_builds%')`).Scan(&planning)
		return planning, err == nil && planning
	})
	second, err := store.BuildOwedDocumentSearch(ctx)
	if err != nil || second.Claimed {
		t.Fatalf("a second loop beside the first's unit answered %+v, %v; want nothing claimed", second, err)
	}
	if build := <-first; !build.Swapped {
		t.Fatalf("the first loop's unit answered %+v; want the document swapped", build)
	}
}

// Each transaction of a build, the version insert after the cutover and a fill batch, counting every
// buffer it touches as a cold read at coldReadMS, stays under the 5 s rule, on a version of 15,000
// lexemes, the largest spec's size.
func TestEachDocumentSearchTransactionStaysUnderTheColdBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	check := func(what string, touched int64) {
		t.Helper()
		if bound := float64(touched) * coldReadMS; bound >= 5000 {
			t.Errorf("%s touched %d buffers, %.0f ms at %.3f ms a cold read; want under 5,000 ms", what, touched, bound, coldReadMS)
		} else {
			t.Logf("%s touched %d buffers, at most %.0f ms cold", what, touched, bound)
		}
	}
	var small []string
	var bytes int64
	for i := range 30 {
		key := seedSpecIssue(t, ctx, store, i+2, fmt.Sprintf("Note %d", i), wideSpec(fmt.Sprintf("Note %d", i), 60))
		document := specDocument(t, ctx, store, key)
		var size int64
		if err := store.Pool.QueryRow(ctx, `select pg_column_size(search) from document_search where artifact_id = $1::uuid`, document).Scan(&size); err != nil {
			t.Fatal(err)
		}
		if bytes+size <= documentSearchFillBytes {
			small, bytes = append(small, document), bytes+size
		}
	}
	if len(small) < 2 {
		t.Fatalf("the fill batch packs %d documents; want a batch of several", len(small))
	}
	check(fmt.Sprintf("a fill batch of %d documents (%d stored bytes)", len(small), bytes),
		statementBuffers(t, ctx, store, documentSearchFillWrite, small, DocumentSearchLexemeBudget))
	key := seedSpecIssue(t, ctx, store, 1, "Plan", "Plan.")
	document := specDocument(t, ctx, store, key)
	buildAllOwedDocumentSearch(t, ctx, store)
	cutDocumentSearchOver(t, ctx, store)
	check("the version insert of 15,000 words", statementBuffers(t, ctx, store, `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1::uuid, 2, $2, '[]')`, document, wideSpec("Plan", 15000)))
	check("the plan", statementBuffers(t, ctx, store, documentSearchPlan, document, DocumentSearchLexemeBudget))
	for pass := 1; ; pass++ {
		var remaining int
		if err := store.Pool.QueryRow(ctx, `select remaining_buckets from document_search_builds b,
			lateral (select count(*)::integer as remaining_buckets from generate_series(0, b.buckets - 1) g
				where b.sizes[g + 1] > 0 and not exists (select from document_search_chunks c where c.artifact_id = b.artifact_id
					and c.buckets = b.buckets and c.bucket = g and c.digest = b.digests[g + 1])) r
			where b.artifact_id = $1::uuid`, document).Scan(&remaining); err != nil {
			t.Fatal(err)
		}
		if remaining == 0 {
			break
		}
		check(fmt.Sprintf("chunk pass %d", pass), statementBuffers(t, ctx, store,
			`select * from document_search_chunk_pass($1::uuid, $2::integer)`, document, DocumentSearchLexemeBudget))
	}
	check("the swap", statementBuffers(t, ctx, store, `select * from document_search_swap($1::uuid)`, document))
	if shape := documentSearchStateShape(t, ctx, store, document); shape != [5]bool{true, true, true, true, true} {
		t.Fatalf("after the measured build the state is %v; want all true", shape)
	}
}

func stepDocumentSearchRebuildUntil(t *testing.T, ctx context.Context, store *Store, what string, done func(DocumentSearchRebuildStep) bool) {
	t.Helper()
	for range 1000 {
		step, err := store.StepDocumentSearchRebuild(ctx)
		if err != nil {
			t.Fatalf("step the rebuild to %s: %v", what, err)
		}
		if done(step) {
			return
		}
	}
	t.Fatalf("the rebuild never reached %s", what)
}

// document-search-rebuild past the cutover: a batch that dies resumes at its committed cursor; a
// save during the fill and one during the concurrent index build are in the rebuilt table; the
// swap, refused at once by a held reader, then swaps, and every document's document_search row is
// its newest version.
func TestTheDocumentSearchRebuildResumesKeepsEverySaveAndAHeldReaderRefusesItsSwap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	var keys, documents []string
	for i := range 6 {
		key := seedSpecIssue(t, ctx, store, i+1, fmt.Sprintf("Note %d", i), fmt.Sprintf("Note %d says hello.", i))
		keys, documents = append(keys, key), append(documents, specDocument(t, ctx, store, key))
	}
	buildAllOwedDocumentSearch(t, ctx, store)
	cutDocumentSearchOver(t, ctx, store)
	saveSpecVersion(t, ctx, store, keys[0], "The zebrafish migrates north.")
	buildAllOwedDocumentSearch(t, ctx, store)
	stepDocumentSearchRebuildUntil(t, ctx, store, "its start", func(step DocumentSearchRebuildStep) bool { return step.Started })
	cursor := func() string {
		t.Helper()
		var c *string
		if err := store.Pool.QueryRow(ctx, `select rebuild_cursor::text from document_search_cutover`).Scan(&c); err != nil {
			t.Fatal(err)
		}
		if c == nil {
			return ""
		}
		return *c
	}
	// The batch waits for every transaction older than the start, in any database of the server, so
	// the stalled step is a batch only once they have ended.
	testwait.Until(t, "every transaction older than the rebuild's start to end", func() (bool, bool) {
		var past bool
		err := store.Pool.QueryRow(ctx, `select pg_snapshot_xmin(pg_current_snapshot()) > rebuild_xid from document_search_cutover`).Scan(&past)
		return past, err == nil && past
	})
	unstall := stallDocumentSearch(t, ctx, store, "document_search_rebuild", "insert", documents[0], 6)
	before := cursor()
	if step, err := store.StepDocumentSearchRebuild(ctx); err == nil {
		t.Fatalf("a rebuild batch stalled past 5 s answered %+v; want it ended", step)
	}
	unstall()
	if got := cursor(); got != before {
		t.Fatalf("the killed batch moved the cursor from %q to %q; want it where it was", before, got)
	}
	saveSpecVersion(t, ctx, store, keys[1], "The okapi hides in the forest.")
	var rebuilt int
	if err := store.Pool.QueryRow(ctx, `select coalesce((select number from document_search_rebuild where artifact_id = $1::uuid), 0)`, documents[1]).Scan(&rebuilt); err != nil || rebuilt != 2 {
		t.Fatalf("a save during the rebuild's fill left its rebuilt row at version %d (%v); want 2, written by the save", rebuilt, err)
	}
	buildAllOwedDocumentSearch(t, ctx, store)
	stepDocumentSearchRebuildUntil(t, ctx, store, "the fill's end", func(DocumentSearchRebuildStep) bool {
		var filled bool
		if err := store.Pool.QueryRow(ctx, `select rebuild_filled_at is not null from document_search_cutover`).Scan(&filled); err != nil {
			t.Fatal(err)
		}
		return filled
	})
	writer, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// A failure before the commit gives the connection back, which the pool's close at cleanup waits for.
	defer func() { _ = writer.Rollback(ctx) }()
	if _, err := writer.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1::uuid, 2, 'The pangolin rolls downhill.', '[]')`, documents[2]); err != nil {
		t.Fatalf("save during the index build: %v", err)
	}
	indexed := make(chan error, 1)
	go func() {
		step, err := store.StepDocumentSearchRebuild(ctx)
		if err == nil && !step.Indexed {
			err = fmt.Errorf("the step answered %+v", step)
		}
		indexed <- err
	}()
	testwait.Until(t, "the rebuilt table's index build waiting for the writer", func() (bool, bool) {
		var waiting bool
		err := store.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity where datname = current_database()
			and query ilike 'create index concurrently if not exists document_search_rebuild%' and `+lockwaittest.Waiting+`)`).Scan(&waiting)
		return waiting, err == nil && waiting
	})
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-indexed; err != nil {
		t.Fatalf("the index build: %v", err)
	}
	buildAllOwedDocumentSearch(t, ctx, store)
	reader, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Rollback(ctx) }()
	if _, err := reader.Exec(ctx, `select count(*) from document_search`); err != nil {
		t.Fatal(err)
	}
	if step, err := store.StepDocumentSearchRebuild(ctx); !errors.Is(err, ErrDocumentSearchBusy) {
		t.Fatalf("the swap beside a held reader answered %+v, %v; want ErrDocumentSearchBusy at its 1 ms lock_timeout", step, err)
	}
	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	stepDocumentSearchRebuildUntil(t, ctx, store, "the swap", func(step DocumentSearchRebuildStep) bool { return step.Swapped })
	t.Logf("the swap took %s", time.Since(started))
	stepDocumentSearchRebuildUntil(t, ctx, store, "its end", func(step DocumentSearchRebuildStep) bool { return step.Done })
	var behind []string
	if err := store.Pool.QueryRow(ctx, `select coalesce(array_agg(a.id::text), '{}') from artifacts a
		where exists (select from artifact_versions v where v.artifact_id = a.id and v.markdown is not null)
			and not exists (select from document_search d where d.artifact_id = a.id and d.number =
				(select max(v.number) from artifact_versions v where v.artifact_id = a.id and v.markdown is not null))`).Scan(&behind); err != nil {
		t.Fatal(err)
	}
	if len(behind) > 0 {
		t.Fatalf("after the rebuild document_search is behind the newest version of %v; want every document at its newest", behind)
	}
	var cut, refused, retired bool
	if err := store.Pool.QueryRow(ctx, `select cut_at is not null, cut_refused_at is not null, to_regclass('document_search_retired') is not null
		from document_search_cutover`).Scan(&cut, &refused, &retired); err != nil || cut || !refused || retired {
		t.Fatalf("after the rebuild cut %t refused %t retired %t (%v); want the cutover cleared and refused, the old table dropped", cut, refused, retired, err)
	}
}

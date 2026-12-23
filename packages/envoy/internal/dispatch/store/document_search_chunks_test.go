package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func buildAllOwedDocumentSearch(t *testing.T, ctx context.Context, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, `update search_chunk_owed set next_attempt_at = clock_timestamp()`); err != nil {
		t.Fatalf("make every owed document due: %v", err)
	}
	for range 10000 {
		build, err := store.BuildOwedSearchChunks(ctx)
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
			s.digests = (select p.plan_digests from artifact_versions v cross join lateral search_chunk_plan(v.search, $2::integer) p
				where v.artifact_id = s.artifact_id and v.number = s.number),
			(select count(*) from search_chunks c where c.kind = 'document' and c.id = s.id)
				= (select count(*) from unnest(s.digests) d where d is not null),
			(select array_agg(l order by l collate "C") from search_chunks c cross join unnest(tsvector_to_array(c.lexemes)) l
				where c.kind = 'document' and c.id = s.id and c.buckets = s.buckets and c.digest = s.digests[c.bucket + 1])
				is not distinct from (select array_agg(l order by l collate "C") from artifact_versions v
				cross join unnest(tsvector_to_array(v.search)) l where v.artifact_id = s.artifact_id and v.number = s.number),
			(select count(*) from search_chunk_builds where kind = 'document' and id = s.id)
				+ (select count(*) from search_chunk_owed where kind = 'document' and id = s.id) = 0
		from search_chunk_state s where s.kind = 'document' and s.id = $1`, document, SearchChunkLexemeBudget,
	).Scan(&shape[0], &shape[1], &shape[2], &shape[3], &shape[4]); err != nil {
		t.Fatalf("read the search state of %s: %v", document, err)
	}
	return shape
}

func stateNumber(t *testing.T, ctx context.Context, store *Store, document string) int {
	t.Helper()
	var number int
	if err := store.Pool.QueryRow(ctx, `select coalesce((select number from search_chunk_state where kind = 'document' and id = $1), 0)`,
		document).Scan(&number); err != nil {
		t.Fatalf("read the state number of %s: %v", document, err)
	}
	return number
}

// ownerIs is the stall condition of a row of a search chunk table that names the document as its
// owner, and artifactIs that of a row keyed by the document's artifact id.
func ownerIs(document string) string    { return `new.kind = 'document' and new.id = '` + document + `'` }
func artifactIs(document string) string { return `new.artifact_id = '` + document + `'::uuid` }

// stallDocumentSearch makes each write of event on table whose row meets when sleep seconds first.
func stallDocumentSearch(t *testing.T, ctx context.Context, store *Store, table, event, when string, seconds int) func() {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, fmt.Sprintf(`create or replace function document_search_test_stall() returns trigger
		language plpgsql as $$ begin perform pg_sleep(%d); return new; end $$`, seconds)); err != nil {
		t.Fatalf("create the stall: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `create trigger document_search_test_stall before `+event+` on `+table+` for each row
		when (`+when+`) execute function document_search_test_stall()`); err != nil {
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
	if build, err := store.BuildOwedSearchChunks(ctx); err != nil || !build.Planned || build.Swapped {
		t.Fatalf("the first unit of a 6,000-word version answered %+v, %v; want its plan alone", build, err)
	}
	var before int
	if err := store.Pool.QueryRow(ctx, `select count(*) from search_chunks where kind = 'document' and id = $1`, document).Scan(&before); err != nil {
		t.Fatal(err)
	}
	unstall := stallDocumentSearch(t, ctx, store, "search_chunks", "insert", ownerIs(document), 6)
	if build, err := store.BuildOwedSearchChunks(ctx); err == nil {
		t.Fatalf("a chunk pass stalled past the transaction's 5 s answered %+v; want it ended by its transaction_timeout", build)
	}
	unstall()
	var after int
	if err := store.Pool.QueryRow(ctx, `select count(*) from search_chunks where kind = 'document' and id = $1`, document).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("the killed pass left %d chunks where %d stood; want none of its buckets", after, before)
	}
	unstall = stallDocumentSearch(t, ctx, store, "search_chunk_state", "update", ownerIs(document), 6)
	if _, err := store.Pool.Exec(ctx, `update search_chunk_owed set next_attempt_at = clock_timestamp()`); err != nil {
		t.Fatal(err)
	}
	var swapErr error
	for range 100 {
		build, err := store.BuildOwedSearchChunks(ctx)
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
	if err := store.Pool.QueryRow(ctx, `select max(number) from search_chunk_owed where kind = 'document' and id = $1`, document).Scan(&owed); err != nil || owed != 3 {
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
	unstall := stallDocumentSearch(t, ctx, store, "search_chunk_builds", "insert", ownerIs(document), 2)
	defer unstall()
	first := make(chan SearchChunkBuild, 1)
	go func() {
		build, err := store.BuildOwedSearchChunks(ctx)
		if err != nil {
			t.Errorf("the first loop's unit: %v", err)
		}
		first <- build
	}()
	testwait.Until(t, "the first loop's unit inside its plan", func() (bool, bool) {
		var planning bool
		err := store.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity where datname = current_database()
			and wait_event = 'PgSleep' and query ilike '%search_chunk_builds%')`).Scan(&planning)
		return planning, err == nil && planning
	})
	second, err := store.BuildOwedSearchChunks(ctx)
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
		statementBuffers(t, ctx, store, documentSearchFillWrite, small, SearchChunkLexemeBudget))
	key := seedSpecIssue(t, ctx, store, 1, "Plan", "Plan.")
	document := specDocument(t, ctx, store, key)
	buildAllOwedDocumentSearch(t, ctx, store)
	cutDocumentSearchOver(t, ctx, store)
	check("the version insert of 15,000 words", statementBuffers(t, ctx, store, `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1::uuid, 2, $2, '[]')`, document, wideSpec("Plan", 15000)))
	check("the plan", statementBuffers(t, ctx, store, searchChunkPlan, "document", document, SearchChunkLexemeBudget))
	for pass := 1; ; pass++ {
		var remaining int
		if err := store.Pool.QueryRow(ctx, `select remaining_buckets from search_chunk_builds b,
			lateral (select count(*)::integer as remaining_buckets from generate_series(0, b.buckets - 1) g
				where b.sizes[g + 1] > 0 and not exists (select from search_chunks c where c.kind = b.kind and c.id = b.id
					and c.project_key = b.project_key and c.buckets = b.buckets and c.bucket = g and c.digest = b.digests[g + 1])) r
			where b.kind = 'document' and b.id = $1`, document).Scan(&remaining); err != nil {
			t.Fatal(err)
		}
		if remaining == 0 {
			break
		}
		check(fmt.Sprintf("chunk pass %d", pass), statementBuffers(t, ctx, store,
			`select * from search_chunk_pass('document', $1, $2::integer)`, document, SearchChunkLexemeBudget))
	}
	check("the swap", statementBuffers(t, ctx, store, `select * from search_chunk_swap('document', $1)`, document))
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
		if err := store.Pool.QueryRow(ctx, `select rebuild_cursor from search_chunk_cutover where family = 'document'`).Scan(&c); err != nil {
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
		err := store.Pool.QueryRow(ctx, `select pg_snapshot_xmin(pg_current_snapshot()) > rebuild_xid from search_chunk_cutover where family = 'document'`).Scan(&past)
		return past, err == nil && past
	})
	unstall := stallDocumentSearch(t, ctx, store, "document_search_rebuild", "insert", artifactIs(documents[0]), 6)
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
		if err := store.Pool.QueryRow(ctx, `select rebuild_filled_at is not null from search_chunk_cutover where family = 'document'`).Scan(&filled); err != nil {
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
	if step, err := store.StepDocumentSearchRebuild(ctx); !errors.Is(err, ErrSearchChunksBusy) {
		t.Fatalf("the swap beside a held reader answered %+v, %v; want ErrSearchChunksBusy at its 1 ms lock_timeout", step, err)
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
		from search_chunk_cutover where family = 'document'`).Scan(&cut, &refused, &retired); err != nil || cut || !refused || retired {
		t.Fatalf("after the rebuild cut %t refused %t retired %t (%v); want the cutover cleared and refused, the old table dropped", cut, refused, retired, err)
	}
}

// A save owes its document a row of its own: a transaction that holds the document's earlier owed
// rows, as a swap holds the rows it deletes until it commits, keeps no save waiting, and the save's
// row is there beside them.
func TestASaveOwesItsDocumentWithoutWaitingForATransactionThatHoldsItsOwedRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	key := seedSpecIssue(t, ctx, store, 1, "Plan", "The zebrafish migrates north.")
	document := specDocument(t, ctx, store, key)
	buildAllOwedDocumentSearch(t, ctx, store)
	cutDocumentSearchOver(t, ctx, store)
	saveSpecVersion(t, ctx, store, key, "The axolotl stays in the lake.")
	hold, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(ctx) }()
	var held int
	if err := hold.QueryRow(ctx, `select count(*) from (select seq from search_chunk_owed
		where kind = 'document' and id = $1 for update) h`, document).Scan(&held); err != nil || held == 0 {
		t.Fatalf("hold the document's owed rows: %d held (%v); want at least one", held, err)
	}
	save, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = save.Rollback(ctx) }()
	if _, err := save.Exec(ctx, `set local lock_timeout = '2s'`); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err = save.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1::uuid, 3, 'The okapi hides in the forest.', '[]')`, document)
	if waited := time.Since(started); err != nil || waited > time.Second {
		t.Fatalf("a save beside held owed rows answered %v after %s; want it done at once", err, waited)
	}
	if err := save.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := store.Pool.QueryRow(ctx, `select count(*) from search_chunk_owed where kind = 'document' and id = $1 and number = 3`,
		document).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("the save left %d owed rows of version 3 (%v); want its own", rows, err)
	}
}

// A build splits the vector its plan read: a pass after the version is rewritten in place stores
// the plan's lexemes under the plan's digests, so when the rewrite is undone and the next build
// plans the same digests again, the chunks it reuses hold the version's lexemes.
func TestAChunkHoldsTheLexemesOfItsDigestThoughTheSourceChangedAfterThePlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	key := seedSpecIssue(t, ctx, store, 1, "Plan", "Plan.")
	document := specDocument(t, ctx, store, key)
	buildAllOwedDocumentSearch(t, ctx, store)
	cutDocumentSearchOver(t, ctx, store)
	planned := wideSpec("Revised", 6000)
	saveSpecVersion(t, ctx, store, key, planned)
	if build, err := store.BuildOwedSearchChunks(ctx); err != nil || !build.Planned || build.Swapped {
		t.Fatalf("the first unit of a 6,000-word version answered %+v, %v; want its plan alone", build, err)
	}
	var other strings.Builder
	other.WriteString("Rewritten")
	for i := range 6000 {
		fmt.Fprintf(&other, " v%dx", i)
	}
	rewrite := func(markdown string) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, `update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 2`,
			document, markdown); err != nil {
			t.Fatalf("rewrite version 2: %v", err)
		}
	}
	rewrite(other.String())
	var written int
	if err := store.Pool.QueryRow(ctx, `select written_buckets from search_chunk_pass('document', $1, $2::integer)`,
		document, SearchChunkLexemeBudget).Scan(&written); err != nil || written == 0 {
		t.Fatalf("a pass after the rewrite wrote %d buckets (%v); want some", written, err)
	}
	rewrite(planned)
	buildAllOwedDocumentSearch(t, ctx, store)
	if shape := documentSearchStateShape(t, ctx, store, document); shape != [5]bool{true, true, true, true, true} {
		t.Fatalf("after the rewrite's undo the state is [latest plan no-orphan union nothing-left] = %v; want all true", shape)
	}
}

// seedItemRow writes an item's search_items row whole, as the worker of this release or of the one
// before writes it, its vector its text's.
func seedItemRow(t *testing.T, ctx context.Context, store *Store, kind, id, text string) {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, `insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
		values ($1, $2, 'SI', now(), $1, $2, $3, to_tsvector('english', $3))
		on conflict (kind, id) do update set text = excluded.text, search = excluded.search`, kind, id, text); err != nil {
		t.Fatalf("write the search row of %s %s: %v", kind, id, err)
	}
}

// itemOwed reads the item's owed rows and the lexemes of the latest one's vector, -1 where it holds
// none.
func itemOwed(t *testing.T, ctx context.Context, store *Store, kind, id string) (rows, latest int) {
	t.Helper()
	if err := store.Pool.QueryRow(ctx, `select count(*), coalesce((select length(o.vector) from search_chunk_owed o
			where o.kind = $1 and o.id = $2 order by o.seq desc limit 1), -1)
		from search_chunk_owed where kind = $1 and id = $2`, kind, id).Scan(&rows, &latest); err != nil {
		t.Fatalf("read the owed rows of %s %s: %v", kind, id, err)
	}
	return rows, latest
}

// itemStateShape reads whether the item has a state, and whether that state's vector is its row's,
// its digests are its vector's plan at an item's budget, and its chunks are exactly its non-empty
// buckets holding exactly its vector's lexemes.
func itemStateShape(t *testing.T, ctx context.Context, store *Store, kind, id string) [4]bool {
	t.Helper()
	var shape [4]bool
	if err := store.Pool.QueryRow(ctx, `
		select exists (select from search_chunk_state where kind = $1 and id = $2),
			coalesce((select st.vector = s.search from search_chunk_state st join search_items s on s.kind = st.kind and s.id = st.id
				where st.kind = $1 and st.id = $2), false),
			coalesce((select st.digests = (select p.plan_digests from search_chunk_plan(st.vector, $3::integer) p)
				from search_chunk_state st where st.kind = $1 and st.id = $2), false),
			coalesce((select (select count(*) from search_chunks c where c.kind = st.kind and c.id = st.id)
					= (select count(*) from unnest(st.digests) d where d is not null)
				and (select array_agg(l order by l collate "C") from search_chunks c cross join unnest(tsvector_to_array(c.lexemes)) l
					where c.kind = st.kind and c.id = st.id and c.buckets = st.buckets and c.digest = st.digests[c.bucket + 1])
					is not distinct from (select array_agg(l order by l collate "C") from unnest(tsvector_to_array(st.vector)) l)
				from search_chunk_state st where st.kind = $1 and st.id = $2), false)`,
		kind, id, SearchItemsGINEntryBudget).Scan(&shape[0], &shape[1], &shape[2], &shape[3]); err != nil {
		t.Fatalf("read the search state of %s %s: %v", kind, id, err)
	}
	return shape
}

// itemLeftovers counts the item's chunks, owed rows and build.
func itemLeftovers(t *testing.T, ctx context.Context, store *Store, kind, id string) int {
	t.Helper()
	var rows int
	if err := store.Pool.QueryRow(ctx, `select (select count(*) from search_chunks where kind = $1 and id = $2)
		+ (select count(*) from search_chunk_owed where kind = $1 and id = $2)
		+ (select count(*) from search_chunk_builds where kind = $1 and id = $2)`, kind, id).Scan(&rows); err != nil {
		t.Fatalf("count what %s %s left: %v", kind, id, err)
	}
	return rows
}

// The SQL bound search_items_chunk_owed reads is the store's, which the partial GIN index and the
// item build read.
func TestTheTriggersRowLexemeBoundIsTheStores(t *testing.T) {
	t.Parallel()
	var bound int
	if err := openTestStore(t).Pool.QueryRow(context.Background(), `select search_items_row_lexeme_bound()`).Scan(&bound); err != nil {
		t.Fatalf("read the trigger's bound: %v", err)
	}
	if bound != SearchItemsRowLexemeBound {
		t.Errorf("search_items_row_lexeme_bound() = %d; want SearchItemsRowLexemeBound, %d", bound, SearchItemsRowLexemeBound)
	}
}

// Every write of an item row, by either release, owes the item its chunks where they match it: a row
// over the bound, and every write or delete of a row whose item has a state, so a rewrite of a
// complete item, even one that shrinks it within the bound, leaves it owed with the vector it wrote.
// A row within the bound of an item with no state, and a document's row, owe nothing.
func TestEveryWriteOfAnItemRowOwesItWhereItsChunksMatchIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	over := wideSpec("Quokka", SearchItemsRowLexemeBound)
	require := func(what, kind, id string, rows, latest int) {
		t.Helper()
		if gotRows, gotLatest := itemOwed(t, ctx, store, kind, id); gotRows != rows || gotLatest != latest {
			t.Fatalf("after %s %s %s has %d owed rows, the latest holding %d lexemes; want %d and %d",
				what, kind, id, gotRows, gotLatest, rows, latest)
		}
	}
	seedItemRow(t, ctx, store, "comment", "c1", over)
	require("a row over the bound", "comment", "c1", 1, SearchItemsRowLexemeBound+1)
	seedItemRow(t, ctx, store, "comment", "c2", wideSpec("Quokka", SearchItemsRowLexemeBound-1))
	require("a row at the bound", "comment", "c2", 0, -1)
	seedItemRow(t, ctx, store, "document", "d1", over)
	require("a document's row over the bound", "document", "d1", 0, -1)
	buildAllOwedDocumentSearch(t, ctx, store)
	require("the build", "comment", "c1", 0, -1)
	seedItemRow(t, ctx, store, "comment", "c1", wideSpec("Quokka", 9))
	require("a rewrite of the complete item within the bound", "comment", "c1", 1, 10)
	buildAllOwedDocumentSearch(t, ctx, store)
	seedItemRow(t, ctx, store, "comment", "c2", wideSpec("Quokka", 19))
	require("a rewrite within the bound of an item with no state", "comment", "c2", 0, -1)
	seedItemRow(t, ctx, store, "comment", "c1", over)
	require("a rewrite past the bound", "comment", "c1", 1, SearchItemsRowLexemeBound+1)
	buildAllOwedDocumentSearch(t, ctx, store)
	if _, err := store.Pool.Exec(ctx, `delete from search_items where kind = 'comment' and id = 'c1'`); err != nil {
		t.Fatal(err)
	}
	require("the delete of the complete item's row", "comment", "c1", 1, -1)
}

// A write of an item row owes by an insert alone: a transaction that holds the item's state and its
// owed rows, as a swap holds them until it commits, keeps no write of the row waiting, and the
// write's owed row is there beside them.
func TestAWriteOfAnItemRowWaitsForNoBuildThatHoldsItsRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	seedItemRow(t, ctx, store, "comment", "c1", wideSpec("Quokka", SearchItemsRowLexemeBound))
	buildAllOwedDocumentSearch(t, ctx, store)
	seedItemRow(t, ctx, store, "comment", "c1", wideSpec("Okapi", SearchItemsRowLexemeBound))
	hold, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(ctx) }()
	var held int
	if err := hold.QueryRow(ctx, `select (select count(*) from (select from search_chunk_state where kind = 'comment' and id = 'c1' for update) s)
		+ (select count(*) from (select from search_chunk_owed where kind = 'comment' and id = 'c1' for update) o)`).Scan(&held); err != nil || held != 2 {
		t.Fatalf("hold the item's state and owed row: %d held (%v); want 2", held, err)
	}
	write, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = write.Rollback(ctx) }()
	if _, err := write.Exec(ctx, `set local lock_timeout = '2s'`); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err = write.Exec(ctx, `update search_items set text = 'The axolotl stays in the lake.', search = to_tsvector('english', 'The axolotl stays in the lake.')
		where kind = 'comment' and id = 'c1'`)
	if waited := time.Since(started); err != nil || waited > time.Second {
		t.Fatalf("a write of the row beside its held state and owed row answered %v after %s; want it done at once", err, waited)
	}
	if err := write.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if rows, latest := itemOwed(t, ctx, store, "comment", "c1"); rows != 2 || latest != 3 {
		t.Fatalf("the write left %d owed rows, the latest holding %d lexemes; want 2 and its own 3", rows, latest)
	}
}

// search_items_chunk_owed's migration waits at most half a second for a writer of search_items, a
// worker batch of the release before that may hold the table for seconds, and gives up for the
// runner to try again rather than hold every write behind it meanwhile.
func TestTheSearchItemsChunkTriggerMigrationWaitsHalfASecondForAWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, 20261222110000)
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.Name == "20261223041226_search_items_chunk_owed.up.sql" })
	if at < 0 {
		t.Fatal("no migration 20261223041226_search_items_chunk_owed")
	}
	writer, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(ctx) }()
	if _, err := writer.Exec(ctx, `lock table search_items in row exclusive mode`); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local statement_timeout = '3s'`); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err = tx.Exec(ctx, migrations[at].SQL)
	if waited := time.Since(started); !IsLockNotAvailable(err) || waited > 2*time.Second {
		t.Fatalf("the migration beside a writer of search_items answered %v after %s; want a lock timeout within 2 s", err, waited)
	}
}

// An item over the bound is built from the vector its latest write left: its state holds that vector
// under its plan's digests and its chunks exactly its lexemes. A rewrite past the bound builds it
// again; one within the bound gives it back to its row, with no state, chunk, build or owed row
// left; and a delete of its row takes its state and chunks with it.
func TestAnItemIsBuiltFromItsLatestWriteAndGoesBackToItsRowWithinTheBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	built := [4]bool{true, true, true, true}
	require := func(what string, want [4]bool, leftovers int) {
		t.Helper()
		buildAllOwedDocumentSearch(t, ctx, store)
		if shape, left := itemStateShape(t, ctx, store, "issue", "SI-1"), itemLeftovers(t, ctx, store, "issue", "SI-1"); shape != want || (!want[0] && left != leftovers) {
			t.Fatalf("after %s the state is [stands vector digests chunks] = %v with %d chunks, owed rows and builds left; want %v and %d",
				what, shape, left, want, leftovers)
		}
	}
	seedItemRow(t, ctx, store, "issue", "SI-1", wideSpec("Quokka", SearchItemsRowLexemeBound))
	require("its first write past the bound", built, 0)
	seedItemRow(t, ctx, store, "issue", "SI-1", wideSpec("Okapi", SearchItemsRowLexemeBound+200))
	require("a rewrite past the bound", built, 0)
	seedItemRow(t, ctx, store, "issue", "SI-1", wideSpec("Okapi", SearchItemsRowLexemeBound-1))
	require("a rewrite at the bound", [4]bool{}, 0)
	seedItemRow(t, ctx, store, "issue", "SI-1", wideSpec("Quokka", SearchItemsRowLexemeBound))
	require("a rewrite past the bound again", built, 0)
	if _, err := store.Pool.Exec(ctx, `delete from search_items where kind = 'issue' and id = 'SI-1'`); err != nil {
		t.Fatal(err)
	}
	require("the delete of its row", [4]bool{}, 0)
}

// No unit of an item's build enters more than SearchItemsGINEntryBudget lexemes in the chunk GIN,
// though a document's budget is larger: an item of 3,500 lexemes is built in passes of whole buckets
// within it.
func TestEveryUnitOfAnItemsBuildEntersAtMostTheEntryBudget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	seedItemRow(t, ctx, store, "issue", "SI-1", wideSpec("Quokka", 3499))
	entered := func() int {
		t.Helper()
		var n int
		if err := store.Pool.QueryRow(ctx, `select coalesce(sum(length(lexemes)), 0) from search_chunks where kind = 'issue' and id = 'SI-1'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	units := 0
	for before := entered(); ; units++ {
		build, err := store.BuildOwedSearchChunks(ctx)
		if err != nil {
			t.Fatalf("build the item: %v", err)
		}
		if !build.Claimed {
			break
		}
		after := entered()
		if after-before > SearchItemsGINEntryBudget {
			t.Fatalf("unit %d entered %d lexemes in the chunk GIN; want at most SearchItemsGINEntryBudget, %d", units+1, after-before, SearchItemsGINEntryBudget)
		}
		before = after
		if units > 100 {
			t.Fatal("the item's build never ended")
		}
	}
	if shape := itemStateShape(t, ctx, store, "issue", "SI-1"); shape != [4]bool{true, true, true, true} || units < 4 {
		t.Fatalf("after %d units the state is [stands vector digests chunks] = %v; want all true after a plan, several passes and a swap", units, shape)
	}
}

// The item fill owes, once, each item stored over the bound before search_items_chunk_owed owed its
// writes, walking the kinds one after another, and nothing else: an item within the bound, a
// document, and an item owed already keep what they had. The builds then give every item over the
// bound its state.
func TestTheItemFillOwesEachItemStoredOverTheBoundOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	over, under := wideSpec("Quokka", SearchItemsRowLexemeBound), wideSpec("Quokka", SearchItemsRowLexemeBound-1)
	exec(`alter table search_items disable trigger search_items_chunk_owed`)
	for _, row := range [][3]string{
		{"ask", "a1", over}, {"comment", "c1", over}, {"comment", "c2", under}, {"issue", "SI-1", over},
		{"message", "m1", under}, {"message", "m2", over}, {"document", "d1", over},
	} {
		seedItemRow(t, ctx, store, row[0], row[1], row[2])
	}
	exec(`alter table search_items enable trigger search_items_chunk_owed`)
	exec(`insert into search_chunk_owed (kind, id, vector, owed_at, next_attempt_at)
		select kind, id, search, now(), now() from search_items where kind = 'message' and id = 'm2'`)
	owed := 0
	for steps := 1; ; steps++ {
		step, err := store.StepItemSearchChunks(ctx)
		if err != nil {
			t.Fatalf("step the item fill: %v", err)
		}
		owed += step.Owed
		if step.Done {
			break
		}
		if steps > 20 {
			t.Fatal("the item fill never ended")
		}
	}
	rows, err := store.Pool.Query(ctx, `select kind || ' ' || id, count(*)::text || case when bool_and(vector is null) then ' without a vector' else '' end
		from search_chunk_owed group by kind, id`)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	var owner, what string
	if _, err := pgx.ForEachRow(rows, []any{&owner, &what}, func() error { got[owner] = what; return nil }); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"ask a1": "1 without a vector", "comment c1": "1 without a vector", "issue SI-1": "1 without a vector", "message m2": "1",
	}
	if !maps.Equal(got, want) || owed != 3 {
		t.Fatalf("the fill owed %d items, leaving owed rows %v; want 3, leaving %v", owed, got, want)
	}
	buildAllOwedDocumentSearch(t, ctx, store)
	for _, item := range [][2]string{{"ask", "a1"}, {"comment", "c1"}, {"issue", "SI-1"}, {"message", "m2"}} {
		if shape := itemStateShape(t, ctx, store, item[0], item[1]); shape != [4]bool{true, true, true, true} {
			t.Errorf("after the fill's builds %s %s's state is [stands vector digests chunks] = %v; want all true", item[0], item[1], shape)
		}
	}
}

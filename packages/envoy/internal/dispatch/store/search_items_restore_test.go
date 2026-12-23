package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
)

// restoreWord is a word each wide item of the restore's fixture holds and no other item does.
const restoreWord = "w5x"

// seedRestoreWorld writes the empty-search form as this release writes it once its readers read the
// small items' partial GIN: search_items_search and that GIN built and the item fill done
// (SearchItemsSmallForm), then an issue whose spec, a document, holds more than
// SearchItemsRowLexemeBound lexemes, a comment, an ask and a message each over the bound, and a
// short comment, every row written by the search items worker, so the document's row and each wide
// item's hold an empty search. extra more wide comments are written beside them.
func seedRestoreWorld(t *testing.T, ctx context.Context, store *Store, extra int) {
	t.Helper()
	var gins []SearchIndex
	for _, index := range searchIndexes {
		if index.Name == searchItemsSearchIndex || index.Name == SearchItemsSmallSearchIndex {
			gins = append(gins, index)
		}
	}
	if _, err := store.buildSearchIndexes(ctx, gins); err != nil {
		t.Fatalf("build search_items' GINs: %v", err)
	}
	seedSearchItemsExec(t, store, "the item fill done", `update search_chunk_cutover set filled_at = now() where family = 'item'`)
	wide := wideSpec("Quokka", 900)
	seedSearchItemsProject(t, store)
	seedSearchItemsIssue(t, store, 1, "Search table")
	spec := seedSearchItemsRow(t, store, "the issue's spec", `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('SRCH-1', 'SRCH', 'spec', 'spec.md', 'doc', true, $1) returning id::text`, searchItemsAlice)
	seedSearchItemsVersion(t, store, spec, 1, wide)
	for writes := 0; ; writes++ {
		_, more, err := store.WriteOwedIssueSearch(ctx)
		if err != nil {
			t.Fatalf("write the issue's owed search: %v", err)
		}
		if !more {
			break
		}
		if writes > 20 {
			t.Fatal("the issue's owed search writes never ended")
		}
	}
	seedSearchItemsExec(t, store, "a wide comment", `insert into comments (issue_key, author, body) values ('SRCH-1', $1, $2)`, searchItemsBob, wide)
	seedSearchItemsExec(t, store, "a wide ask", `insert into asks (issue_key, author, question) values ('SRCH-1', $1, $2)`, searchItemsBob, wide)
	seedSearchItemsExec(t, store, "a wide message", `insert into messages (issue_key, author, body) values ('SRCH-1', $1, $2)`, searchItemsSession, wide)
	seedSearchItemsExec(t, store, "a short comment", `insert into comments (issue_key, author, body) values ('SRCH-1', $1, 'A short comment.')`, searchItemsBob)
	for i := range extra {
		seedSearchItemsExec(t, store, "another wide comment", `insert into comments (issue_key, author, body) values ('SRCH-1', $1, $2)`,
			searchItemsBob, wideSpec(fmt.Sprintf("Wombat%d", i), 900))
	}
	drainSearchItems(t, store)
}

// emptyRows is each row of search_items whose search is empty, as kind and id.
func emptyRows(t *testing.T, ctx context.Context, store *Store) []string {
	t.Helper()
	var rows []string
	if err := store.Pool.QueryRow(ctx, `select coalesce(array_agg(kind || ' ' || id order by kind, id), '{}')
		from search_items where length(search) = 0`).Scan(&rows); err != nil {
		t.Fatalf("read the empty rows of search_items: %v", err)
	}
	return rows
}

// requireRowsWhole holds every row of search_items to the vector main's row holds for its item
// (searchtest.ExpectedItemsQuery, read from the live tables).
func requireRowsWhole(t *testing.T, ctx context.Context, store *Store, when string) {
	t.Helper()
	var apart []string
	if err := store.Pool.QueryRow(ctx, `select coalesce(array_agg(s.kind || ' ' || s.id order by s.kind, s.id), '{}')
		from search_items s join (`+searchtest.ExpectedItemsQuery+`) e on e.kind = s.kind and e.id = s.id
		where s.search is distinct from e.search::tsvector`).Scan(&apart); err != nil {
		t.Fatalf("%s: compare search_items with main's rows: %v", when, err)
	}
	if len(apart) > 0 {
		t.Errorf("%s: the rows %v do not hold the vector main's rows hold", when, apart)
	}
}

// mainsAnswers is what the earlier build's GIN readers answer for restoreWord over search_items
// as it stands, beside what they answer over main's rows (searchtest.ExpectedItemsQuery): its
// count, its condition words (search_condition_words, the function it calls) and its related
// check's posts of the project, each read through search_items_search.
func mainsAnswers(t *testing.T, ctx context.Context, store *Store) (got, want [3]int) {
	t.Helper()
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin main's reads: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `set local enable_seqscan = off`); err != nil {
		t.Fatalf("turn sequential scans off: %v", err)
	}
	query := `to_tsquery('english', '` + restoreWord + `')`
	if err := tx.QueryRow(ctx, `select
		(select count(*) from search_items s where s.search @@ `+query+`),
		(select count(*) from public.search_condition_words(`+query+`, 100, interval '1 second') w where w.kind is not null),
		(select count(*) from search_items s where s.search @@ `+query+` and s.kind in ('comment', 'ask', 'message') and s.project_key = 'SRCH'),
		(select count(*) from (`+searchtest.ExpectedItemsQuery+`) e where e.search::tsvector @@ `+query+`),
		(select count(*) from (`+searchtest.ExpectedItemsQuery+`) e where e.search::tsvector @@ `+query+`),
		(select count(*) from (`+searchtest.ExpectedItemsQuery+`) e where e.search::tsvector @@ `+query+`
		   and e.kind in ('comment', 'ask', 'message') and e.project_key = 'SRCH')`).Scan(
		&got[0], &got[1], &got[2], &want[0], &want[1], &want[2]); err != nil {
		t.Fatalf("read main's answers for %s: %v", restoreWord, err)
	}
	return got, want
}

// restoreUntilDone steps the restore until it is done, at most limit steps, and answers each step.
func restoreUntilDone(t *testing.T, ctx context.Context, store *Store, limit int) []SearchItemsRestoreStep {
	t.Helper()
	var steps []SearchItemsRestoreStep
	for range limit {
		step, err := store.StepSearchItemsRestore(ctx)
		if err != nil {
			t.Fatalf("step the restore: %v", err)
		}
		steps = append(steps, step)
		if step.Done {
			return steps
		}
	}
	t.Fatalf("the restore was not done after %d steps: %+v", limit, steps)
	return nil
}

// searchItemsSearchState is whether search_items_search stands, and is valid, ready and live.
func searchItemsSearchState(t *testing.T, ctx context.Context, store *Store) (stands, valid bool) {
	t.Helper()
	var state *bool
	if err := store.Pool.QueryRow(ctx, `select (select `+searchIndexReadable+` from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass('search_items') and c.relname = '`+searchItemsSearchIndex+`')`).Scan(&state); err != nil {
		t.Fatalf("read search_items_search's state: %v", err)
	}
	return state != nil, state != nil && *state
}

// earlierWorker writes each row search_items_queue names whole, as the earlier build's search items
// worker does, from main's rows (searchtest.ExpectedItemsQuery), and takes the queue rows.
func earlierWorker(t *testing.T, ctx context.Context, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, `
		with q as (delete from search_items_queue returning kind, item_id)
		update search_items s set search = e.search::tsvector
		  from (select distinct kind, item_id from q) q, (`+searchtest.ExpectedItemsQuery+`) e
		 where q.kind = s.kind and q.item_id = s.id and e.kind = s.kind and e.id = s.id`); err != nil {
		t.Fatalf("drain the queue as the earlier build's worker does: %v", err)
	}
}

// The restore writes every row this release wrote with an empty search whole again, a document's
// and an issue's, a comment's, an ask's and a message's over the bound, drops search_items_search
// and builds it again, and records itself done: afterwards each row holds the vector main's row
// holds, and the earlier build's count, condition words and related posts, read through
// search_items_search, answer what they answer over main's rows, where before it they answered less.
// A second run is done at once, and the roll-forward clears its record.
func TestTheRestoreWritesEveryEmptiedRowWholeAndBuildsSearchItemsSearchAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	seedRestoreWorld(t, ctx, store, 0)
	if empty := emptyRows(t, ctx, store); len(empty) != 5 {
		t.Fatalf("the fixture's empty rows are %v, want the document's and each wide item's", empty)
	}
	if got, want := mainsAnswers(t, ctx, store); got == want {
		t.Fatalf("before the restore the earlier build's readers answer %v, main's rows %v: the fixture decides nothing", got, want)
	}
	steps := restoreUntilDone(t, ctx, store, 30)
	restored, dropped, indexed := 0, false, false
	for _, step := range steps {
		restored, dropped, indexed = restored+step.Restored, dropped || step.Dropped, indexed || step.Indexed
	}
	if restored != 5 || !dropped || !indexed {
		t.Errorf("the restore wrote %d rows, dropped search_items_search %t and built it %t; want 5, true and true", restored, dropped, indexed)
	}
	requireRowsWhole(t, ctx, store, "after the restore")
	if _, valid := searchItemsSearchState(t, ctx, store); !valid {
		t.Error("after the restore search_items_search is not valid")
	}
	if got, want := mainsAnswers(t, ctx, store); got != want {
		t.Errorf("after the restore the earlier build's readers answer %v, main's rows %v", got, want)
	}
	if again := restoreUntilDone(t, ctx, store, 1); again[0].Restored != 0 {
		t.Errorf("a second run wrote %d rows, want it done at once", again[0].Restored)
	}
	if err := store.ClearSearchItemsRestore(ctx); err != nil {
		t.Fatalf("roll forward: %v", err)
	}
	var cleared bool
	if err := store.Pool.QueryRow(ctx, `select rebuild_started_at is null and rebuild_cursor is null and rebuild_filled_at is null
		from search_chunk_cutover where family = 'item'`).Scan(&cleared); err != nil || !cleared {
		t.Errorf("after the roll-forward the restore's record is cleared %t (%v); want true", cleared, err)
	}
}

// The restore does not begin while this release's readers read search_items_search: with the item
// fill not done the small items' partial GIN does not serve (SearchItemsSmallForm), and the step
// answers ErrSearchItemsRestoreRefused, records nothing and drops nothing.
func TestTheRestoreRefusesToBeginWhileTheReadersReadSearchItemsSearch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	seedRestoreWorld(t, ctx, store, 0)
	seedSearchItemsExec(t, store, "the item fill undone", `update search_chunk_cutover set filled_at = null where family = 'item'`)
	for range 3 {
		if _, err := store.StepSearchItemsRestore(ctx); !errors.Is(err, ErrSearchItemsRestoreRefused) {
			t.Fatalf("a restore step before the item fill is done answered %v, want ErrSearchItemsRestoreRefused", err)
		}
	}
	var started bool
	if err := store.Pool.QueryRow(ctx, `select rebuild_started_at is not null from search_chunk_cutover where family = 'item'`).Scan(&started); err != nil || started {
		t.Errorf("the refused restore recorded itself begun %t (%v); want false", started, err)
	}
	if _, valid := searchItemsSearchState(t, ctx, store); !valid {
		t.Error("the refused restore left search_items_search not valid")
	}
}

// While a restore's batches walk, no build of this release builds search_items_search, which the
// restore dropped: BuildSearchIndexes builds nothing and SearchIndexesReady reads the indexes
// ready; once the batches have walked every kind the restore's own build builds it.
func TestNoBuildOfThisReleaseBuildsSearchItemsSearchWhileARestoreWalks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	seedRestoreWorld(t, ctx, store, 0)
	for range 2 {
		if _, err := store.StepSearchItemsRestore(ctx); err != nil {
			t.Fatalf("begin the restore and drop search_items_search: %v", err)
		}
	}
	if stands, _ := searchItemsSearchState(t, ctx, store); stands {
		t.Fatal("after the restore's first two steps search_items_search stands")
	}
	built, err := store.BuildSearchIndexes(ctx)
	if err != nil {
		t.Fatalf("build the search indexes: %v", err)
	}
	if stands, _ := searchItemsSearchState(t, ctx, store); stands || slices.Contains(built, searchItemsSearchIndex) {
		t.Errorf("while the restore walks BuildSearchIndexes built %v and search_items_search stands %t; want it left to the restore", built, stands)
	}
	if ready, err := store.SearchIndexesReady(ctx); err != nil || !ready {
		t.Errorf("while the restore walks SearchIndexesReady answered %t (%v); want true", ready, err)
	}
	restoreUntilDone(t, ctx, store, 30)
	if _, valid := searchItemsSearchState(t, ctx, store); !valid {
		t.Error("after the restore search_items_search is not valid")
	}
}

// A restore batch that dies leaves its rows and the cursor as the last committed batch left them,
// and the restore resumes there: a lock held on the message's row, taken once the restore has
// dropped search_items_search (a concurrent drop waits for every transaction on the table), makes
// the batch that reaches it fail (its 1 ms lock_timeout), after the batches before it committed
// their rows; once the lock is gone the restore resumes, writes the message's row, and is done with
// every row whole.
func TestARestoreWhoseBatchDiesResumesFromItsLastCommittedBatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	seedRestoreWorld(t, ctx, store, 0)
	for range 2 {
		if _, err := store.StepSearchItemsRestore(ctx); err != nil {
			t.Fatalf("begin the restore and drop search_items_search: %v", err)
		}
	}
	holder, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
	var held string
	if err := holder.QueryRow(ctx, `select id from search_items where kind = 'message' for update`).Scan(&held); err != nil {
		t.Fatalf("hold the message's row: %v", err)
	}
	died := false
	for range 30 {
		_, err := store.StepSearchItemsRestore(ctx)
		if errors.Is(err, ErrSearchChunksBusy) {
			died = true
			break
		}
		if err != nil {
			t.Fatalf("step the restore: %v", err)
		}
	}
	if !died {
		t.Fatal("no restore batch met the held row")
	}
	if empty := emptyRows(t, ctx, store); !slices.Equal(empty, []string{"message " + held}) {
		t.Errorf("after the batch that died the empty rows are %v, want the held message's alone", empty)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the row go: %v", err)
	}
	restoreUntilDone(t, ctx, store, 30)
	requireRowsWhole(t, ctx, store, "after the resumed restore")
}

// No restore batch writes more text than SearchItemsBatchBytes but its first row: over 60 wide
// comments, more text than one batch takes, each batch's rows written whole keep within it, and the
// comments take several batches.
func TestNoRestoreBatchWritesPastItsByteBudget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	seedRestoreWorld(t, ctx, store, 60)
	commentBatches := 0
	for range 200 {
		before := emptyRows(t, ctx, store)
		step, err := store.StepSearchItemsRestore(ctx)
		if err != nil {
			t.Fatalf("step the restore: %v", err)
		}
		if step.Done {
			break
		}
		if step.Restored == 0 {
			continue
		}
		after := emptyRows(t, ctx, store)
		var written []string
		for _, row := range before {
			if !slices.Contains(after, row) {
				written = append(written, row)
			}
		}
		var text int64
		var comments bool
		if err := store.Pool.QueryRow(ctx, `select coalesce(sum(octet_length(text)), 0), coalesce(bool_or(kind = 'comment'), false)
			from search_items where kind || ' ' || id = any($1)`, written).Scan(&text, &comments); err != nil {
			t.Fatalf("read the text of the batch's rows: %v", err)
		}
		if comments {
			commentBatches++
		}
		if len(written) > 1 && text > SearchItemsBatchBytes {
			t.Errorf("a restore batch wrote %d rows holding %d bytes of text, past SearchItemsBatchBytes (%d)", len(written), text, SearchItemsBatchBytes)
		}
	}
	if commentBatches < 2 {
		t.Errorf("the restore wrote the comments in %d batches; the fixture wants several", commentBatches)
	}
	requireRowsWhole(t, ctx, store, "after the restore")
}

// finalDrain steps the final drain until it is done, serving read as live, and answers the rows it
// queued, or the first step's error.
func finalDrain(ctx context.Context, store *Store, live bool) (int, error) {
	serving := func(context.Context, Queryer) (bool, error) { return live, nil }
	queued, cursor := 0, ""
	for range 100 {
		step, err := store.StepSearchItemsFinalDrain(ctx, cursor, serving)
		if err != nil {
			return queued, err
		}
		queued, cursor = queued+step.Queued, step.Cursor
		if step.Done {
			return queued, nil
		}
	}
	return queued, errors.New("the final drain was not done after 100 steps")
}

// This release keeps writing the empty form during and after the restore, and the final drain
// catches those writes up: a wide comment rewritten once the restore has passed the comments and a
// wide ask written after the restore hold empty rows once the worker drains them. The final drain
// refuses while a process of this release serves; once none does it queues each row that holds an
// empty search and writes no vector, the rows staying empty; and once the earlier build's worker
// drains the queue every row holds the vector main's row holds.
func TestTheFinalDrainQueuesTheRowsThisReleaseLeftEmptyAndWritesNoVector(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	seedRestoreWorld(t, ctx, store, 0)
	for steps, passed := 0, false; !passed; steps++ {
		if steps > 30 {
			t.Fatal("the restore did not pass the comments in 30 steps")
		}
		if _, err := store.StepSearchItemsRestore(ctx); err != nil {
			t.Fatalf("step the restore: %v", err)
		}
		if err := store.Pool.QueryRow(ctx, `select coalesce(split_part(rebuild_cursor, ' ', 1) not in ('ask', 'comment'), false)
			from search_chunk_cutover where family = 'item'`).Scan(&passed); err != nil {
			t.Fatalf("read where the restore stands: %v", err)
		}
	}
	seedSearchItemsExec(t, store, "the wide comment rewritten", `update comments set body = body || ' again' where length(body) > 1000`)
	drainSearchItems(t, store)
	restoreUntilDone(t, ctx, store, 30)
	seedSearchItemsExec(t, store, "a wide ask after the restore", `insert into asks (issue_key, author, question) values ('SRCH-1', $1, $2)`,
		searchItemsBob, wideSpec("Ibex", 900))
	drainSearchItems(t, store)
	left := emptyRows(t, ctx, store)
	slices.Sort(left)
	if len(left) != 2 {
		t.Fatalf("after the restore the empty rows are %v, want the rewritten comment's and the new ask's", left)
	}
	if _, err := finalDrain(ctx, store, true); !errors.Is(err, ErrSearchItemsFinalDrainRefused) {
		t.Fatalf("the final drain while this release serves answered %v, want ErrSearchItemsFinalDrainRefused", err)
	}
	queued, err := finalDrain(ctx, store, false)
	if err != nil {
		t.Fatalf("run the final drain: %v", err)
	}
	empty := emptyRows(t, ctx, store)
	slices.Sort(empty)
	if queued != len(left) || !slices.Equal(empty, left) {
		t.Errorf("the final drain queued %d rows and left the empty rows %v; want %d queued and the rows %v still empty", queued, empty, len(left), left)
	}
	var queue []string
	if err := store.Pool.QueryRow(ctx, `select coalesce(array_agg(distinct kind || ' ' || item_id), '{}') from search_items_queue`).Scan(&queue); err != nil {
		t.Fatalf("read the queue: %v", err)
	}
	slices.Sort(queue)
	if !slices.Equal(queue, left) {
		t.Errorf("the queue names %v, want the empty rows %v", queue, left)
	}
	earlierWorker(t, ctx, store)
	requireRowsWhole(t, ctx, store, "after the earlier build's worker drains the queue")
	if got, want := mainsAnswers(t, ctx, store); got != want {
		t.Errorf("after the final drain the earlier build's readers answer %v, main's rows %v", got, want)
	}
}

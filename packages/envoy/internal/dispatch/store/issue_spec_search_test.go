package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// noEarlierBuild and anEarlierBuild stand in for processes.EarlierIssueSpecSearch, which this
// package cannot import.
func noEarlierBuild(context.Context, Queryer) (bool, error) { return false, nil }
func anEarlierBuild(context.Context, Queryer) (bool, error) { return true, nil }

func writeAllOwedIssueSearch(t *testing.T, ctx context.Context, store *Store) {
	t.Helper()
	for {
		written, more, err := store.WriteOwedIssueSearch(ctx)
		if err != nil {
			t.Fatalf("write the owed issue search: %v", err)
		}
		if written == 0 && !more {
			return
		}
	}
}

// seedSpecIssue is seedIssueWithSpec at the head's schema, whose projects name a default assignee.
func seedSpecIssue(t *testing.T, ctx context.Context, store *Store, number int, title, spec string) string {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')
		on conflict (key) do nothing`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	return seedIssueWithSpec(t, ctx, store, number, title, spec)
}

func owedParts(t *testing.T, ctx context.Context, store *Store, key string) string {
	t.Helper()
	var parts string
	if err := store.Pool.QueryRow(ctx,
		`select coalesce(string_agg(part, ',' order by part), '') from issue_search_owed where issue_key = $1`, key,
	).Scan(&parts); err != nil {
		t.Fatalf("read the owed parts of %s: %v", key, err)
	}
	return parts
}

// For a spec of any size under the bound, the head joined with the spec row is byte for byte the
// whole vector issue_search_vector writes, so a reader of a narrowed row reads what main reads; a
// spec within 16 KiB of the tsvector limit has no spec vector, and its issue keeps its row whole.
func TestAnIssuesHeadJoinedWithItsSpecVectorIsItsWholeVector(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	for _, spec := range []string{
		"",
		"the and of",
		"# Plan\n\nThe zebrafish migrates north; see **CORE-2** and `retry_budget`.",
		strings.Repeat("alpha beta gamma delta epsilon ", 2000),
	} {
		var equal bool
		if err := store.Pool.QueryRow(ctx, `select issue_head_vector('CORE-7', 'Zebra plan') || issue_spec_vector($1)
			= issue_search_vector('CORE-7', 'Zebra plan', $1)`, spec).Scan(&equal); err != nil {
			t.Fatalf("compare the joined vector of a spec of %d bytes: %v", len(spec), err)
		}
		if !equal {
			t.Errorf("head || spec vector differs from issue_search_vector for a spec of %d bytes", len(spec))
		}
	}
	var null bool
	if err := store.Pool.QueryRow(ctx, `select issue_spec_vector(string_agg(md5(g::text), ' ')) is null
		from generate_series(1, 60000) g`).Scan(&null); err != nil {
		t.Fatalf("read the spec vector of a spec near the limit: %v", err)
	}
	if !null {
		t.Error("a spec whose vector lies within 16 KiB of the tsvector limit has a spec vector; want null")
	}
}

// A spec version writes no issues row: it owes its issue the whole rewrite and the spec row, and the
// owed pass writes both from the newest spec, so the issue is found by its spec once the pass runs.
func TestASpecVersionOwesItsIssueAndThePassWritesItWholeBeforeTheCutover(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	key := seedSpecIssue(t, ctx, store, 1, "Plan", "The zebrafish migrates north.")
	if matchesIssue(t, ctx, store, key, "zebrafish") {
		t.Fatal("the spec version wrote the issue's vector in its own transaction; want it owed")
	}
	if parts := owedParts(t, ctx, store, key); parts != "issue,spec" {
		t.Fatalf("owed parts %q; want issue,spec", parts)
	}
	writeAllOwedIssueSearch(t, ctx, store)
	if !matchesIssue(t, ctx, store, key, "zebrafish") {
		t.Error("after the owed pass the issue is not found by its spec")
	}
	var whole, specRow bool
	if err := store.Pool.QueryRow(ctx, `select i.search = issue_search_vector(i.key, i.title, issue_embedding_spec(i.key)),
		s.search = issue_spec_vector(issue_embedding_spec(i.key))
		from issues i join issue_spec_search s on s.issue_key = i.key where i.key = $1`, key).Scan(&whole, &specRow); err != nil {
		t.Fatalf("read the written vectors of %s: %v", key, err)
	}
	if !whole || !specRow {
		t.Errorf("whole row written %t, spec row written %t; want both", whole, specRow)
	}
	if parts := owedParts(t, ctx, store, key); parts != "" {
		t.Errorf("owed parts %q after the pass; want none", parts)
	}
}

// The cutover waits for every process of an earlier build to leave; then the narrowing makes each
// whole row its head, and the effective vector stays the whole vector. A spec version after the
// cutover owes the spec row alone.
func TestTheCutoverWaitsForAnEarlierBuildThenTheNarrowingKeepsTheEffectiveVector(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	key := seedSpecIssue(t, ctx, store, 1, "Plan", "The zebrafish migrates north.")
	writeAllOwedIssueSearch(t, ctx, store)
	for step := 0; ; step++ {
		got, err := store.StepIssueSpecSearch(ctx, anEarlierBuild)
		if err != nil {
			t.Fatalf("step beside an earlier build: %v", err)
		}
		if got.Cut {
			t.Fatal("the cutover was set beside an earlier build")
		}
		if got.Waiting {
			break
		}
		if step > 100 {
			t.Fatal("the fill never finished")
		}
	}
	for step := 0; ; step++ {
		got, err := store.StepIssueSpecSearch(ctx, noEarlierBuild)
		if err != nil {
			t.Fatalf("step: %v", err)
		}
		if got.Done {
			break
		}
		if step > 100 {
			t.Fatal("the passes never finished")
		}
	}
	var head, effective bool
	if err := store.Pool.QueryRow(ctx, `select i.search = issue_head_vector(i.key, i.title),
		issue_search_effective(i.search, s.search) = issue_search_vector(i.key, i.title, issue_embedding_spec(i.key))
		from issues i join issue_spec_search s on s.issue_key = i.key where i.key = $1`, key).Scan(&head, &effective); err != nil {
		t.Fatalf("read the narrowed row of %s: %v", key, err)
	}
	if !head || !effective {
		t.Errorf("row narrowed %t, effective vector whole %t; want both", head, effective)
	}
	if _, err := store.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
		select id, 2, 'The axolotl stays.', '[]' from artifacts where issue_key = $1 and is_primary`, key); err != nil {
		t.Fatalf("write a second version: %v", err)
	}
	if parts := owedParts(t, ctx, store, key); parts != "spec" {
		t.Fatalf("owed parts after the cutover %q; want spec", parts)
	}
	writeAllOwedIssueSearch(t, ctx, store)
	var found bool
	if err := store.Pool.QueryRow(ctx, `select issue_search_effective(i.search, s.search) @@ 'axolotl'::tsquery
		from issues i join issue_spec_search s on s.issue_key = i.key where i.key = $1`, key).Scan(&found); err != nil {
		t.Fatalf("match the new spec of %s: %v", key, err)
	}
	if !found {
		t.Error("after the cutover the owed spec row does not hold the new spec")
	}
}

// A title write of an issue whose embeddings row holds a vector writes no embeddings row, which would
// enter the unchanged vector in both HNSW indexes again, and records the issue owed instead.
func TestATitleWriteOfAnIssueWithAVectorWritesNoEmbeddingsRowAndOwesTheIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	key := seedSpecIssue(t, ctx, store, 1, "Plan", "The zebrafish migrates north.")
	if _, err := store.Pool.Exec(ctx, `update embeddings set embedding = array_fill(0.01::real, array[1536])::vector
		where kind = 'issue' and id = $1`, key); err != nil {
		t.Fatalf("give %s's embeddings row a vector: %v", key, err)
	}
	var before string
	if err := store.Pool.QueryRow(ctx, `select xmin::text || ctid::text from embeddings where kind = 'issue' and id = $1`, key).Scan(&before); err != nil {
		t.Fatalf("read %s's embeddings row: %v", key, err)
	}
	if _, err := store.Pool.Exec(ctx, `delete from embeddings_issue_owed where issue_key = $1`, key); err != nil {
		t.Fatalf("clear %s's owed row: %v", key, err)
	}
	if _, err := store.Pool.Exec(ctx, `update issues set title = 'Plan B' where key = $1`, key); err != nil {
		t.Fatalf("write %s's title: %v", key, err)
	}
	var after string
	var owed bool
	if err := store.Pool.QueryRow(ctx, `select xmin::text || ctid::text,
		exists (select 1 from embeddings_issue_owed where issue_key = $1)
		from embeddings where kind = 'issue' and id = $1`, key).Scan(&after, &owed); err != nil {
		t.Fatalf("read %s's embeddings row after the title write: %v", key, err)
	}
	if after != before {
		t.Errorf("the title write rewrote the vector-bearing embeddings row (%s -> %s)", before, after)
	}
	if !owed {
		t.Error("the title write left the issue not owed its embedding")
	}
}

// stepIssueSpecSearchToDone runs the issue spec passes, with no earlier build in the fleet, until
// the narrowing is done.
func stepIssueSpecSearchToDone(t *testing.T, ctx context.Context, store *Store) {
	t.Helper()
	for step := 0; ; step++ {
		got, err := store.StepIssueSpecSearch(ctx, noEarlierBuild)
		if err != nil {
			t.Fatalf("step the issue spec passes: %v", err)
		}
		if got.Done {
			return
		}
		if step > 200 {
			t.Fatal("the issue spec passes never finished")
		}
	}
}

// A spec row goes with its issue (the foreign key's on delete cascade): no spec row outlives the
// issue it was written for.
func TestAnIssuesSpecRowIsDeletedWithItsIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	key := seedSpecIssue(t, ctx, store, 1, "Plan", "The zebrafish migrates north.")
	writeAllOwedIssueSearch(t, ctx, store)
	specRows := func() int {
		t.Helper()
		var rows int
		if err := store.Pool.QueryRow(ctx, `select count(*) from issue_spec_search where issue_key = $1`, key).Scan(&rows); err != nil {
			t.Fatalf("count %s's spec rows: %v", key, err)
		}
		return rows
	}
	if rows := specRows(); rows != 1 {
		t.Fatalf("%s has %d spec rows after the owed writes, want 1", key, rows)
	}
	// The issue's documents first: their foreign key does not cascade.
	for _, deleted := range []string{
		`delete from artifact_versions where artifact_id in (select id from artifacts where issue_key = $1)`,
		`delete from artifacts where issue_key = $1`,
		`delete from issues where key = $1`,
	} {
		if _, err := store.Pool.Exec(ctx, deleted, key); err != nil {
			t.Fatalf("delete %s and its documents: %v", key, err)
		}
	}
	if rows := specRows(); rows != 0 {
		t.Errorf("%s's spec row outlived its issue's delete: %d rows, want none", key, rows)
	}
}

// envoy-dispatch issue-search-widen's steps (StepIssueSearchWiden), after the cutover and the
// narrowing: a batch of its owed writes that dies (a trigger stalls it past the 5 s
// transaction_timeout, which ends its session) rolls back whole and leaves every issue narrowed and
// owed. A later run, as another process's would, resumes where the committed steps end and leaves
// every issue row its whole vector, which a build that reads issues.search alone matches by its
// spec's words; nothing owed; the cutover refused and clear, so no step cuts or narrows again; and
// the project's term snapshot cleared, so the next term pass counts the project in full.
func TestAWidenThatDiesMidBatchResumesAndLeavesEveryIssueWholeForTheBuildBefore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	words := map[string]string{}
	for n, word := range []string{"zebrafish", "axolotl", "narwhal"} {
		key := seedSpecIssue(t, ctx, store, n+1, fmt.Sprintf("Plan %d", n+1), "The "+word+" migrates north.")
		words[key] = word
	}
	writeAllOwedIssueSearch(t, ctx, store)
	stepIssueSpecSearchToDone(t, ctx, store)
	requireRows := func(stage, want string) {
		t.Helper()
		for key, word := range words {
			var narrowed, whole, found bool
			if err := store.Pool.QueryRow(ctx, `select search = issue_head_vector(key, title),
				search = issue_search_vector(key, title, issue_embedding_spec(key)), search @@ to_tsquery('english', $2)
				from issues where key = $1`, key, word).Scan(&narrowed, &whole, &found); err != nil {
				t.Fatalf("%s: read %s's row: %v", stage, key, err)
			}
			if want == "narrowed" && (!narrowed || found) || want == "whole" && (!whole || !found) {
				t.Fatalf("%s: %s's row is its head %t, its whole vector %t, matched by its spec's word %t; want it %s",
					stage, key, narrowed, whole, found, want)
			}
		}
	}
	requireRows("after the narrowing", "narrowed")
	if _, err := store.Pool.Exec(ctx, `insert into search_term_totals (project_key, items, refreshed_at, snapshot, snapshot_at)
		values ('CORE', 3, now(), pg_current_snapshot(), now())
		on conflict (project_key) do update set snapshot = excluded.snapshot, snapshot_at = excluded.snapshot_at`); err != nil {
		t.Fatalf("give the project a term snapshot: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `create function widen_test_stall() returns trigger language plpgsql as $$
		begin perform pg_sleep(6); return new; end $$;
		create trigger widen_test_stall before update of search on issues for each row when (new.key = 'CORE-2')
		execute function widen_test_stall()`); err != nil {
		t.Fatalf("install the stall: %v", err)
	}
	if step, err := store.StepIssueSearchWiden(ctx); err != nil || !step.Refused {
		t.Fatalf("the widen's first step = %+v, %v; want the cutover refused", step, err)
	}
	if step, err := store.StepIssueSearchWiden(ctx); err != nil || step.Owed != len(words) {
		t.Fatalf("the widen's second step = %+v, %v; want the %d narrowed issues owed", step, err, len(words))
	}
	if step, err := store.StepIssueSearchWiden(ctx); err != nil || step.Owed != 0 || step.Written != 0 {
		t.Fatalf("the widen's third step = %+v, %v; want the owing pass's end", step, err)
	}
	if step, err := store.StepIssueSearchWiden(ctx); err == nil {
		t.Fatalf("the stalled batch of the owed writes answered %+v; want it ended at the 5 s transaction_timeout", step)
	}
	requireRows("after the batch died", "narrowed")
	for key := range words {
		if parts := owedParts(t, ctx, store, key); parts != "issue" {
			t.Fatalf("after the batch died %s owes %q; want its whole vector", key, parts)
		}
	}
	if _, err := store.Pool.Exec(ctx, `drop trigger widen_test_stall on issues`); err != nil {
		t.Fatalf("drop the stall: %v", err)
	}
	for step := 0; ; step++ {
		got, err := store.StepIssueSearchWiden(ctx)
		if err != nil && !errors.Is(err, ErrIssueSpecSearchBusy) {
			t.Fatalf("resume the widen: %v", err)
		}
		if got.Refused || got.Owed > 0 {
			t.Fatalf("the resumed widen's step %d = %+v; want it to resume at the owed writes", step, got)
		}
		if got.Done {
			break
		}
		if step > 100 {
			t.Fatal("the resumed widen never finished")
		}
	}
	requireRows("after the widen", "whole")
	var owed, cut, refused, cleared bool
	if err := store.Pool.QueryRow(ctx, `select exists (select from issue_search_owed), s.cut_at is not null,
		s.cut_refused_at is not null, (select snapshot is null from search_term_totals where project_key = 'CORE')
		from issue_spec_search_state s`).Scan(&owed, &cut, &refused, &cleared); err != nil {
		t.Fatalf("read the widen's end: %v", err)
	}
	if owed || cut || !refused || !cleared {
		t.Errorf("after the widen: owed rows %t, cutover set %t, refused %t, term snapshot cleared %t; want none owed, refused and clear, cleared",
			owed, cut, refused, cleared)
	}
	if got, err := store.StepIssueSpecSearch(ctx, noEarlierBuild); err != nil || got.Cut || !got.Waiting {
		t.Errorf("a step of the passes after the widen = %+v, %v; want it waiting on the refusal", got, err)
	}
}

// seedUnfilledIssues seeds n issues with specs as issues stored before migration 20261220105300
// are: each row whole, as a spec save wrote it then, no spec row and nothing owed, which the fill
// finds. It answers the keys.
func seedUnfilledIssues(t *testing.T, ctx context.Context, store *Store, n int) []string {
	t.Helper()
	var keys []string
	for i := 1; i <= n; i++ {
		keys = append(keys, seedSpecIssue(t, ctx, store, i, fmt.Sprintf("Plan %d", i), fmt.Sprintf("The zebrafish %d migrates north.", i)))
	}
	if _, err := store.Pool.Exec(ctx, `update issues set search = issue_search_vector(key, title, issue_embedding_spec(key))
		where key = any($1)`, keys); err != nil {
		t.Fatalf("write the rows whole: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `delete from issue_search_owed`); err != nil {
		t.Fatalf("clear the owed rows: %v", err)
	}
	return keys
}

// stallWrites makes every write of table that fires its row trigger for key sleep 6 s, past the
// passes' 5 s transaction_timeout, which ends the batch's session: a process killed inside the
// batch. It answers the drop of the trigger.
func stallWrites(t *testing.T, ctx context.Context, store *Store, table, event, key string) func() {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, `create or replace function pass_test_stall() returns trigger language plpgsql as $$
		begin perform pg_sleep(6); return new; end $$`); err != nil {
		t.Fatalf("create the stall: %v", err)
	}
	keyColumn := map[string]string{"issues": "key", "issue_spec_search": "issue_key"}[table]
	if _, err := store.Pool.Exec(ctx, `create trigger pass_test_stall before `+event+` on `+table+` for each row
		when (new.`+keyColumn+` = '`+key+`') execute function pass_test_stall()`); err != nil {
		t.Fatalf("install the stall on %s: %v", table, err)
	}
	return func() {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, `drop trigger pass_test_stall on `+table); err != nil {
			t.Fatalf("drop the stall on %s: %v", table, err)
		}
	}
}

// A fill batch and a narrowing batch that die inside their transaction (stallWrites) roll back with
// their cursor: no spec row and no narrowed row of the batch is left, and the cursor is where it
// stood. The next steps, as another process's would, resume at the committed cursor, and leave every
// spec row its issue's spec vector and every row narrowed with its effective vector whole.
func TestTheFillAndTheNarrowingThatDieMidBatchResumeAtTheirCommittedCursors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	keys := seedUnfilledIssues(t, ctx, store, 3)
	cursors := func() (fill, narrow string, specRows, narrowed int) {
		t.Helper()
		if err := store.Pool.QueryRow(ctx, `select fill_cursor, narrow_cursor, (select count(*) from issue_spec_search),
			(select count(*) from issues where not issue_search_whole(search)) from issue_spec_search_state`).Scan(&fill, &narrow, &specRows, &narrowed); err != nil {
			t.Fatalf("read the cursors: %v", err)
		}
		return
	}
	unstall := stallWrites(t, ctx, store, "issue_spec_search", "insert", keys[1])
	if got, err := store.StepIssueSpecSearch(ctx, noEarlierBuild); err == nil {
		t.Fatalf("the stalled fill batch answered %+v; want it ended at the 5 s transaction_timeout", got)
	}
	if fill, _, specRows, _ := cursors(); fill != "" || specRows != 0 {
		t.Fatalf("after the fill batch died the fill cursor is %q and %d spec rows stand; want the cursor unmoved and none", fill, specRows)
	}
	unstall()
	for step := 0; ; step++ {
		got, err := store.StepIssueSpecSearch(ctx, noEarlierBuild)
		if err != nil {
			t.Fatalf("resume the fill: %v", err)
		}
		if got.Cut {
			break
		}
		if step > 100 {
			t.Fatal("the resumed fill never reached the cutover")
		}
	}
	var equal int
	if err := store.Pool.QueryRow(ctx, `select count(*) from issue_spec_search s
		where s.search = issue_spec_vector(issue_embedding_spec(s.issue_key))`).Scan(&equal); err != nil {
		t.Fatalf("compare the spec rows: %v", err)
	}
	if fill, _, specRows, _ := cursors(); fill != keys[len(keys)-1] || specRows != len(keys) || equal != len(keys) {
		t.Fatalf("after the resumed fill the cursor is %q with %d spec rows, %d equal to their spec vector; want %q and %d of each",
			fill, specRows, equal, keys[len(keys)-1], len(keys))
	}
	unstall = stallWrites(t, ctx, store, "issues", "update of search", keys[1])
	if got, err := store.StepIssueSpecSearch(ctx, noEarlierBuild); err == nil {
		t.Fatalf("the stalled narrowing batch answered %+v; want it ended at the 5 s transaction_timeout", got)
	}
	if _, narrow, _, narrowed := cursors(); narrow != "" || narrowed != 0 {
		t.Fatalf("after the narrowing batch died the narrowing cursor is %q and %d rows are narrowed; want the cursor unmoved and none", narrow, narrowed)
	}
	unstall()
	stepIssueSpecSearchToDone(t, ctx, store)
	var effective int
	if err := store.Pool.QueryRow(ctx, `select count(*) from issues i join issue_spec_search s on s.issue_key = i.key
		where issue_search_effective(i.search, s.search) = issue_search_vector(i.key, i.title, issue_embedding_spec(i.key))`).Scan(&effective); err != nil {
		t.Fatalf("compare the effective vectors: %v", err)
	}
	if _, narrow, _, narrowed := cursors(); narrow != keys[len(keys)-1] || narrowed != len(keys) || effective != len(keys) {
		t.Fatalf("after the resumed narrowing the cursor is %q with %d rows narrowed, %d whole in effect; want %q and %d of each",
			narrow, narrowed, effective, keys[len(keys)-1], len(keys))
	}
}

// A fill batch tries each issue's owner lock and never waits: an issue whose owner a writer holds
// (here a transaction holding it as a spec save holds it, store.TryLockOwners) is left in the fill's
// retry list while the batch writes the rest, and the next batch once the writer lets go writes it
// first.
func TestAFillBatchLeavesAnIssueAWriterHoldsInItsRetryList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	keys := seedUnfilledIssues(t, ctx, store, 3)
	writer, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writer: %v", err)
	}
	defer writer.Rollback(ctx)
	if taken, err := TryLockOwners(ctx, writer, IssueOwner(keys[1])); err != nil || len(taken) != 1 {
		t.Fatalf("hold %s's owner: %v, %v", keys[1], taken, err)
	}
	got, err := store.StepIssueSpecSearch(ctx, noEarlierBuild)
	if err != nil || got.Filled != 2 || got.Skipped != 1 {
		t.Fatalf("the fill batch beside the held owner = %+v, %v; want 2 filled and %s skipped", got, err, keys[1])
	}
	var retry []string
	if err := store.Pool.QueryRow(ctx, `select fill_retry from issue_spec_search_state`).Scan(&retry); err != nil {
		t.Fatalf("read the retry list: %v", err)
	}
	if len(retry) != 1 || retry[0] != keys[1] {
		t.Fatalf("the fill's retry list is %v; want [%s]", retry, keys[1])
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatalf("release the owner: %v", err)
	}
	got, err = store.StepIssueSpecSearch(ctx, noEarlierBuild)
	if err != nil || got.Filled != 1 || got.Skipped != 0 {
		t.Fatalf("the fill batch once the owner was free = %+v, %v; want %s filled", got, err, keys[1])
	}
	var specRows int
	if err := store.Pool.QueryRow(ctx, `select count(*) from issue_spec_search`).Scan(&specRows); err != nil || specRows != len(keys) {
		t.Fatalf("%d spec rows stand (%v); want %d", specRows, err, len(keys))
	}
}

// statementBuffers runs statement under EXPLAIN (ANALYZE, BUFFERS) and answers the shared buffers
// it touched, read or hit.
func statementBuffers(t *testing.T, ctx context.Context, store *Store, statement string, args ...any) int64 {
	t.Helper()
	var raw []byte
	if err := store.Pool.QueryRow(ctx, `explain (analyze, buffers, format json) `+statement, args...).Scan(&raw); err != nil {
		t.Fatalf("explain %s: %v", statement, err)
	}
	var plans []struct {
		Plan struct {
			Hit  int64 `json:"Shared Hit Blocks"`
			Read int64 `json:"Shared Read Blocks"`
		} `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("read the plan of %s: %v (%d plans)", statement, err, len(plans))
	}
	return plans[0].Plan.Hit + plans[0].Plan.Read
}

// A fill batch costs each of its candidates by the stored size of its newest spec version's vector,
// read from the TOAST pointer: the candidates of issues whose specs hold 10,000 words touch no more
// buffers than those of issues with a one-word spec. A lexeme count reads every TOAST page of every
// candidate's vector, thousands of cold reads for a batch that writes a few issues.
func TestAFillBatchCostsItsCandidatesWithoutReadingTheirSpecVectors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	var large strings.Builder
	for i := range 10000 {
		fmt.Fprintf(&large, "w%dx ", i)
	}
	var small, wide []string
	for i := 1; i <= 4; i++ {
		small = append(small, seedSpecIssue(t, ctx, store, i, fmt.Sprintf("Plan %d", i), "zebrafish"))
		wide = append(wide, seedSpecIssue(t, ctx, store, i+4, fmt.Sprintf("Plan %d", i+4), large.String()))
	}
	var last string
	if err := store.Pool.QueryRow(ctx, `select max(key) from issues`).Scan(&last); err != nil {
		t.Fatalf("read the last key: %v", err)
	}
	smallBuffers := statementBuffers(t, ctx, store, issueSpecFillCandidates, small, last, issueSpecSearchCandidates)
	wideBuffers := statementBuffers(t, ctx, store, issueSpecFillCandidates, wide, last, issueSpecSearchCandidates)
	if wideBuffers > smallBuffers+8 {
		t.Errorf("the fill's candidates of 4 issues with 10,000-word specs touched %d buffers, of 4 with one-word specs %d; want no more than a few index pages apart",
			wideBuffers, smallBuffers)
	}
}

// coldReadMS is the time of one 8 KiB read on the storage the 5 s rule is measured against: the
// recipe's storage screen admits a node at 0.687 ms a read or slower.
const coldReadMS = 0.687

// titleWriteBuffers answers the shared buffers the title write the PATCH makes
// (api/issue_patch.go) touched, the index entries it enters included.
func titleWriteBuffers(t *testing.T, ctx context.Context, store *Store, key, title string) int64 {
	t.Helper()
	return statementBuffers(t, ctx, store,
		`update issues set title = $2, updated_at = greatest(updated_at, clock_timestamp()) where key = $1`, key, title)
}

// The title write of an issue whose spec holds 15,000 words, once the cutover is set and the row
// narrowed, enters only its key's and title's lexemes in issues_search: counting every buffer the
// statement touches as a cold read at coldReadMS, it stays under the 5 s rule. A whole row entered
// one issues_search entry for each of the spec's words, a buffer access or more each.
func TestATitleWriteOfAnIssueWithALargeSpecStaysUnderTheColdBoundOnceNarrowed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	var spec strings.Builder
	for i := range 15000 {
		fmt.Fprintf(&spec, "w%dx ", i)
	}
	key := seedSpecIssue(t, ctx, store, 1, "Plan", spec.String())
	writeAllOwedIssueSearch(t, ctx, store)
	stepIssueSpecSearchToDone(t, ctx, store)
	touched := titleWriteBuffers(t, ctx, store, key, "Plan B")
	if bound := float64(touched) * coldReadMS; bound >= 5000 {
		t.Errorf("the title write of a narrowed issue with a 15,000-word spec touched %d buffers, %.0f ms at %.3f ms a cold read; want under 5,000 ms",
			touched, bound, coldReadMS)
	} else {
		t.Logf("the title write touched %d buffers, at most %.0f ms cold", touched, bound)
	}
}

package store

import (
	"context"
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
	if _, err := store.Pool.Exec(ctx, `delete from issues where key = $1`, key); err != nil {
		t.Fatalf("delete %s: %v", key, err)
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

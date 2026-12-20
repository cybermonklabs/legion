package store

import (
	"context"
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
	key := seedIssueWithSpec(t, ctx, store, 1, "Plan", "The zebrafish migrates north.")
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
	key := seedIssueWithSpec(t, ctx, store, 1, "Plan", "The zebrafish migrates north.")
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
	key := seedIssueWithSpec(t, ctx, store, 1, "Plan", "The zebrafish migrates north.")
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

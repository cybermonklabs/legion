package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// noEarlierBuild and anEarlierBuild stand in for processes.EarlierIssueSpecSearch, and
// noIssueSpecSearchProcess and anIssueSpecSearchProcess for processes.IssueSpecSearchInFleet,
// which this package cannot import.
func noEarlierBuild(context.Context, Queryer) (bool, error)           { return false, nil }
func anEarlierBuild(context.Context, Queryer) (bool, error)           { return true, nil }
func noIssueSpecSearchProcess(context.Context, Queryer) (bool, error) { return false, nil }
func anIssueSpecSearchProcess(context.Context, Queryer) (bool, error) { return true, nil }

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

// A spec version below a newer version that holds its text as a delta (a delta row: its markdown
// null, its form row naming its text form) is not the newest document version, so it owes its
// issue nothing, as a version below a newer whole one owes nothing; a version above both is the
// newest, owes the issue and its spec, and writes no issues row in its own transaction.
func TestASpecVersionBelowANewerDeltaVersionOwesItsIssueNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	key := seedSpecIssue(t, ctx, store, 1, "Plan", "The zebrafish migrates north.")
	if _, err := store.Pool.Exec(ctx, `delete from issue_search_owed where issue_key = $1`, key); err != nil {
		t.Fatalf("clear the owed rows of %s's first version: %v", key, err)
	}
	if _, err := store.Pool.Exec(ctx, `
		with delta as (
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select a.id, 3, null, '[]' from artifacts a where a.issue_key = $1 and a.is_primary
			returning id)
		insert into artifact_version_forms (version_id, text_form, delta_base, delta, text_sha256, text_length)
		select id, 2, 4, '[]'::jsonb, sha256('x'::bytea), 1 from delta`, key); err != nil {
		t.Fatalf("store version 3 of %s as a delta row: %v", key, err)
	}
	saveNumberedSpecVersion(t, ctx, store, key, 2, "The quagga grazes south.")
	if parts := owedParts(t, ctx, store, key); parts != "" {
		t.Fatalf("a version below a newer delta version owes %q; want nothing", parts)
	}
	saveNumberedSpecVersion(t, ctx, store, key, 4, "The quokka nests east.")
	if parts := owedParts(t, ctx, store, key); parts != "issue,spec" {
		t.Errorf("the newest version owes %q; want issue,spec", parts)
	}
	if matchesIssue(t, ctx, store, key, "quokka") {
		t.Error("the newest version wrote the issue's vector in its own transaction; want it owed")
	}
}

// saveNumberedSpecVersion stores markdown as version number of key's spec.
func saveNumberedSpecVersion(t *testing.T, ctx context.Context, store *Store, key string, number int, markdown string) {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
		select a.id, $2, $3, '[]' from artifacts a where a.issue_key = $1 and a.is_primary`, key, number, markdown); err != nil {
		t.Fatalf("save version %d of %s's spec: %v", number, key, err)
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

// saveSpecVersion writes the next version of key's primary document, as a spec save does.
func saveSpecVersion(t *testing.T, ctx context.Context, store *Store, key, markdown string) {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
		select a.id, (select max(v.number) + 1 from artifact_versions v where v.artifact_id = a.id), $2, '[]'
		from artifacts a where a.issue_key = $1 and a.is_primary`, key, markdown); err != nil {
		t.Fatalf("save a spec version of %s: %v", key, err)
	}
}

// wideSpec is a spec of n distinct words after the sentence lead, each a lexeme of its own.
func wideSpec(lead string, n int) string {
	var spec strings.Builder
	spec.WriteString(lead)
	for i := range n {
		fmt.Fprintf(&spec, " w%dx", i)
	}
	return spec.String()
}

// issueRowShape reads whether key's row is its head, and whether its effective vector is its whole
// vector from its current title and newest spec with its spec row marked narrowed before the
// cutover.
func issueRowShape(t *testing.T, ctx context.Context, store *Store, key string) (head, effective, marked bool) {
	t.Helper()
	if err := store.Pool.QueryRow(ctx, `select i.search = issue_head_vector(i.key, i.title),
		issue_search_effective(i.search, s.search) = issue_search_vector(i.key, i.title, issue_embedding_spec(i.key)),
		coalesce(s.narrowed_before_cut, false)
		from issues i left join issue_spec_search s on s.issue_key = i.key where i.key = $1`, key).Scan(&head, &effective, &marked); err != nil {
		t.Fatalf("read %s's row: %v", key, err)
	}
	return head, effective, marked
}

// The single-row bound the issues trigger reads is the one the passes are measured by.
func TestTheIssuesTriggerReadsTheSingleRowBoundThePassesUse(t *testing.T) {
	t.Parallel()
	var bound int
	if err := openTestStore(t).Pool.QueryRow(context.Background(), `select issue_search_whole_rewrite_bound()`).Scan(&bound); err != nil {
		t.Fatalf("read the trigger's bound: %v", err)
	}
	if bound != IssueSearchWholeRewriteBound {
		t.Errorf("issue_search_whole_rewrite_bound() = %d; want IssueSearchWholeRewriteBound, %d", bound, IssueSearchWholeRewriteBound)
	}
}

// Before the cutover no write of an issue enters a whole vector over the single-row bound: the owed
// write of a spec version that passes it narrows the row (its spec row, marked narrowed before the
// cutover, and its head) where an issue within the bound is rewritten whole; a title write of a
// narrowed row, a later spec version of it within the bound, and a title write after that keep the
// head, as the row stays narrowed until the cutover; and a title write of a whole row whose newest
// spec passes the bound, before the owed write has run, writes the head too. The effective vector of
// each is its whole vector, and the cutover settles them as it does every row.
func TestBeforeTheCutoverAnIssueOverTheSingleRowBoundIsNarrowedAndKeepsItsHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	const earlier = "The zebrafish migrates north."
	within := seedSpecIssue(t, ctx, store, 1, "Plan", earlier)
	wide := seedSpecIssue(t, ctx, store, 2, "Survey", earlier)
	late := seedSpecIssue(t, ctx, store, 3, "Tide", earlier)
	writeAllOwedIssueSearch(t, ctx, store)
	saveSpecVersion(t, ctx, store, wide, wideSpec("The quokka arrives.", IssueSearchWholeRewriteBound))
	saveSpecVersion(t, ctx, store, within, "The quokka arrives.")
	writeAllOwedIssueSearch(t, ctx, store)
	if head, effective, marked := issueRowShape(t, ctx, store, wide); !head || !effective || !marked {
		t.Errorf("the owed write of %s's spec over the bound left its row its head %t, its effective vector whole %t, marked narrowed %t; want all three",
			wide, head, effective, marked)
	}
	if head, effective, _ := issueRowShape(t, ctx, store, within); head || !effective {
		t.Errorf("the owed write of %s's spec within the bound left its row its head %t, whole %t; want it whole", within, head, effective)
	}
	if _, err := store.Pool.Exec(ctx, `update issues set title = 'Survey kiwi' where key = $1`, wide); err != nil {
		t.Fatalf("write %s's title: %v", wide, err)
	}
	if head, effective, _ := issueRowShape(t, ctx, store, wide); !head || !effective {
		t.Errorf("a title write of the narrowed %s left its row its head %t, its effective vector whole %t; want the head kept", wide, head, effective)
	}
	saveSpecVersion(t, ctx, store, wide, "The okapi hides.")
	writeAllOwedIssueSearch(t, ctx, store)
	if head, effective, marked := issueRowShape(t, ctx, store, wide); !head || !effective || !marked {
		t.Errorf("the owed write of a spec version within the bound of the narrowed %s left its row its head %t, its effective vector whole %t, marked narrowed %t; want all three",
			wide, head, effective, marked)
	}
	if _, err := store.Pool.Exec(ctx, `update issues set title = 'Survey kiwi drawer' where key = $1`, wide); err != nil {
		t.Fatalf("write %s's title: %v", wide, err)
	}
	if head, effective, _ := issueRowShape(t, ctx, store, wide); !head || !effective {
		t.Errorf("a title write of the narrowed %s, its spec now within the bound, left its row its head %t, its effective vector whole %t; want the head kept",
			wide, head, effective)
	}
	saveSpecVersion(t, ctx, store, late, wideSpec("The ibis wades.", IssueSearchWholeRewriteBound))
	if _, err := store.Pool.Exec(ctx, `update issues set title = 'Tide ibis' where key = $1`, late); err != nil {
		t.Fatalf("write %s's title: %v", late, err)
	}
	if head, _, _ := issueRowShape(t, ctx, store, late); !head {
		t.Errorf("a title write of %s, whose newest spec passes the bound and is still owed, wrote its whole vector; want its head", late)
	}
	writeAllOwedIssueSearch(t, ctx, store)
	if head, effective, marked := issueRowShape(t, ctx, store, late); !head || !effective || !marked {
		t.Errorf("after its owed write %s's row is its head %t, its effective vector whole %t, marked narrowed %t; want all three", late, head, effective, marked)
	}
	stepIssueSpecSearchToDone(t, ctx, store)
	writeAllOwedIssueSearch(t, ctx, store)
	for _, key := range []string{wide, late} {
		if head, effective, _ := issueRowShape(t, ctx, store, key); !head || !effective || owedParts(t, ctx, store, key) != "" {
			t.Errorf("after the cutover %s's row is its head %t, its effective vector whole %t, owed %q; want both and nothing owed",
				key, head, effective, owedParts(t, ctx, store, key))
		}
	}
}

// narrowWideAtBoot runs the boot's narrowing as api.NarrowWideIssueSearchAtBoot does, batch by
// batch, a batch that met a held row again, and answers the first error of another kind.
func narrowWideAtBoot(t *testing.T, ctx context.Context, store *Store) (int, error) {
	t.Helper()
	batches, err := store.WideIssueSearchBatches(ctx)
	if err != nil {
		t.Fatalf("read the boot's batches: %v", err)
	}
	narrowed := 0
	for _, keys := range batches {
		for {
			n, err := store.NarrowWideIssueSearch(ctx, keys)
			if errors.Is(err, ErrIssueSpecSearchBusy) {
				continue
			}
			if err != nil {
				return narrowed, err
			}
			narrowed += n
			break
		}
	}
	return narrowed, nil
}

// seedWideIssues seeds an issue per word count with a spec of that many distinct words, each row
// stored whole as a release before 20261221032447 wrote it, no spec row and nothing owed.
func seedWideIssues(t *testing.T, ctx context.Context, store *Store, words ...int) []string {
	t.Helper()
	var keys []string
	for n, count := range words {
		keys = append(keys, seedSpecIssue(t, ctx, store, n+1, fmt.Sprintf("Plan %d", n+1), wideSpec(fmt.Sprintf("The quokka %d arrives.", n+1), count)))
	}
	for _, statement := range []string{
		`update issues set search = issue_search_vector(key, title, issue_embedding_spec(key)) where key = any($1)`,
		`delete from issue_search_owed where issue_key = any($1)`,
		`delete from issue_spec_search where issue_key = any($1)`,
	} {
		if _, err := store.Pool.Exec(ctx, statement, keys); err != nil {
			t.Fatalf("store the rows as the release before left them: %v", err)
		}
	}
	return keys
}

// The boot narrows each issue row stored with more lexemes than the single-row bound, widest first,
// each judged by its stored bytes before its vector is read, and leaves a row within the bound
// whole. A batch that dies inside its transaction (stallWrites: past the 5 s transaction_timeout)
// rolls back, and the next boot narrows what it left without writing again a row the first one
// narrowed.
func TestTheBootNarrowsEveryIssueRowOverTheSingleRowBoundAndResumesWhereItDied(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	keys := seedWideIssues(t, ctx, store, IssueSearchWholeRewriteBound+900, IssueSearchWholeRewriteBound+600,
		IssueSearchWholeRewriteBound+300, 1500)
	wide, last, within := keys[:3], keys[2], keys[3]
	var bytes []int64
	if err := store.Pool.QueryRow(ctx, `select array_agg(pg_column_size(search)::bigint order by key) from issues where key = any($1)`,
		wide).Scan(&bytes); err != nil {
		t.Fatalf("read the wide rows' stored bytes: %v", err)
	}
	for _, b := range bytes {
		if b <= issueSearchWideBytes {
			t.Fatalf("a row over the bound is stored in %d bytes, within the %d the boot reads as narrow", b, issueSearchWideBytes)
		}
	}
	batches, err := store.WideIssueSearchBatches(ctx)
	if err != nil {
		t.Fatalf("read the boot's batches: %v", err)
	}
	if len(batches) < 2 || batches[0][0] != wide[0] {
		t.Fatalf("the boot's batches = %v; want %s, the widest, first", batches, wide[0])
	}
	unstall := stallWrites(t, ctx, store, "issues", "update of search", last)
	if _, err := narrowWideAtBoot(t, ctx, store); err == nil {
		t.Fatalf("the boot whose batch of %s stalled ended without an error; want that batch ended at the 5 s transaction_timeout", last)
	}
	unstall()
	first := map[string]string{}
	for _, key := range wide {
		var head bool
		var xmin string
		if err := store.Pool.QueryRow(ctx, `select search = issue_head_vector(key, title), xmin::text from issues where key = $1`,
			key).Scan(&head, &xmin); err != nil {
			t.Fatalf("read %s's row: %v", key, err)
		}
		if head {
			first[key] = xmin
		}
	}
	if _, died := first[last]; died || len(first) == 0 {
		t.Fatalf("after the boot that died the narrowed rows are %v; want the widest narrowed and %s, whose batch died, whole", first, last)
	}
	if _, err := narrowWideAtBoot(t, ctx, store); err != nil {
		t.Fatalf("the next boot's narrowing: %v", err)
	}
	for _, key := range wide {
		if head, effective, marked := issueRowShape(t, ctx, store, key); !head || !effective || !marked {
			t.Errorf("after the boot %s's row is its head %t, its effective vector whole %t, marked narrowed %t; want all three", key, head, effective, marked)
		}
	}
	for key, xmin := range first {
		var again string
		if err := store.Pool.QueryRow(ctx, `select xmin::text from issues where key = $1`, key).Scan(&again); err != nil || again != xmin {
			t.Errorf("%s, which the first boot narrowed, was written again by the next (xmin %s, then %s, %v)", key, xmin, again, err)
		}
	}
	if head, effective, _ := issueRowShape(t, ctx, store, within); head || !effective {
		t.Errorf("after the boot %s, within the bound, is its head %t, whole %t; want it whole", within, head, effective)
	}
}

// A build before 20261221032447 that drains the search table's queue while an issue is narrowed
// before the cutover writes the issue's row from issues.search alone, without the spec's words. The
// cutover queues each issue narrowed before it again, so this build's drain writes its row from the
// effective vector, main's whole vector, and a search finds it by a word of its spec alone.
func TestTheCutoverQueuesAnIssueNarrowedBeforeItForItsSearchRowAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	key := seedWideIssues(t, ctx, store, IssueSearchWholeRewriteBound+100)[0]
	if _, err := narrowWideAtBoot(t, ctx, store); err != nil {
		t.Fatalf("the boot's narrowing: %v", err)
	}
	drain := func() {
		t.Helper()
		for {
			_, more, err := store.DrainSearchItemsQueue(ctx, versions.HeadForm)
			if err != nil {
				t.Fatalf("drain the search table's queue: %v", err)
			}
			if !more {
				return
			}
		}
	}
	drain()
	if _, err := store.Pool.Exec(ctx, `update search_items t set search = i.search from issues i
		where t.kind = 'issue' and t.id = i.key and i.key = $1`, key); err != nil {
		t.Fatalf("write %s's search row as a build before this one drains it: %v", key, err)
	}
	found := func() bool {
		t.Helper()
		var found bool
		if err := store.Pool.QueryRow(ctx, `select exists (select from search_items where kind = 'issue' and id = $1
			and search @@ to_tsquery('english', 'quokka'))`, key).Scan(&found); err != nil {
			t.Fatalf("search for %s's spec word: %v", key, err)
		}
		return found
	}
	if found() {
		t.Fatalf("the earlier build's row of %s holds its spec's word; want the head alone", key)
	}
	stepIssueSpecSearchToDone(t, ctx, store)
	drain()
	var mains bool
	if err := store.Pool.QueryRow(ctx, `select t.search = issue_search_vector(i.key, i.title, issue_embedding_spec(i.key))
		from search_items t join issues i on i.key = t.id where t.kind = 'issue' and t.id = $1`, key).Scan(&mains); err != nil {
		t.Fatalf("read %s's search row: %v", key, err)
	}
	if !found() || !mains {
		t.Errorf("after the cutover a search for %s's spec word finds it %t, its row's vector is main's whole vector %t; want both", key, found(), mains)
	}
}

// issue-search-widen refuses each step while a process of a build that reads the issue spec table
// serves, which would write a wide row whole into the rebuilt column, and changes nothing.
func TestTheWidenRefusesWhileAProcessOfThisBuildServes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	seedSpecIssue(t, ctx, store, 1, "Plan", "The zebrafish migrates north.")
	writeAllOwedIssueSearch(t, ctx, store)
	got, err := store.StepIssueSearchWiden(ctx, anIssueSpecSearchProcess)
	if !errors.Is(err, ErrIssueSearchWidenServing) {
		t.Errorf("a widen step beside a serving process of this build answered %+v, %v; want ErrIssueSearchWidenServing", got, err)
	}
	var started bool
	if err := store.Pool.QueryRow(ctx, `select widen_started_at is not null from issue_spec_search_state`).Scan(&started); err != nil || started {
		t.Errorf("after the refused step the widen started %t (%v); want nothing changed", started, err)
	}
}

// stepIssueSearchWiden runs widen steps until until answers true for one, failing on any error but
// a held lock's.
func stepIssueSearchWiden(t *testing.T, ctx context.Context, store *Store, what string, until func(IssueSearchWidenStep) bool) IssueSearchWidenStep {
	t.Helper()
	for step := 0; ; step++ {
		got, err := store.StepIssueSearchWiden(ctx, noIssueSpecSearchProcess)
		if err != nil && !errors.Is(err, ErrIssueSpecSearchBusy) {
			t.Fatalf("%s: widen step %d: %v", what, step, err)
		}
		if err == nil && until(got) {
			return got
		}
		if step > 200 {
			t.Fatalf("%s never came", what)
		}
	}
}

// widenRebuilt reads the widen's cursor and the xmin of each issue row whose search_whole is set.
func widenRebuilt(t *testing.T, ctx context.Context, store *Store) (string, map[string]string) {
	t.Helper()
	var cursor string
	if err := store.Pool.QueryRow(ctx, `select widen_cursor from issue_spec_search_state`).Scan(&cursor); err != nil {
		t.Fatalf("read the widen's cursor: %v", err)
	}
	rows, err := store.Pool.Query(ctx, `select key, xmin::text from issues where search_whole is not null`)
	if err != nil {
		t.Fatalf("read the rebuilt rows: %v", err)
	}
	defer rows.Close()
	rebuilt := map[string]string{}
	for rows.Next() {
		var key, xmin string
		if err := rows.Scan(&key, &xmin); err != nil {
			t.Fatalf("read a rebuilt row: %v", err)
		}
		rebuilt[key] = xmin
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rebuilt rows: %v", err)
	}
	return cursor, rebuilt
}

// A rebuild batch of issue-search-widen that dies inside its transaction (stallWrites: past the 5 s
// transaction_timeout, which ends its session) rolls back with its cursor, where the batch before it
// left it. The next steps, as another process's would, resume at that cursor: no issue the first
// batch rebuilt is written again, and every issue's search_whole is its whole vector.
func TestARebuildKilledMidBatchResumesAtItsCursor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	for n := 1; n <= issueSpecSearchCandidates+6; n++ {
		seedSpecIssue(t, ctx, store, n, fmt.Sprintf("Plan %d", n), fmt.Sprintf("The zebrafish %d migrates north.", n))
	}
	writeAllOwedIssueSearch(t, ctx, store)
	stepIssueSpecSearchToDone(t, ctx, store)
	var keys []string
	if err := store.Pool.QueryRow(ctx, `select array_agg(key order by key) from issues`).Scan(&keys); err != nil {
		t.Fatalf("read the keys: %v", err)
	}
	stepIssueSearchWiden(t, ctx, store, "the rebuild's start", func(s IssueSearchWidenStep) bool { return s.Started })
	first := stepIssueSearchWiden(t, ctx, store, "the first rebuild batch", func(s IssueSearchWidenStep) bool { return s.Rebuilt > 0 })
	cursor, firstRows := widenRebuilt(t, ctx, store)
	if want := keys[issueSpecSearchCandidates-1]; first.Rebuilt != issueSpecSearchCandidates || cursor != want {
		t.Fatalf("the first rebuild batch = %+v with the cursor at %q; want %d issues rebuilt and the cursor at %q",
			first, cursor, issueSpecSearchCandidates, want)
	}
	unstall := stallWrites(t, ctx, store, "issues", "update of search_whole", keys[len(keys)-1])
	if got, err := store.StepIssueSearchWiden(ctx, noIssueSpecSearchProcess); err == nil {
		t.Fatalf("the stalled rebuild batch answered %+v; want it ended at the 5 s transaction_timeout", got)
	}
	if after, rows := widenRebuilt(t, ctx, store); after != cursor || len(rows) != len(firstRows) {
		t.Fatalf("after the rebuild batch died the cursor is %q with %d issues rebuilt; want %q and %d", after, len(rows), cursor, len(firstRows))
	}
	unstall()
	stepIssueSearchWiden(t, ctx, store, "the rebuilt column's GIN", func(s IssueSearchWidenStep) bool { return s.Indexed })
	_, rows := widenRebuilt(t, ctx, store)
	for key, xmin := range firstRows {
		if rows[key] != xmin {
			t.Errorf("%s, which the first batch rebuilt, was written again (xmin %s, then %s)", key, xmin, rows[key])
		}
	}
	var whole int
	if err := store.Pool.QueryRow(ctx, `select count(*) from issues
		where search_whole = issue_search_vector(key, title, issue_embedding_spec(key))`).Scan(&whole); err != nil {
		t.Fatalf("compare the rebuilt vectors: %v", err)
	}
	if whole != len(keys) {
		t.Errorf("%d of %d issues have their whole vector in search_whole after the resumed rebuild", whole, len(keys))
	}
}

// Every save while issue-search-widen rebuilds the whole vectors reaches the rebuilt column: a title
// write and a spec version before the rebuild batches pass their issues, a title write and a spec
// version behind the batches' cursor, and a title write and a spec version in a transaction the
// GIN's concurrent build waits for, that spec version left to the swap's catch-up. After the swap
// every issue's search is its whole vector from its current title and spec, which a build that
// reads issues.search alone matches by each new word; the cutover is refused and clear, the term
// snapshot cleared, the old column dropped, and no step of the passes cuts again.
func TestEverySaveDuringTheRebuildAndItsIndexBuildIsInTheRebuiltColumn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	var keys []string
	for n := 1; n <= 3; n++ {
		keys = append(keys, seedSpecIssue(t, ctx, store, n, fmt.Sprintf("Plan %d", n), "The zebrafish migrates north."))
	}
	writeAllOwedIssueSearch(t, ctx, store)
	stepIssueSpecSearchToDone(t, ctx, store)
	if _, err := store.Pool.Exec(ctx, `insert into search_term_totals (project_key, items, refreshed_at, snapshot, snapshot_at)
		values ('CORE', 3, now(), pg_current_snapshot(), now())
		on conflict (project_key) do update set snapshot = excluded.snapshot, snapshot_at = excluded.snapshot_at`); err != nil {
		t.Fatalf("give the project a term snapshot: %v", err)
	}
	title := func(key, title string) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, `update issues set title = $2 where key = $1`, key, title); err != nil {
			t.Fatalf("write %s's title: %v", key, err)
		}
	}
	stepIssueSearchWiden(t, ctx, store, "the rebuild's start", func(s IssueSearchWidenStep) bool { return s.Started })
	title(keys[0], "Plan axolotl")
	saveSpecVersion(t, ctx, store, keys[1], "The narwhal surfaces.")
	writeAllOwedIssueSearch(t, ctx, store)
	stepIssueSearchWiden(t, ctx, store, "the rebuild's end", func(IssueSearchWidenStep) bool {
		var widened bool
		if err := store.Pool.QueryRow(ctx, `select widened_at is not null from issue_spec_search_state`).Scan(&widened); err != nil {
			t.Fatalf("read the rebuild's end: %v", err)
		}
		return widened
	})
	title(keys[2], "Plan quokka")
	saveSpecVersion(t, ctx, store, keys[0], "The pangolin rolls.")
	writeAllOwedIssueSearch(t, ctx, store)
	writer, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writer: %v", err)
	}
	defer writer.Rollback(ctx)
	if _, err := writer.Exec(ctx, `update issues set title = 'Plan ibis' where key = $1`, keys[1]); err != nil {
		t.Fatalf("write %s's title in the writer: %v", keys[1], err)
	}
	if _, err := writer.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
		select a.id, (select max(v.number) + 1 from artifact_versions v where v.artifact_id = a.id), 'The okapi hides.', '[]'
		from artifacts a where a.issue_key = $1 and a.is_primary`, keys[2]); err != nil {
		t.Fatalf("save a spec version of %s in the writer: %v", keys[2], err)
	}
	indexed := make(chan error, 1)
	go func() {
		got, err := store.StepIssueSearchWiden(ctx, noIssueSpecSearchProcess)
		if err == nil && !got.Indexed {
			err = fmt.Errorf("the step answered %+v", got)
		}
		indexed <- err
	}()
	testwait.Until(t, "the rebuilt column's GIN build waiting for the writer", func() (bool, bool) {
		var waiting bool
		err := store.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity where datname = current_database()
			and query ilike 'create index concurrently issues_search_whole%' and `+lockwaittest.Waiting+`)`).Scan(&waiting)
		return waiting, err == nil && waiting
	})
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the writer: %v", err)
	}
	if err := <-indexed; err != nil {
		t.Fatalf("build the rebuilt column's GIN: %v", err)
	}
	stepIssueSearchWiden(t, ctx, store, "the swap", func(s IssueSearchWidenStep) bool { return s.Swapped })
	stepIssueSearchWiden(t, ctx, store, "the widen's end", func(s IssueSearchWidenStep) bool { return s.Done })
	for key, words := range map[string]string{keys[0]: "axolotl & pangolin", keys[1]: "ibis & narwhal", keys[2]: "quokka & okapi"} {
		var whole, found bool
		if err := store.Pool.QueryRow(ctx, `select search = issue_search_vector(key, title, issue_embedding_spec(key)),
			search @@ to_tsquery('english', $2) from issues where key = $1`, key, words).Scan(&whole, &found); err != nil {
			t.Fatalf("read %s's row after the widen: %v", key, err)
		}
		if !whole || !found {
			t.Errorf("after the widen %s's search is its whole vector %t, matched by %q %t; want both", key, whole, words, found)
		}
	}
	var cut, refused, cleared, columns bool
	if err := store.Pool.QueryRow(ctx, `select s.cut_at is not null, s.cut_refused_at is not null,
		(select snapshot is null from search_term_totals where project_key = 'CORE'),
		exists (select from pg_attribute where attrelid = 'issues'::regclass and attname in ('search_whole', 'search_narrow') and not attisdropped)
		from issue_spec_search_state s`).Scan(&cut, &refused, &cleared, &columns); err != nil {
		t.Fatalf("read the widen's end: %v", err)
	}
	if cut || !refused || !cleared || columns {
		t.Errorf("after the widen: cutover set %t, refused %t, term snapshot cleared %t, a rebuild column left %t; want refused and clear, cleared, none left",
			cut, refused, cleared, columns)
	}
	if got, err := store.StepIssueSpecSearch(ctx, noEarlierBuild); err != nil || got.Cut || !got.Waiting {
		t.Errorf("a step of the passes after the widen = %+v, %v; want it waiting on the refusal", got, err)
	}
}

// The widen's swap, one transaction that locks issues whole, with the largest catch-up it writes
// (spec versions owed just within the lexeme budget; one lexeme more and it waits for the owed
// writes), stays under the 5 s rule cold: the server's shared buffers emptied first, its wall time
// with each page its backend read charged at coldReadMS. A lock on issues another transaction holds
// refuses it at its 1 ms lock_timeout and leaves nothing changed.
func TestTheWidensSwapStaysUnderFiveSecondsColdAndAHeldLockRefusesIt(t *testing.T) {
	// Not parallel: it empties the server's shared buffers and times the swap.
	ctx := context.Background()
	store := openTestStore(t)
	var keys []string
	for n := 1; n <= 3; n++ {
		keys = append(keys, seedSpecIssue(t, ctx, store, n, fmt.Sprintf("Plan %d", n), "The zebrafish migrates north."))
	}
	writeAllOwedIssueSearch(t, ctx, store)
	stepIssueSpecSearchToDone(t, ctx, store)
	stepIssueSearchWiden(t, ctx, store, "the rebuilt column's GIN", func(s IssueSearchWidenStep) bool { return s.Indexed })
	for n, key := range keys[:2] {
		var spec strings.Builder
		for i := range IssueSpecSearchLexemeBudget/2 - 10 {
			fmt.Fprintf(&spec, "s%dw%dx ", n, i)
		}
		saveSpecVersion(t, ctx, store, key, spec.String())
	}
	var owed int64
	if err := store.Pool.QueryRow(ctx, `select coalesce(sum(lexemes), 0) from issue_search_owed`).Scan(&owed); err != nil {
		t.Fatalf("read the owed lexemes: %v", err)
	}
	if owed < IssueSpecSearchLexemeBudget-100 || owed > IssueSpecSearchLexemeBudget {
		t.Fatalf("%d spec lexemes owed; want the catch-up just within the %d-lexeme budget", owed, IssueSpecSearchLexemeBudget)
	}
	past, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the swap past the budget: %v", err)
	}
	defer past.Rollback(ctx)
	if _, err := past.Exec(ctx, `insert into issue_search_owed (issue_key, part, lexemes, owed_at, next_attempt_at)
		values ($1, 'spec', $2, now(), now())`, keys[2], IssueSpecSearchLexemeBudget-owed+1); err != nil {
		t.Fatalf("owe one spec lexeme past the budget: %v", err)
	}
	waiting, err := issueSearchWidenSwap(ctx, past)
	if rollback := past.Rollback(ctx); err == nil {
		err = rollback
	}
	if err != nil || !waiting {
		t.Fatalf("the swap with %d spec lexemes owed, one past the budget, answered waiting %t, %v; want it waiting for the owed writes, so the catch-up above is the largest it writes",
			IssueSpecSearchLexemeBudget+1, waiting, err)
	}
	holder, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select 1 from issues limit 1`); err != nil {
		t.Fatalf("hold a lock on issues: %v", err)
	}
	started := time.Now()
	got, err := store.StepIssueSearchWiden(ctx, noIssueSpecSearchProcess)
	if elapsed := time.Since(started); !errors.Is(err, ErrIssueSpecSearchBusy) || elapsed >= time.Second {
		t.Fatalf("the swap beside a held lock on issues answered %+v, %v after %v; want ErrIssueSpecSearchBusy within its 1 ms lock_timeout",
			got, err, elapsed)
	}
	var rebuilding bool
	if err := store.Pool.QueryRow(ctx, `select exists (select from pg_attribute where attrelid = 'issues'::regclass
		and attname = 'search_whole' and not attisdropped)`).Scan(&rebuilding); err != nil || !rebuilding {
		t.Fatalf("after the refused swap search_whole stands %t (%v); want it left as it was", rebuilding, err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the lock on issues: %v", err)
	}
	worker := storeWithPool(t, store.Pool.Config().ConnString(), func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	})
	backendReads := func() (int32, int64) {
		t.Helper()
		if _, err := worker.Pool.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
			t.Fatalf("flush the worker backend's statistics: %v", err)
		}
		var pid int32
		var pages int64
		if err := worker.Pool.QueryRow(ctx, `select pg_backend_pid(), coalesce(sum(read_bytes), 0)::bigint / current_setting('block_size')::bigint
			from pg_stat_get_backend_io(pg_backend_pid()) where object = 'relation'`).Scan(&pid, &pages); err != nil {
			t.Fatalf("read the worker backend's pages read: %v", err)
		}
		return pid, pages
	}
	if _, err := store.Pool.Exec(ctx, `create extension if not exists pg_buffercache`); err != nil {
		t.Fatal(err)
	}
	pid, before := backendReads()
	if _, err := store.Pool.Exec(ctx, `select pg_buffercache_evict_all()`); err != nil {
		t.Fatalf("empty the shared buffers: %v", err)
	}
	started = time.Now()
	got, err = worker.StepIssueSearchWiden(ctx, noIssueSpecSearchProcess)
	elapsed := time.Since(started)
	if err != nil || !got.Swapped {
		t.Fatalf("the swap answered %+v, %v; want it swapped", got, err)
	}
	after, read := backendReads()
	if after != pid {
		t.Fatalf("the worker's backend changed from %d to %d, so its pages read are not counted", pid, after)
	}
	pages := read - before
	charged := elapsed + time.Duration(float64(pages)*coldReadMS*float64(time.Millisecond))
	t.Logf("the swap catching up %d spec lexemes read %d pages in %v, %v charged at %.3f ms a read", owed, pages, elapsed, charged, coldReadMS)
	if charged >= 5*time.Second {
		t.Errorf("the swap charged %v; want under 5 s", charged)
	}
	var caught int
	if err := store.Pool.QueryRow(ctx, `select count(*) from issues where key = any($1)
		and search = issue_search_vector(key, title, issue_embedding_spec(key))`, keys[:2]).Scan(&caught); err != nil || caught != 2 {
		t.Errorf("after the swap %d of the 2 issues owed a spec version hold their whole vector (%v)", caught, err)
	}
}

// seedUnfilledIssues seeds n issues with specs as issues stored before migration 20261221032447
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

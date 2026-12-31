package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

const (
	beforeIssuesSearchSpec  = 20261103070013
	issuesSearchSpec        = 20261105145242
	issuesSearchLatest      = 20261124034909
	embeddingsEnqueueLatest = 20261128062654
	issueSearchFromVersion  = 20261231024500
)

func seedIssueWithSpec(t *testing.T, ctx context.Context, store *Store, number int, title, spec string) string {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name)
		select 'CORE', 'Core' where not exists (select 1 from projects where key = 'CORE')
	`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	key := fmt.Sprintf("CORE-%d", number)
	if _, err := store.Pool.Exec(ctx, `
		with i as (
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'CORE', $2, $3, '{"kind":"user","id":"alice"}', $4) returning key
		),
		a as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select $1, 'CORE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}' from i returning id
		)
		insert into artifact_versions (artifact_id, number, markdown, authors) select id, 1, $5, '[]' from a
	`, key, number, title, fmt.Sprintf("%d", number), spec); err != nil {
		t.Fatalf("seed issue %s: %v", key, err)
	}
	return key
}

func matchesIssue(t *testing.T, ctx context.Context, store *Store, key, query string) bool {
	t.Helper()
	var matches bool
	if err := store.Pool.QueryRow(ctx,
		`select search @@ websearch_to_tsquery('english', $2) from issues where key = $1`, key, query,
	).Scan(&matches); err != nil {
		t.Fatalf("match %q against %s: %v", query, key, err)
	}
	return matches
}

func rankIssue(t *testing.T, ctx context.Context, store *Store, key, query string) float32 {
	t.Helper()
	var rank float32
	if err := store.Pool.QueryRow(ctx,
		`select ts_rank_cd(search, websearch_to_tsquery('english', $2)) from issues where key = $1`, key, query,
	).Scan(&rank); err != nil {
		t.Fatalf("rank %q against %s: %v", query, key, err)
	}
	return rank
}

func TestIssuesSearchSpecMigrationReindexesTheIssuesStoredBeforeIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, beforeIssuesSearchSpec)
	const spec = "The rhumb lines of the Tyrrhenian portolan cross at Capo Testa.\n"
	key := seedIssueWithSpec(t, ctx, store, 1, "Tide tables for the equinox", spec)
	bare := seedIssueWithSpec(t, ctx, store, 2, "Sailing directions", "   \n")

	if matchesIssue(t, ctx, store, key, "Tyrrhenian") {
		t.Fatal("the issue already matched a word only its spec holds before the migration")
	}
	var beforeBare string
	if err := store.Pool.QueryRow(ctx, `select search::text from issues where key = $1`, bare).Scan(&beforeBare); err != nil {
		t.Fatalf("read the spec-less issue's vector: %v", err)
	}

	nameADefaultAssigneeOnEveryProject(t, store)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("apply the issue-spec search migrations: %v", err)
	}

	if !matchesIssue(t, ctx, store, key, "Tyrrhenian") {
		t.Error("the re-index did not give the issue the words of its primary document")
	}
	if !matchesIssue(t, ctx, store, key, "equinox") {
		t.Error("the re-index dropped the issue's own title from its vector")
	}
	if spec, title := rankIssue(t, ctx, store, key, "Tyrrhenian"), rankIssue(t, ctx, store, key, "equinox"); spec >= title {
		t.Errorf("a spec word ranks %v and a title word %v on the same issue; the spec must rank below the title", spec, title)
	}
	var afterBare string
	if err := store.Pool.QueryRow(ctx, `select search::text from issues where key = $1`, bare).Scan(&afterBare); err != nil {
		t.Fatalf("read the spec-less issue's vector: %v", err)
	}
	if afterBare != beforeBare {
		t.Errorf("an issue whose document holds no text was re-indexed:\n before %s\n after  %s", beforeBare, afterBare)
	}
}

func TestTheIssuesSearchTriggerIndexesAVersionWrittenAfterIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedCoreWithADefaultAssignee(t, store)
	key := seedIssueWithSpec(t, ctx, store, 1, "Tide tables for the equinox", "Nothing of note.\n")
	if matchesIssue(t, ctx, store, key, "Tyrrhenian") {
		t.Fatal("the issue matched a word no version of its document holds")
	}

	if _, err := store.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select a.id, 2, 'The rhumb lines of the Tyrrhenian portolan cross at Capo Testa.', '[]'
		from artifacts a where a.issue_key = $1 and a.is_primary
	`, key); err != nil {
		t.Fatalf("write a second version: %v", err)
	}

	if !matchesIssue(t, ctx, store, key, "Tyrrhenian") {
		t.Error("the version's words did not reach the issue's vector")
	}
	if matchesIssue(t, ctx, store, key, "Nothing of note") {
		t.Error("the issue's vector still holds the version the new one replaced")
	}
}

func TestAMultiVersionInsertReVectorsItsIssueOnce(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, setup, versions string
		want, wantAfter       int
	}{
		{"eight versions with markdown", "", `
			select a.id, n, case when n = 9 then 'The rhumb lines of the Tyrrhenian portolan.' else 'Draft ' || n || '.' end, null, '[]'
			from artifacts a cross join generate_series(2, 9) n where a.issue_key = $1 and a.is_primary`, 8, 1},
		{"seven versions with markdown under an image", "", `
			select a.id, n, case when n < 9 then 'Draft ' || n || ' of the Tyrrhenian portolan.' end, case when n = 9 then 'image/png' end, '[]'
			from artifacts a cross join generate_series(2, 9) n where a.issue_key = $1 and a.is_primary`, 7, 1},
		{"a version below the latest the document holds", `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select a.id, 3, 'Version three of the Tyrrhenian portolan.', '[]' from artifacts a where a.issue_key = $1 and a.is_primary`, `
			select a.id, 2, 'Version two.', null, '[]' from artifacts a where a.issue_key = $1 and a.is_primary`, 1, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			insert := func(t *testing.T, version int) (vector string, reVectors int) {
				t.Helper()
				store := openMigratedTestStore(t, version)
				seedCoreWithADefaultAssignee(t, store)
				key := seedIssueWithSpec(t, ctx, store, 1, "Tide tables for the equinox", "Nothing of note.\n")
				if test.setup != "" {
					if _, err := store.Pool.Exec(ctx, test.setup, key); err != nil {
						t.Fatalf("write the version the insert lands below: %v", err)
					}
				}
				var queued int
				count := `select count(*) from search_term_queue where kind = 'issue' and issue_key = $1`
				if err := store.Pool.QueryRow(ctx, count, key).Scan(&queued); err != nil {
					t.Fatalf("count the issue's queued re-vectors: %v", err)
				}
				if _, err := store.Pool.Exec(ctx,
					`insert into artifact_versions (artifact_id, number, markdown, mime, authors)`+test.versions, key); err != nil {
					t.Fatalf("insert the versions in one statement: %v", err)
				}
				var after int
				if err := store.Pool.QueryRow(ctx, count, key).Scan(&after); err != nil {
					t.Fatalf("count the issue's queued re-vectors: %v", err)
				}
				var current bool
				if err := store.Pool.QueryRow(ctx, `
					select search::text, search = issue_search_vector(key, title, issue_embedding_spec(key))
					from issues where key = $1`, key).Scan(&vector, &current); err != nil {
					t.Fatalf("read the issue's vector: %v", err)
				}
				if !current {
					t.Errorf("the issue's vector %s is not the one its latest version gives", vector)
				}
				return vector, after - queued
			}
			before, beforeCount := insert(t, issuesSearchLatest-1)
			after, afterCount := insert(t, latestVersion)
			if beforeCount != test.want {
				t.Errorf("before 20261124034909 the insert re-vectored the issue %d times, want %d, one for each version with markdown: the count this test reads does not count what it means to", beforeCount, test.want)
			}
			if afterCount != test.wantAfter {
				t.Errorf("the insert re-vectored the issue %d times, want %d", afterCount, test.wantAfter)
			}
			if after != before {
				t.Errorf("the issue's vector after the insert is\n%s\nwant the one the schema before 20261124034909 wrote,\n%s", after, before)
			}
		})
	}
}

// numberedWords gives a text whose vector takes 12 bytes a word of seven characters, so that a text
// can stand just below the 1,048,575 bytes that PostgreSQL allows one vector.
func numberedWords(prefix string, count, digits int) string {
	var words strings.Builder
	for i := range count {
		fmt.Fprintf(&words, "%s%0*d ", prefix, digits, i)
	}
	return words.String()
}

func TestAnIssueHoldsTheVectorOfItsSpecInEveryForm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	before := openMigratedTestStore(t, issueSearchFromVersion-1)
	after := openMigratedTestStore(t, latestVersion)
	for _, store := range []*Store{before, after} {
		seedCoreWithADefaultAssignee(t, store)
	}
	const image = `insert into artifact_versions (artifact_id, number, mime, authors)
		select a.id, 3, 'image/png', '[]' from artifacts a where a.issue_key = $1 and a.is_primary`
	for i, test := range []struct {
		name, title, spec, above string
		cut                      bool
	}{
		{name: "prose", title: "Tide tables for the equinox", spec: "# Tide tables\n\nThe rhumb lines cross at Capo Testa, and the tables cross them.\n"},
		{name: "a word that the title and the spec both hold", title: "Portolan of the portolan", spec: "The portolan names portolans.\n"},
		{name: "an ask and a word of many joints", title: "Rename seg_seg", spec: ":::ask{id=a1}\nWhich equinox?\n:::\n\n" + strings.Repeat("seg_", 40) + "end\n"},
		{name: "an empty spec", title: "Sailing directions"},
		{name: "a spec of blanks", title: "Sailing directions", spec: "  \n\n"},
		{name: "a spec longer than one vector holds", title: "Every word", spec: numberedWords("w", 120_000, 6), cut: true},
		{name: "a spec that one vector holds only without the title", title: numberedWords("t", 150, 3), spec: numberedWords("w", 87_300, 6), cut: true},
		{name: "a spec under an image", title: "Tide tables for the equinox", spec: "The rhumb lines cross.\n", above: image},
	} {
		t.Run(test.name, func(t *testing.T) {
			write := func(t *testing.T, store *Store) (key, vector string) {
				t.Helper()
				key = seedIssueWithSpec(t, ctx, store, i+1, test.title, "Nothing of note.\n")
				if test.above != "" {
					if _, err := store.Pool.Exec(ctx, test.above, key); err != nil {
						t.Fatalf("write the version above: %v", err)
					}
				}
				if _, err := store.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
					select a.id, 2, $2, '[]' from artifacts a where a.issue_key = $1 and a.is_primary`, key, test.spec); err != nil {
					t.Fatalf("write the version: %v", err)
				}
				if err := store.Pool.QueryRow(ctx, `select search::text from issues where key = $1`, key).Scan(&vector); err != nil {
					t.Fatalf("read the issue's vector: %v", err)
				}
				return key, vector
			}
			_, want := write(t, before)
			key, got := write(t, after)
			if got != want {
				t.Errorf("the issue's vector differs from the one that the schema before 20261231024500 writes: %d bytes, want %d", len(got), len(want))
			}
			if words := strings.Fields(test.spec); test.cut && matchesIssue(t, ctx, after, key, words[len(words)-1]) {
				t.Error("the issue's vector holds the last word of the spec, so this case cuts nothing")
			}
		})
	}
}

func TestAVersionOfASpecMakesOneVector(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedCoreWithADefaultAssignee(t, store)
	key := seedIssueWithSpec(t, ctx, store, 1, "Tide tables for the equinox", "Nothing of note.\n")
	if _, err := store.Pool.Exec(ctx, `create or replace function public.issue_search_vector(p_key text, p_title text, p_spec text)
		returns tsvector language plpgsql immutable as $$ begin raise exception 'the text was read a second time'; end $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
		select a.id, 2, 'The tables of the solstice.', '[]' from artifacts a where a.issue_key = $1 and a.is_primary`, key); err != nil {
		t.Fatalf("write a version of a spec: %v; want the issue to take the vector that the version has", err)
	}
	if !matchesIssue(t, ctx, store, key, "solstice") {
		t.Error("the version's words did not reach the issue's vector")
	}
}

func countEmbeddingsEnqueues(t *testing.T, ctx context.Context, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, `
		create table embedding_enqueues (kind text not null, id text not null);
		alter function embeddings_enqueue(text, text, text) rename to embeddings_enqueue_uncounted;
		create function embeddings_enqueue(p_kind text, p_id text, p_text text) returns void
		language plpgsql as $$
		begin
		  insert into embedding_enqueues (kind, id) values (p_kind, p_id);
		  perform embeddings_enqueue_uncounted(p_kind, p_id, p_text);
		end $$`); err != nil {
		t.Fatalf("count the calls of embeddings_enqueue: %v", err)
	}
}

func TestTheEnqueueOnceMigrationEnqueuesAMultiVersionInsertOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	before := openMigratedTestStore(t, embeddingsEnqueueLatest-1)
	after := openMigratedTestStore(t, latestVersion)
	for _, store := range []*Store{before, after} {
		seedCoreWithADefaultAssignee(t, store)
		countEmbeddingsEnqueues(t, ctx, store)
	}

	type embedding struct{ text, hash string }
	for i, test := range []struct {
		name, setup, versions string
		want, wantAfter       int
	}{
		{"eight versions with markdown", "", `
			select a.id, n, case when n = 9 then 'The rhumb lines of the Tyrrhenian portolan.' else 'Draft ' || n || '.' end, null, '[]'
			from artifacts a cross join generate_series(2, 9) n where a.issue_key = $1 and a.is_primary`, 8, 1},
		{"seven versions with markdown under an image", "", `
			select a.id, n, case when n < 9 then 'Draft ' || n || ' of the Tyrrhenian portolan.' end, case when n = 9 then 'image/png' end, '[]'
			from artifacts a cross join generate_series(2, 9) n where a.issue_key = $1 and a.is_primary`, 8, 1},
		{"a version below the latest the document holds", `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select a.id, 3, 'Version three of the Tyrrhenian portolan.', '[]' from artifacts a where a.issue_key = $1 and a.is_primary`, `
			select a.id, 2, 'Version two.', null, '[]' from artifacts a where a.issue_key = $1 and a.is_primary`, 1, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			insert := func(t *testing.T, store *Store) (row embedding, enqueues int) {
				t.Helper()
				key := seedIssueWithSpec(t, ctx, store, i+1, "Tide tables for the equinox", "Nothing of note.\n")
				if test.setup != "" {
					if _, err := store.Pool.Exec(ctx, test.setup, key); err != nil {
						t.Fatalf("write the version the insert lands below: %v", err)
					}
				}
				count := `select count(*) from embedding_enqueues where kind = 'issue' and id = $1`
				var queued int
				if err := store.Pool.QueryRow(ctx, count, key).Scan(&queued); err != nil {
					t.Fatalf("count the issue's enqueues: %v", err)
				}
				if _, err := store.Pool.Exec(ctx,
					`insert into artifact_versions (artifact_id, number, markdown, mime, authors)`+test.versions, key); err != nil {
					t.Fatalf("insert the versions in one statement: %v", err)
				}
				if err := store.Pool.QueryRow(ctx, count, key).Scan(&enqueues); err != nil {
					t.Fatalf("count the issue's enqueues: %v", err)
				}
				var current bool
				if err := store.Pool.QueryRow(ctx, `
					select e.text_snapshot, e.content_hash, e.text_snapshot = issue_embedding_text(i.title, issue_embedding_spec(i.key))
					from embeddings e join issues i on i.key = e.id
					where e.kind = 'issue' and e.id = $1`, key).Scan(&row.text, &row.hash, &current); err != nil {
					t.Fatalf("read the issue's embeddings row: %v", err)
				}
				if !current {
					t.Errorf("the issue's embedding text %q is not the one its latest version gives", row.text)
				}
				return row, enqueues - queued
			}
			beforeRow, beforeCount := insert(t, before)
			afterRow, afterCount := insert(t, after)
			if beforeCount != test.want {
				t.Errorf("before 20261128062654 the insert enqueued the issue %d times, want %d, one for each version: the count this test reads does not count what it means to", beforeCount, test.want)
			}
			if afterCount != test.wantAfter {
				t.Errorf("the insert enqueued the issue %d times, want %d", afterCount, test.wantAfter)
			}
			if afterRow != beforeRow {
				t.Errorf("the issue's embeddings row after the insert is\n%+v\nwant the one the schema before 20261128062654 left,\n%+v", afterRow, beforeRow)
			}
		})
	}
}

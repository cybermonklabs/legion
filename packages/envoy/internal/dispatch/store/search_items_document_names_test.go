package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// A document's row holds its name's and its slug's lexemes in its vector, read from the first line
// of its text, which its source writes from its artifacts row, so a query of a document's file name
// matches a document whose markdown never writes it: infra-controller.md, whose markdown says
// nothing of its name, matches `infra-controller.md` and `infra-controller-md`. The lexemes stand
// after the markdown's, past search_vector_with_words' gap, so the markdown's last word and the
// name's first are no phrase.
// They come from the text's first line, not from the row's name field: a row written with an
// empty name field, its source's text and its source's vector still holds them. Every row is the
// one the design's expression gives.
//
// Negative controls, each seen failing: a trigger that adds the words alone, as the release before
// does, answers no match for the name or the slug and fails the expectation; one that reads the
// row's name field in place of the text's first line answers no match for the row written with an
// empty name field.
func TestSearchTableVectorHoldsADocumentsNameAndSlug(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	f := seedSearchItems(t, store)
	drainSearchItems(t, store)

	matches := func(what string) (byName, bySlug, acrossTheGap bool) {
		t.Helper()
		if err := store.Pool.QueryRow(ctx, `
			select search @@ plainto_tsquery('english', 'infra-controller.md'),
			       search @@ plainto_tsquery('english', 'infra-controller-md'),
			       search @@ phraseto_tsquery('english', 'end infra-controller.md')
			  from search_items where kind = 'document' and id = $1`, f.projectDocument).Scan(&byName, &bySlug, &acrossTheGap); err != nil {
			t.Fatalf("read the project document's row %s: %v", what, err)
		}
		return byName, bySlug, acrossTheGap
	}
	if byName, bySlug, across := matches("as the worker wrote it"); !byName || !bySlug || across {
		t.Errorf("the project document's vector matches its name %v, its slug %v, and the markdown's last word beside the name %v; want the name and the slug and no such phrase",
			byName, bySlug, across)
	}
	requireSearchItems(t, storedSearchItems(t, store), expectedSearchItems(t, store))

	seedSearchItemsExec(t, store, "the project document's row taken out",
		`delete from search_items where kind = 'document' and id = $1`, f.projectDocument)
	seedSearchItemsExec(t, store, "the project document's row with an empty name field", `
		insert into search_items (kind, id, project_key, issue_key, written_at, node_kind, node_id, name, text, search)
		select 'document', a.id::text, a.project_key, a.issue_key, now(), 'artifact', a.ref_key, '',
		       search_text(a.name) || ' ' || search_text(a.slug) || E'\nThe first version.', d.search
		  from artifacts a join document_search d on d.artifact_id = a.id
		 where a.id = $1::uuid`, f.projectDocument)
	if byName, bySlug, _ := matches("written with an empty name field"); !byName || !bySlug {
		t.Errorf("the project document's row written with an empty name field matches its name %v and its slug %v; want both", byName, bySlug)
	}
}

// A document whose markdown's own vector stands near the 1 MB limit of a tsvector, and whose
// markdown writes thousands of dotted runs, keeps its name and its slug in its row's vector: the
// trigger adds them in a call of their own, before the words', so the words' call answering the
// vector unchanged (search_vector_with_words past the limit) costs the words alone. The row is
// then stored as it is: inserted again, as a data-only restore inserts it, it is unchanged.
//
// Negative control, seen failing: a trigger that adds the name and the words in one call answers
// the vector unchanged for this document, so its vector holds neither the name nor the slug, and
// a restore of the stored row, whose words are already its text's, adds the name alone and
// changes the row.
func TestSearchTableKeepsADocumentsNameInANearLimitVector(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	f := seedSearchItems(t, store)
	// A markdown of distinct dotted runs, long enough that its vector and its words together pass
	// the limit: each run adds its own lexemes, and the words add as many again.
	var markdown strings.Builder
	for index := range 60000 {
		fmt.Fprintf(&markdown, "the module mod%d.fn%d ran\n", index, index)
	}
	seedSearchItemsVersion(t, store, f.projectDocument, 3, markdown.String())
	drainSearchItems(t, store)

	var byName, bySlug, wordsFit bool
	if err := store.Pool.QueryRow(ctx, `
		select search @@ plainto_tsquery('english', 'infra-controller.md'),
		       search @@ plainto_tsquery('english', 'infra-controller-md'),
		       search @@ plainto_tsquery('english', 'mod0 fn0')
		  from search_items where kind = 'document' and id = $1`, f.projectDocument).Scan(&byName, &bySlug, &wordsFit); err != nil {
		t.Fatalf("read the project document's row: %v", err)
	}
	if !byName || !bySlug {
		t.Errorf("the near-limit document's vector matches its name %v and its slug %v; want both", byName, bySlug)
	}
	if wordsFit {
		t.Errorf("the near-limit document's vector holds the added words, so this fixture no longer passes the limit and proves nothing")
	}
	requireSearchItems(t, storedSearchItems(t, store), expectedSearchItems(t, store))

	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	const columns = `kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search`
	if _, err := tx.Exec(ctx, `create temporary table stored on commit drop as
		select `+columns+` from search_items where kind = 'document' and id = $1`, f.projectDocument); err != nil {
		t.Fatalf("keep the stored row: %v", err)
	}
	if _, err := tx.Exec(ctx, `delete from search_items where kind = 'document' and id = $1`, f.projectDocument); err != nil {
		t.Fatalf("delete the row: %v", err)
	}
	if _, err := tx.Exec(ctx, `insert into search_items (`+columns+`) select `+columns+` from stored`); err != nil {
		t.Fatalf("insert the stored row again: %v", err)
	}
	var same bool
	if err := tx.QueryRow(ctx, `
		select (a.text, a.search, a.name) = (s.text, s.search, s.name)
		  from stored s join search_items a using (kind, id)`).Scan(&same); err != nil {
		t.Fatalf("compare the rows: %v", err)
	}
	if !same {
		t.Error("the near-limit document's row changed when it was inserted again")
	}
}

// A document row whose id is no uuid, as a test or an import may write, is stored, and its vector
// takes no name: the trigger tests the id before it reads document_search, in an IF of its own.
// The row is written on a connection of its own, since PL/pgSQL plans a statement once per
// session and the refusal this guards against is in the plan.
//
// Negative control, seen failing: with the uuid test and the read in one `and` condition,
// PL/pgSQL folds the cast before the test stops it and the insert is refused with
// `invalid input syntax for type uuid`.
func TestSearchTableStoresADocumentRowWhoseIdIsNoUuid(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	fresh, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Release()
	if _, err := fresh.Exec(ctx, `
		insert into search_items (kind, id, project_key, issue_key, written_at, node_kind, node_id, name, text, search)
		values ('document', 'not-a-uuid', 'SRCH', 'SRCH-1', now(), 'artifact', 'not-a-uuid', 'notes md',
		        'notes.md notes-md' || E'\n' || 'See packages/envoy/search.go.', to_tsvector('english', 'notes'))`); err != nil {
		t.Fatalf("insert a document row whose id is no uuid: %v", err)
	}
	var text string
	var named bool
	if err := fresh.QueryRow(ctx, `
		select text, search @@ plainto_tsquery('english', 'notes.md')
		  from search_items where kind = 'document' and id = 'not-a-uuid'`).Scan(&text, &named); err != nil {
		t.Fatalf("read the row: %v", err)
	}
	if !strings.HasSuffix(text, "\npackages envoy search.go\nnotes md\nsearch go") {
		t.Errorf("the row's text is %q; want it to end with the path's words and its two dotted runs'", text)
	}
	if named {
		t.Error("the row's vector holds its name, which no document_search row gave it")
	}
}

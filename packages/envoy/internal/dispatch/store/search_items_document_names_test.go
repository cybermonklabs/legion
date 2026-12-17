package store

import (
	"context"
	"testing"
)

// The migration that adds a document's name and slug to its row's vector, which reopens the
// refresh's record.
const searchItemsDocumentNameLexemesVersion = 20261217152137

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
// Negative control: the trigger without the name and slug (search_items_add_words of
// 20261217145206) fails both matches and the expectation; one that reads the row's name field
// fails the row written with an empty name.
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

// The migration that adds a document's name and slug to its vector reopens the refresh, so the
// document rows written before it take them: a database whose search table holds a row and whose
// refresh had finished reads not done after it, with no cursor.
//
// Negative control: the migration without its update of search_items_refresh leaves the record
// done.
func TestSearchTableRefreshReopensForTheDocumentNames(t *testing.T) {
	t.Parallel()
	before := migrationBefore(t, searchItemsDocumentNameLexemesVersion)
	store := openMigratedTestStore(t, before)
	seedSearchItemsExec(t, store, "a row and a finished refresh", `
		insert into search_items (kind, id, project_key, issue_key, written_at, node_kind, node_id, name, text, search)
		values ('issue', 'SRCH-1', 'SRCH', 'SRCH-1', now(), 'issue', 'SRCH-1', 'srch 1 notes', 'SRCH-1 Notes',
		        to_tsvector('english', 'SRCH-1 Notes'));
		update search_items_refresh set kind = 'message', id = 'zzz', done = true, completed_at = now()`)
	migrateAbove(t, store, before, searchItemsDocumentNameLexemesVersion)
	if kind, id, done, completed := searchItemsRefreshRecord(t, store); done || completed || kind != "" || id != "" {
		t.Fatalf("the refresh's record = (%q, %q, done %v, completed_at set %v), want open with no cursor",
			kind, id, done, completed)
	}
}

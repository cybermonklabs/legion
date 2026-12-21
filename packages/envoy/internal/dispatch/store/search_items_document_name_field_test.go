package store

import (
	"context"
	"testing"
)

// The migration that names a document by its name's words alone: it replaces
// search_items_name_of_the_release_before and reopens the refresh.
const searchItemsDocumentNamesVersion = 20261221081850

// searchItemsDocumentName is the name field of the document's row.
func searchItemsDocumentName(t *testing.T, store *Store, document string) string {
	t.Helper()
	var name string
	if err := store.Pool.QueryRow(context.Background(),
		`select name from search_items where kind = 'document' and id = $1`, document).Scan(&name); err != nil {
		t.Fatalf("read the document's name field: %v", err)
	}
	return name
}

// A document's row written by the release before, whose name holds the name's words and then its
// slug's, is named by its name's words alone once the refresh has written it again: one pass over
// a renamed document's row, whose slug holds a word its name no longer does, leaves `draft plan`,
// and a search by that old word no longer matches the name. The trigger does it, so a write of the
// release before during a roll writes the same name.
//
// Negative control: a rule that strips the slug's words off the end of any name leaves `draft`
// after the pass; seen failing so. The row's name comes from store.SearchNameOfDocument, which the
// refresh's upsert reads, so the migration's own rule is held by
// TestSearchTableDocumentNameTheReleaseBeforeWritesIsThisBuildsName, where an older build writes
// the row.
func TestSearchTableRefreshNamesADocumentByItsNameAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	f := seedSearchItems(t, store)
	// A renamed document: its slug is the old name's, as a rename leaves it.
	seedSearchItemsExec(t, store, "the renamed document",
		`update artifacts set name = 'Draft plan', slug = 'plan' where id = $1::uuid`, f.projectDocument)
	drainSearchItems(t, store)
	seedSearchItemsExec(t, store, "the document's row as the release before names it",
		`update search_items set name = 'draft plan plan' where kind = 'document' and id = $1`, f.projectDocument)
	seedSearchItemsExec(t, store, "a refresh not begun",
		`update search_items_refresh set kind = '', id = '', done = false, completed_at = null`)

	if _, err := store.RefreshSearchItemsWhen(ctx, nil); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if name := searchItemsDocumentName(t, store, f.projectDocument); name != "draft plan" {
		t.Errorf("after the refresh the document's name field is %q, want %q: its slug's words are no part of it", name, "draft plan")
	}
	requireSearchItems(t, storedSearchItems(t, store), expectedSearchItems(t, store))
}

// A name of this build, whose last words read like its slug's, keeps them: the rule reads the name
// and the slug of the row's text and takes a name apart only where it is exactly the name's words,
// a space and the slug's. `draft plan`, of a document named Draft plan whose slug is plan, is not
// `draft plan` and then `plan`, so it stays; a second pass of the refresh and a data-only
// re-insert, which fires the trigger again, change nothing.
//
// Negative control: a rule that strips the slug's words off the end of any name answers `draft`,
// and the row changes on every pass; seen failing so.
func TestSearchTableKeepsADocumentNameWhoseEndReadsLikeItsSlug(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	f := seedSearchItems(t, store)
	seedSearchItemsExec(t, store, "the renamed document",
		`update artifacts set name = 'Draft plan', slug = 'plan' where id = $1::uuid`, f.projectDocument)
	drainSearchItems(t, store)
	if name := searchItemsDocumentName(t, store, f.projectDocument); name != "draft plan" {
		t.Fatalf("the worker named the document %q, want %q", name, "draft plan")
	}

	seedSearchItemsExec(t, store, "a refresh not begun",
		`update search_items_refresh set kind = '', id = '', done = false, completed_at = null`)
	for pass := range 2 {
		if _, err := store.RefreshSearchItemsWhen(ctx, nil); err != nil {
			t.Fatalf("refresh pass %d: %v", pass, err)
		}
		if name := searchItemsDocumentName(t, store, f.projectDocument); name != "draft plan" {
			t.Errorf("after refresh pass %d the document's name field is %q, want %q", pass, name, "draft plan")
		}
		seedSearchItemsExec(t, store, "a refresh not begun",
			`update search_items_refresh set kind = '', id = '', done = false, completed_at = null`)
	}

	const columns = `kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search`
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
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
		t.Fatalf("compare the row inserted again with the stored one: %v", err)
	}
	if !same {
		t.Error("the stored row inserted again differs from the stored one; want it unchanged")
	}
}

// The migration reopens the refresh and queues no row of search_items_queue: a database whose
// search table holds a row and whose refresh had finished reads not done after it, with no cursor
// and an empty queue, and a database with no search item still reads done. So a person's write
// after the boot waits behind no backlog: the worker's next batch holds that write's row alone.
//
// Negative control: the migration that queued every document instead left the refresh done and
// the queue holding the document, and the worker's batch wrote it; seen failing so.
func TestSearchTableRefreshReopensForTheDocumentNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("a database with no search item reads done", func(t *testing.T) {
		t.Parallel()
		store := openMigratedTestStore(t, latestVersion)
		if kind, id, done, completed := searchItemsRefreshRecord(t, store); !done || !completed || kind != "" || id != "" {
			t.Fatalf("the refresh's record = (%q, %q, done %v, completed_at set %v), want done with completed_at and no cursor",
				kind, id, done, completed)
		}
	})
	t.Run("a database whose refresh had finished reads not done, with an empty queue", func(t *testing.T) {
		t.Parallel()
		before := migrationBefore(t, searchItemsDocumentNamesVersion)
		store := openMigratedTestStore(t, before)
		seedSearchItemsProject(t, store)
		document := seedSearchItemsRow(t, store, "a document", `
			insert into artifacts (project_key, slug, name, kind, created_by)
			values ('SRCH', 'plan', 'Draft plan', 'doc', $1) returning id::text`, searchItemsAlice)
		seedSearchItemsExec(t, store, "the document's row as the release before names it", `
			insert into search_items (kind, id, project_key, issue_key, written_at, node_kind, node_id, name, text, search)
			values ('document', $1, 'SRCH', null, now(), 'artifact', $1, 'draft plan plan', 'Draft plan plan',
			        to_tsvector('english', 'Draft plan'))`, document)
		seedSearchItemsExec(t, store, "a finished refresh and an empty queue",
			`update search_items_refresh set kind = 'message', id = 'zzz', done = true, completed_at = now()`)
		seedSearchItemsExec(t, store, "an empty queue", `delete from search_items_queue`)
		migrateAbove(t, store, before, searchItemsDocumentNamesVersion)

		if kind, id, done, completed := searchItemsRefreshRecord(t, store); done || completed || kind != "" || id != "" {
			t.Fatalf("the refresh's record = (%q, %q, done %v, completed_at set %v), want open with no cursor",
				kind, id, done, completed)
		}
		var queued int
		if err := store.Pool.QueryRow(ctx, `select count(*) from search_items_queue`).Scan(&queued); err != nil {
			t.Fatalf("count the queue: %v", err)
		}
		if queued != 0 {
			t.Errorf("the migration queued %d rows of search_items_queue, want none: a person's write waits behind no backlog", queued)
		}
	})
}

// A person's write after the boot reaches its own row in the worker's next batch: the migration
// queues nothing, so that batch holds the new issue's row alone, rather than every document of the
// deployment ahead of it. The fixture migrates a database that already holds its documents' rows,
// as a deployment's does, and writes the issue after the migration.
//
// Negative control: the migration that queued every document left the documents' rows in the
// queue, so the batch took them too and the count is not one; seen failing so.
func TestAWriteReachesItsRowInTheNextBatchAfterTheMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	before := migrationBefore(t, searchItemsDocumentNamesVersion)
	store := openMigratedTestStore(t, before)
	seedSearchItems(t, store)
	drainSearchItems(t, store)
	migrateAbove(t, store, before, searchItemsDocumentNamesVersion)

	issue := seedSearchItemsIssue(t, store, 42, "Written after the migration")
	taken, err := store.DrainSearchItemsQueue(ctx)
	if err != nil {
		t.Fatalf("the worker's batch: %v", err)
	}
	if taken != 1 {
		t.Errorf("the worker's batch took %d queue rows, want 1: the issue's own row, behind no backlog", taken)
	}
	var written int
	if err := store.Pool.QueryRow(ctx,
		`select count(*) from search_items where kind = 'issue' and id = $1`, issue).Scan(&written); err != nil {
		t.Fatalf("read the issue's row: %v", err)
	}
	if written != 1 {
		t.Errorf("the worker wrote %d rows of the issue written after the migration, want 1", written)
	}
}

package store

import (
	"context"
	"strings"
	"testing"
)

// releaseBeforeIssueSource is the issue source of #10045's build, 8a97005a, as its Go wrote it: the
// key and the title, then the spec, and the issue's own vector, with no pull request in it. A write
// through it stands in for the release before's worker during a roll or after a rollback.
var releaseBeforeIssueSource = withSearchItemStatements([]searchItemSource{{
	kind: "issue",
	selected: `
		select i.key, i.project_key, i.key, i.created_by::text, i.created_at, 'issue', i.key,
		       i.key, i.title,
		       search_text(i.key) || ' ' || search_text(i.title) || E'\n' ||
		         search_document_text(coalesce(issue_embedding_spec(i.key), '')),
		       coalesce(i.search, ''::tsvector)::text
		  from issues i`,
	key: "i.key", keyType: "text",
	nameParts: SearchNameOfIssue,
}})[0]

// writeIssueAsTheReleaseBefore writes issue's row as the release before's worker writes it: under the
// search items lock, through #10045's issue source and the upsert, answering the rows it changed.
func writeIssueAsTheReleaseBefore(t *testing.T, store *Store, issue string) int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, lockSearchItemsQuery); err != nil {
		t.Fatalf("take the search items lock: %v", err)
	}
	items, err := readSearchItems(ctx, tx, releaseBeforeIssueSource, releaseBeforeIssueSource.byIDsQuery, []string{issue})
	if err != nil {
		t.Fatalf("read %s through the release before's source: %v", issue, err)
	}
	written, err := upsertSearchItems(ctx, tx, items)
	if err != nil {
		t.Fatalf("write %s through the release before's source: %v", issue, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return written
}

// searchItemsLinesRecord is the lines pass's record: whether it began, whether it finished, and
// whether it says when.
func searchItemsLinesRecord(t *testing.T, store *Store) (begun, done, completed bool) {
	t.Helper()
	if err := store.Pool.QueryRow(context.Background(),
		`select begun, done, completed_at is not null from search_items_lines_refresh`).Scan(&begun, &done, &completed); err != nil {
		t.Fatalf("read the lines pass's record: %v", err)
	}
	return begun, done, completed
}

// searchItemsIssueRowIsTheReleaseBefores answers whether issue's row holds, byte for byte, the text
// and the vector #10045's build writes for it: its key, its title and its spec, and the issue's own
// vector, with no line of a pull request. The fixture's issues hold no slash-joined token, so
// search_items_words adds nothing to them.
func searchItemsIssueRowIsTheReleaseBefores(t *testing.T, store *Store, issue string) (text, search bool) {
	t.Helper()
	if err := store.Pool.QueryRow(context.Background(), `
		select s.text = search_text(i.key) || ' ' || search_text(i.title) || E'\n' ||
		                search_document_text(coalesce(issue_embedding_spec(i.key), '')),
		       s.search = coalesce(i.search, ''::tsvector)
		  from search_items s join issues i on i.key = s.id
		 where s.kind = 'issue' and s.id = $1`, issue).Scan(&text, &search); err != nil {
		t.Fatalf("compare %s's row with the release before's: %v", issue, err)
	}
	return text, search
}

// seedSearchItemsLinkedIssue stores issue SRCH-2, attributed one pull request and linking another,
// with the lines pass's record not begun, as a database migrated with search items reads it; its
// pull requests' lines are `example/astrolabe`, `#12 fix the astrolabe keeps its zero`,
// `example/orrery` and `#7 feat sextant reads sky at dusk`.
func seedSearchItemsLinkedIssue(t *testing.T, store *Store) string {
	t.Helper()
	seedSearchItemsProject(t, store)
	issue := seedSearchItemsIssue(t, store, 2, "Keep the sextant calibrated")
	seedSearchItemsHead(t, store, "example/orrery", 7, "feat(sextant): the sextant reads the sky at dusk", issue)
	seedSearchItemsHead(t, store, "example/astrolabe", 12, "fix: the astrolabe keeps its zero", "")
	seedSearchItemsLink(t, store, issue, searchItemsPullRequestURL("example/astrolabe", 12))
	seedSearchItemsExec(t, store, "the lines pass not begun",
		`update search_items_lines_refresh set kind = '', id = '', begun = false, done = false, completed_at = null`)
	return issue
}

// searchItemsLinkedIssueLines is the lines seedSearchItemsLinkedIssue's issue's row holds once they
// are written, after its key and title.
const searchItemsLinkedIssueLines = "SRCH-2 Keep the sextant calibrated\n" +
	"example/astrolabe\n#12 fix the astrolabe keeps its zero\n" +
	"example/orrery\n#7 feat sextant reads sky at dusk\n"

// Before the lines pass begins, every writer of an issue's row writes the row #10045's build writes,
// byte for byte, though the issue has pull requests: the worker, the fill and the words refresh. A
// database migrated with search items keeps the form its rows were written in until the lines pass
// begins, which is after the words refresh is done, so the two passes never merge into one.
//
// Negative control: search_items_add_lines without its test of the record writes the lines in all
// three rows.
func TestBeforeTheLinesBeginEveryWriterWritesTheReleaseBeforesRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	issue := seedSearchItemsLinkedIssue(t, store)

	check := func(writer string) {
		t.Helper()
		if text, search := searchItemsIssueRowIsTheReleaseBefores(t, store, issue); !text || !search {
			t.Errorf("after the %s, %s's row equals the release before's in its text %v and its vector %v; want both: text %q",
				writer, issue, text, search, searchItemsIssueText(t, store, issue))
		}
	}
	drainSearchItems(t, store)
	check("worker")

	restartSearchItemsFill(t, store)
	if _, err := store.FillSearchItems(ctx); err != nil {
		t.Fatalf("fill: %v", err)
	}
	check("fill")

	seedSearchItemsExec(t, store, "the words refresh reopened",
		`update search_items_refresh set kind = '', id = '', done = false, completed_at = null`)
	if _, err := store.RefreshSearchItemsWhen(ctx, nil); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	check("words refresh")
	if begun, done, _ := searchItemsLinesRecord(t, store); begun || done {
		t.Errorf("the lines pass's record reads begun %v, done %v after the other writers; want neither", begun, done)
	}
}

// The lines pass begins only once the words refresh is done: while the refresh is open, the pass
// writes nothing and leaves its record not begun, so no writer writes the lines; once the refresh
// finishes, the pass begins, writes the linked issue's row with its lines and records itself done.
//
// Negative control: a pass that begins without reading the words refresh's record writes the lines
// while the refresh is open, and records itself begun.
func TestTheLinesPassWaitsForTheWordsRefresh(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	issue := seedSearchItemsLinkedIssue(t, store)
	drainSearchItems(t, store)
	seedSearchItemsExec(t, store, "the words refresh open",
		`update search_items_refresh set kind = '', id = '', done = false, completed_at = null`)

	written, err := store.RefreshIssueLinesWhen(ctx, nil)
	if err != nil {
		t.Fatalf("lines pass while the words refresh is open: %v", err)
	}
	if begun, done, _ := searchItemsLinesRecord(t, store); written != 0 || begun || done {
		t.Errorf("while the words refresh is open, the lines pass wrote %d rows and reads begun %v, done %v; want none of them",
			written, begun, done)
	}
	if text, _ := searchItemsIssueRowIsTheReleaseBefores(t, store, issue); !text {
		t.Errorf("while the words refresh is open, %s's text = %q; want the release before's", issue, searchItemsIssueText(t, store, issue))
	}

	if _, err := store.RefreshSearchItemsWhen(ctx, nil); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	written, err = store.RefreshIssueLinesWhen(ctx, nil)
	if err != nil {
		t.Fatalf("lines pass: %v", err)
	}
	if begun, done, completed := searchItemsLinesRecord(t, store); written != 1 || !begun || !done || !completed {
		t.Errorf("after the words refresh, the lines pass wrote %d rows and reads begun %v, done %v, completed_at set %v; want 1 and all three",
			written, begun, done, completed)
	}
	if text := searchItemsIssueText(t, store, issue); !strings.HasPrefix(text, searchItemsLinkedIssueLines) {
		t.Errorf("after the lines pass, %s's text = %q; want it to begin %q", issue, text, searchItemsLinkedIssueLines)
	}
	done, err := store.IssueLinesRefreshDone(ctx)
	if err != nil || !done {
		t.Errorf("IssueLinesRefreshDone = %v, %v; want true", done, err)
	}
}

// Once the lines pass has begun, every writer of an issue's row writes its lines: the pass itself,
// the worker, the fill, the words refresh, and the release before's worker, whose Go source holds no
// line (releaseBeforeIssueSource), since the lines come from search_items' insert trigger and not
// from any writer's source; so a row written during a roll or after a rollback holds them too. And
// a write of an issue whose row already holds its lines changes nothing: the upsert's `where`
// compares the trigger's row, so every writer's upsert of an unchanged issue skips it.
//
// Negative control: a table without search_items_lines leaves every writer's row without the
// lines, the release before's among them; an upsert whose `where` does not compare the stored row
// with the trigger's rewrites the unchanged row at every write, failing both counts of 0.
func TestOnceTheLinesBeginEveryWriterWritesThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	issue := seedSearchItemsLinkedIssue(t, store)
	drainSearchItems(t, store)
	if written, err := store.RefreshIssueLinesWhen(ctx, nil); err != nil || written != 1 {
		t.Fatalf("lines pass = %d, %v; want the linked issue's row written", written, err)
	}
	check := func(writer string) {
		t.Helper()
		if text := searchItemsIssueText(t, store, issue); !strings.HasPrefix(text, searchItemsLinkedIssueLines) {
			t.Errorf("after the %s, %s's text = %q; want it to begin %q", writer, issue, text, searchItemsLinkedIssueLines)
		}
		requireSearchItems(t, storedSearchItems(t, store), expectedSearchItems(t, store))
	}
	check("lines pass")
	bare := func() {
		t.Helper()
		seedSearchItemsExec(t, store, "the linked issue's row in the release before's form", `
			update search_items s
			   set text = search_text(i.key) || ' ' || search_text(i.title) || E'\n' ||
			              search_document_text(coalesce(issue_embedding_spec(i.key), '')),
			       search = coalesce(i.search, ''::tsvector)
			  from issues i
			 where s.kind = 'issue' and s.id = i.key and i.key = $1`, issue)
	}

	bare()
	if written := writeIssueAsTheReleaseBefore(t, store, issue); written != 1 {
		t.Errorf("the release before's write of the bare row changed %d rows, want 1", written)
	}
	check("release before's worker")
	if written := writeIssueAsTheReleaseBefore(t, store, issue); written != 0 {
		t.Errorf("the release before's write of the unchanged issue changed %d rows, want 0", written)
	}

	bare()
	seedSearchItemsExec(t, store, "the issue queued", `insert into search_items_queue (kind, item_id) values ('issue', $1)`, issue)
	drainSearchItems(t, store)
	check("worker")

	restartSearchItemsFill(t, store)
	if _, err := store.FillSearchItems(ctx); err != nil {
		t.Fatalf("fill: %v", err)
	}
	check("fill")

	bare()
	seedSearchItemsExec(t, store, "the words refresh reopened",
		`update search_items_refresh set kind = '', id = '', done = false, completed_at = null`)
	written, err := store.RefreshSearchItemsWhen(ctx, nil)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if written != 1 {
		t.Errorf("the words refresh over the bare row wrote %d rows, want 1", written)
	}
	check("words refresh")
	seedSearchItemsExec(t, store, "the words refresh reopened again",
		`update search_items_refresh set kind = '', id = '', done = false, completed_at = null`)
	if written, err := store.RefreshSearchItemsWhen(ctx, nil); err != nil || written != 0 {
		t.Errorf("the words refresh over the unchanged row = %d, %v; want 0 rows", written, err)
	}
}

// search_items_lines fires before search_items_words, so the words of the lines' slash-joined
// repository names are among the words the row ends with: `example astrolabe` and `example
// orrery`, and the vector holds `orrery` and `astrolabe` from them as well as from the lines.
//
// Negative control: a lines trigger that fires after the words trigger (renamed past it) leaves
// the words line without the repositories' parts.
func TestTheLinesComeBeforeTheSlashWords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	issue := seedSearchItemsLinkedIssue(t, store)
	seedSearchItemsExec(t, store, "the lines begun",
		`update search_items_lines_refresh set begun = true, done = true, completed_at = now()`)
	drainSearchItems(t, store)

	text := searchItemsIssueText(t, store, issue)
	var words string
	if err := store.Pool.QueryRow(ctx, `select search_token_words($1)`, text[:strings.LastIndex(text, "\n")]).Scan(&words); err != nil {
		t.Fatalf("read the words of the text before them: %v", err)
	}
	if !strings.Contains(words, "example astrolabe") || !strings.Contains(words, "example orrery") ||
		!strings.HasSuffix(text, "\n"+words) {
		t.Errorf("%s's text = %q; want it to end with the words %q of its lines' repositories", issue, text, words)
	}
}

// A row whose text already holds its lines after the key and title, as a row a data-only restore
// loads with the trigger in place does, takes them once: the trigger adds nothing to it.
//
// Negative control: a trigger that adds the lines without looking writes them twice.
func TestARowThatAlreadyHoldsItsLinesTakesThemOnce(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, latestVersion)
	issue := seedSearchItemsLinkedIssue(t, store)
	seedSearchItemsExec(t, store, "the lines begun",
		`update search_items_lines_refresh set begun = true, done = true, completed_at = now()`)
	drainSearchItems(t, store)
	was := searchItemsIssueText(t, store, issue)

	seedSearchItemsExec(t, store, "a table for the stored row", `create table search_items_stored (like search_items)`)
	seedSearchItemsExec(t, store, "a copy of the stored row",
		`insert into search_items_stored select * from search_items where kind = 'issue' and id = $1`, issue)
	seedSearchItemsExec(t, store, "the stored row gone", `delete from search_items where kind = 'issue' and id = $1`, issue)
	seedSearchItemsExec(t, store, "the row loaded again as it was stored", `
		insert into search_items (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search)
		select kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search from search_items_stored`)
	if is := searchItemsIssueText(t, store, issue); is != was {
		t.Errorf("%s's text after a load of its stored row = %q, want it as stored, %q", issue, is, was)
	}
}

// The migration records the lines pass done on a database that holds no search item, whose fill
// will write every row with its lines, and not begun on one that holds a row; and it leaves the
// words refresh's record as it was, so the two passes stay apart.
//
// Negative control: a migration that inserts the record begun everywhere writes the lines into the
// words refresh's pass; one that reopens search_items_refresh fails the second subtest's refresh.
func TestTheIssuePullRequestsMigrationRecordsTheLinesPass(t *testing.T) {
	t.Parallel()
	t.Run("a database with no search item reads done", func(t *testing.T) {
		t.Parallel()
		store := openMigratedTestStore(t, latestVersion)
		if begun, done, completed := searchItemsLinesRecord(t, store); !begun || !done || !completed {
			t.Fatalf("the lines pass's record = (begun %v, done %v, completed_at set %v), want all three", begun, done, completed)
		}
	})
	t.Run("a database whose search table holds a row reads not begun", func(t *testing.T) {
		t.Parallel()
		before := migrationBefore(t, searchItemsIssuePullRequestsVersion)
		store := openMigratedTestStore(t, before)
		seedSearchItemsExec(t, store, "a row written before the lines", `
			insert into search_items (kind, id, project_key, issue_key, written_at, node_kind, node_id, name, text, search)
			values ('issue', 'SRCH-1', 'SRCH', 'SRCH-1', now(), 'issue', 'SRCH-1', 'srch 1 notes', E'SRCH-1 Notes\n',
			        to_tsvector('english', 'SRCH-1 Notes'))`)
		seedSearchItemsExec(t, store, "the refresh before it finished", `
			update search_items_refresh set kind = '', id = '', done = true, completed_at = now()`)
		migrateAbove(t, store, before, latestVersion)
		if begun, done, completed := searchItemsLinesRecord(t, store); begun || done || completed {
			t.Fatalf("the lines pass's record = (begun %v, done %v, completed_at set %v), want none", begun, done, completed)
		}
		if _, _, done, completed := searchItemsRefreshRecord(t, store); !done || !completed {
			t.Fatalf("the words refresh's record reads done %v, completed_at set %v after the migration; want it left done", done, completed)
		}
	})
}

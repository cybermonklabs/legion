package store

import (
	"slices"
	"strings"
	"testing"
)

const (
	askEndRule        = 20270101155045
	askEndQueued      = 20270101155046
	askEndQueuedFile  = "20270101155046_search_ask_end_items_queued.up.sql"
	askEndQuoting     = "Before kittiwake\n:::ask{#q}\nWrite `:::` to close it, kestrel?\n:::\nAfter guillemot\n"
	askEndClosing     = "Before puffin\n:::ask{#q}\nShould the plover nest?\n:::\nAfter gannet\n"
	askEndWithoutAsks = "No ask in the notes of the shearwater."
	askEndBare        = "Before kittiwake\n:::ask\nWhich kestrel stays?\n:::\nAfter guillemot\n"
	askEndLabelled    = "Before fulmar\n:::ask[Which one?]{#q}\nWhich skua stays?\n:::\nAfter petrel\n"
)

func TestTheAskEndRuleWritesAgainOnlyTheSearchItemsWhoseTextItChanges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, askEndRule-1)
	seedSearchItemsProject(t, db)
	issue := seedSearchItemsIssue(t, db, 1, "Tern survey")
	document := func(name string, primary bool, markdown string) string {
		id := seedSearchItemsRow(t, db, "the document "+name, `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ($1, 'SRCH', $2, $2, 'doc', $3, $4) returning id::text`, issue, name, primary, searchItemsAlice)
		seedSearchItemsVersion(t, db, id, 1, markdown)
		return id
	}
	file := func(name, text string) string {
		id := seedSearchItemsRow(t, db, "the file "+name, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ($1, 'SRCH', $2, $2, 'file', $3) returning id::text`, issue, name, searchItemsAlice)
		seedSearchItemsExec(t, db, "the version of "+name, `
			insert into artifact_versions (artifact_id, number, content, mime, size, authors)
			values ($1, 1, convert_to($2, 'UTF8'), 'text/plain', octet_length($2), '[]')`, id, text)
		seedSearchItemsExec(t, db, "the text of "+name, `update file_text set state = 'text', text = $2 where artifact_id = $1`, id, text)
		seedSearchItemsExec(t, db, "the queue row of "+name, `insert into search_items_queue (kind, item_id) values ('document', $1)`, id)
		return id
	}
	spec := document("spec.md", true, askEndQuoting)
	quoting := document("quoting.md", false, askEndQuoting)
	closing := document("closing.md", false, askEndClosing)
	withoutAsks := document("plain.md", false, askEndWithoutAsks)
	edited := document("edited.md", false, askEndQuoting)
	seedSearchItemsVersion(t, db, edited, 2, askEndClosing)
	bare := document("bare.md", false, askEndBare)
	labelled := document("labelled.md", false, askEndLabelled)
	quotingFile := file("quoting.txt", askEndQuoting)
	plainFile := file("plain.txt", askEndWithoutAsks)
	unread := file("unread.txt", askEndQuoting)
	withoutSpec := seedSearchItemsIssue(t, db, 2, "Gull count")
	seedSearchItemsVersion(t, db, seedSearchItemsSessionDocument(t, db), 2, askEndQuoting)
	drainSearchItems(t, db)
	seedSearchItemsExec(t, db, "the item of a file that search has not read", `delete from search_items where kind = 'document' and id = $1`, unread)

	changed := []string{"issue " + issue, "document " + spec, "document " + quoting, "document " + bare, "document " + quotingFile}
	left := []string{"document " + closing, "document " + withoutAsks, "document " + edited, "document " + labelled, "document " + plainFile, "issue " + withoutSpec}
	texts, before := askEndItems(t, db)
	for _, item := range changed {
		if !strings.Contains(texts[item], "kestrel") {
			t.Fatalf("before the rule, the earlier one left the rest of an ask's question in %s, so it shows no change: %q", item, texts[item])
		}
	}

	if err := db.MigrateThrough(ctx, askEndQueued); err != nil {
		t.Fatal(err)
	}
	var queued []string
	if err := db.Pool.QueryRow(ctx, `select coalesce(array_agg(distinct kind || ' ' || item_id), '{}') from search_items_queue`).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	want := slices.Clone(changed)
	slices.Sort(want)
	slices.Sort(queued)
	if !slices.Equal(queued, want) {
		t.Errorf("the migration queued %v, want each item whose text the rule changes and that search holds, %v", queued, want)
	}

	drainSearchItems(t, db)
	texts, after := askEndItems(t, db)
	for _, item := range changed {
		if strings.Contains(texts[item], "kestrel") || !strings.Contains(texts[item], "kittiwake") || !strings.Contains(texts[item], "guillemot") {
			t.Errorf("%s holds %q, want the words around its ask and none of the ask", item, texts[item])
		}
	}
	for _, item := range left {
		if after[item] != before[item] {
			t.Errorf("the worker wrote %s again, whose text the rule does not change", item)
		}
	}
	if _, held := texts["document "+unread]; held {
		t.Errorf("the worker wrote an item for %s, which search had not read", unread)
	}
}

func TestTheQueueOfTheAskEndRuleTakesNoLockThatAWriteWaitsFor(t *testing.T) {
	t.Parallel()
	locks := tableLocksOf(t, openMigratedTestStore(t, askEndRule), askEndQueuedFile)
	for lock := range strings.SplitSeq(locks, ", ") {
		if mode, _, _ := strings.Cut(lock, " on "); lock != "" && mode != "AccessShareLock" && mode != "RowExclusiveLock" {
			t.Errorf("%s takes %s; want no lock stronger than the one an insert takes", askEndQueuedFile, lock)
		}
	}
	if !strings.Contains(locks, "RowExclusiveLock on search_items_queue") {
		t.Errorf("%s took %q, without the lock of its insert into search_items_queue: the probe read no lock", askEndQueuedFile, locks)
	}
}

func askEndItems(t *testing.T, db *Store) (texts, versions map[string]string) {
	t.Helper()
	texts, versions = map[string]string{}, map[string]string{}
	rows, err := db.Pool.Query(t.Context(), `select kind || ' ' || id, text, xmin::text from search_items where kind in ('issue', 'document')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var item, text, version string
		if err := rows.Scan(&item, &text, &version); err != nil {
			t.Fatal(err)
		}
		texts[item], versions[item] = text, version
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return texts, versions
}

package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

// The search word counts' migration.
const searchWordCountsVersion = 20261219040000

// wordCountRow is one row of search_items as the word counts read it: its key, its project ("" for
// none) and the words its stored vector holds, space-separated ("" for a vector with no word).
type wordCountRow struct {
	kind, id, project, words string
}

// writeWordCountRows writes rows to search_items in one statement, as the worker's upsert writes a
// batch: a new key is inserted, a key whose project or words changed is updated, and a key whose
// row holds both already is left as it is.
func writeWordCountRows(t *testing.T, store *Store, rows ...wordCountRow) {
	t.Helper()
	kinds, ids, projects, words := make([]string, len(rows)), make([]string, len(rows)), make([]string, len(rows)), make([]string, len(rows))
	for index, row := range rows {
		kinds[index], ids[index], projects[index], words[index] = row.kind, row.id, row.project, row.words
	}
	seedSearchItemsExec(t, store, fmt.Sprintf("%d rows of search_items", len(rows)), `
		insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
		select r.kind, r.id, nullif(r.project, ''), now(), r.kind, r.id, r.words, array_to_tsvector(string_to_array(r.words, ' '))
		  from unnest($1::text[], $2::text[], $3::text[], $4::text[]) as r (kind, id, project, words)
		on conflict (kind, id) do update
		   set project_key = excluded.project_key, text = excluded.text, search = excluded.search
		 where (search_items.project_key, search_items.search) is distinct from (excluded.project_key, excluded.search)`,
		kinds, ids, projects, words)
}

// seedWordCountProjects stores the projects keys name. A project is no row of search_items, and the
// triggers read none: a project made after the migration has no row of search_word_projects.
func seedWordCountProjects(t *testing.T, store *Store, keys ...string) {
	t.Helper()
	for _, key := range keys {
		seedSearchItemsExec(t, store, "project "+key,
			`insert into projects (key, name, default_assignee) values ($1, $1, 'alice@d.example')`, key)
	}
}

// wordCountsOwedQuery is what the counts of the projects at $1 should be, counted from the rows of
// search_items they hold: every row of a project off the list, and the rows of a listed project at
// or before its cursor in key order. The test spells that rule itself rather than call the
// migration's search_word_counts_hold, so a change of the rule there changes what this compares.
// A project's item count is under the word "".
const wordCountsOwedQuery = `
	with held as (
	  select s.project_key, s.search
	    from search_items s
	    left join search_word_projects p on p.project_key = s.project_key
	   where s.project_key = any($1)
	     and (p.listed is not true or (p.cursor_kind is not null and (s.kind, s.id) <= (p.cursor_kind, p.cursor_id)))
	)
	select h.project_key, '', count(*) from held h where length(h.search) > 0 group by h.project_key
	union all
	select h.project_key, w.word, count(*) from held h cross join lateral unnest(tsvector_to_array(h.search)) as w (word)
	 group by h.project_key, w.word`

// wordCountsKeptQuery is the counts the tables keep for the projects at $1, the item count under the
// word "", each count of 0 left out, since a reader reads a missing row as 0.
const wordCountsKeptQuery = `
	select project_key, '', items from search_word_projects where project_key = any($1) and items <> 0
	union all
	select project_key, word, items from search_word_counts where project_key = any($1) and items <> 0`

// readWordCounts runs query, one of the two above, for projects and answers each count by
// "<project> <word>", "<project> (items)" for the item count.
func readWordCounts(t *testing.T, store *Store, query string, projects []string) map[string]int64 {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), query, projects)
	if err != nil {
		t.Fatalf("read the word counts of %v: %v", projects, err)
	}
	defer rows.Close()
	counts := map[string]int64{}
	for rows.Next() {
		var project, word string
		var count int64
		if err := rows.Scan(&project, &word, &count); err != nil {
			t.Fatalf("read a word count: %v", err)
		}
		counts[wordCountKey(project, word)] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the word counts of %v: %v", projects, err)
	}
	return counts
}

func wordCountKey(project, word string) string {
	if word == "" {
		return project + " (items)"
	}
	return project + " " + word
}

// requireWordCountsHoldTheirRows holds the kept counts of projects to a count of the rows they hold,
// count for count, after step.
func requireWordCountsHoldTheirRows(t *testing.T, store *Store, step string, projects ...string) {
	t.Helper()
	owed := readWordCounts(t, store, wordCountsOwedQuery, projects)
	kept := readWordCounts(t, store, wordCountsKeptQuery, projects)
	var differ []string
	for key, count := range owed {
		if kept[key] != count {
			differ = append(differ, fmt.Sprintf("%s: kept %d, the rows hold %d", key, kept[key], count))
		}
	}
	for key, count := range kept {
		if _, held := owed[key]; !held {
			differ = append(differ, fmt.Sprintf("%s: kept %d, the rows hold 0", key, count))
		}
	}
	slices.Sort(differ)
	if len(differ) > 0 {
		t.Errorf("after %s the word counts are not those of the rows they hold:\n\t%s", step, strings.Join(differ, "\n\t"))
	}
}

// requireWordCount holds one kept count: project's count of word, or its item count for "".
func requireWordCount(t *testing.T, store *Store, project, word string, want int64) {
	t.Helper()
	if got := readWordCounts(t, store, wordCountsKeptQuery, []string{project})[wordCountKey(project, word)]; got != want {
		t.Errorf("%s = %d, want %d", wordCountKey(project, word), got, want)
	}
}

// listedWordCountProjects is every project on the list the walk has not filled, by key.
func listedWordCountProjects(t *testing.T, store *Store) []string {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `select project_key from search_word_projects where listed order by project_key`)
	if err != nil {
		t.Fatalf("read the listed projects: %v", err)
	}
	defer rows.Close()
	var listed []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatalf("read a listed project: %v", err)
		}
		listed = append(listed, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the listed projects: %v", err)
	}
	return listed
}

// recountWordCounts lists each of projects again (RecountSearchWordCounts).
func recountWordCounts(t *testing.T, store *Store, projects ...string) {
	t.Helper()
	for _, project := range projects {
		if err := store.RecountSearchWordCounts(context.Background(), project); err != nil {
			t.Fatalf("recount %s: %v", project, err)
		}
	}
}

// The triggers keep a project off the list equal to a count of its rows of search_items after every
// kind of statement that writes it: an insert that holds a row with no word and a row of no
// project, an update of a row's words, a move of a row to another project and to none, an update
// that changes neither words nor project, an update that empties a row's words, an upsert that
// inserts one row, updates one and leaves one as it was, and deletes.
//
// Negative controls, each a mutation of the migration that fails the step it names: an update
// trigger that tests search alone, not project_key, fails the move to another project; an item
// count that counts a row with no word fails the first insert; no delete trigger fails the first
// delete; an update trigger that counts the new rows in without the old rows out fails the first
// update.
func TestTheWordCountTriggersKeepAProjectOffTheListEqualToItsRows(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	seedWordCountProjects(t, store, "WORDA", "WORDB")
	check := func(step string) {
		t.Helper()
		requireWordCountsHoldTheirRows(t, store, step, "WORDA", "WORDB")
	}
	exec := func(step, statement string) {
		t.Helper()
		seedSearchItemsExec(t, store, step, statement)
		check(step)
	}

	writeWordCountRows(t, store,
		wordCountRow{"issue", "WORDA-1", "WORDA", "alpha beta"},
		wordCountRow{"comment", "c1", "WORDA", "beta gamma"},
		wordCountRow{"comment", "c2", "WORDA", ""},
		wordCountRow{"document", "d1", "WORDB", "alpha delta"},
		wordCountRow{"ask", "k1", "", "alpha"},
	)
	requireWordCount(t, store, "WORDA", "beta", 2)
	requireWordCount(t, store, "WORDA", "", 2)
	requireWordCount(t, store, "WORDB", "alpha", 1)
	check("an insert of five rows, one holding no word and one of no project")

	exec("an update of one row's words",
		`update search_items set search = 'beta epsilon'::tsvector, text = 'beta epsilon' where kind = 'issue' and id = 'WORDA-1'`)
	exec("a move of a row to another project", `update search_items set project_key = 'WORDB' where kind = 'comment' and id = 'c1'`)
	requireWordCount(t, store, "WORDB", "gamma", 1)
	exec("a move of a row to no project", `update search_items set project_key = null where kind = 'document' and id = 'd1'`)
	exec("an update that changes neither words nor project",
		`update search_items set text = 'the same words', written_at = now() where kind = 'comment'`)
	exec("an update that empties a row's words", `update search_items set search = '' where kind = 'comment' and id = 'c1'`)

	writeWordCountRows(t, store,
		wordCountRow{"issue", "WORDA-1", "WORDA", "beta epsilon"},
		wordCountRow{"issue", "WORDA-2", "WORDA", "zeta beta"},
		wordCountRow{"comment", "c1", "WORDB", "gamma gamma eta"},
	)
	check("an upsert that inserts one row, updates one and leaves one as it was")

	exec("a delete of one project's rows", `delete from search_items where project_key = 'WORDA'`)
	exec("a delete of every row", `delete from search_items`)
	requireWordCount(t, store, "WORDB", "", 0)
}

// A listed project's counts hold its rows at or before its cursor alone, through inserts, updates
// and deletes on both sides of it, while a project off the list beside it is kept whole: the rows
// past the cursor are the walk's to count.
//
// Negative control (l of cb-hidden-rows): triggers that count a listed project's rows past its
// cursor - search_word_counts_hold answering true for a listed project - count "ahead" in WORDA and
// fail the first check.
func TestTheWordCountTriggersLeaveAListedProjectsRowsPastItsCursor(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	seedWordCountProjects(t, store, "WORDA", "WORDB")
	seedSearchItemsExec(t, store, "WORDA listed with its cursor at (comment, m)",
		`insert into search_word_projects (project_key, listed, cursor_kind, cursor_id) values ('WORDA', true, 'comment', 'm')`)
	check := func(step string) {
		t.Helper()
		requireWordCountsHoldTheirRows(t, store, step, "WORDA", "WORDB")
	}
	exec := func(step, statement string) {
		t.Helper()
		seedSearchItemsExec(t, store, step, statement)
		check(step)
	}

	writeWordCountRows(t, store,
		wordCountRow{"ask", "a1", "WORDA", "behind alpha"},
		wordCountRow{"comment", "c", "WORDA", "behind beta"},
		wordCountRow{"comment", "m", "WORDA", "behind at"},
		wordCountRow{"comment", "z", "WORDA", "ahead alpha"},
		wordCountRow{"issue", "WORDA-1", "WORDA", "ahead beta"},
		wordCountRow{"issue", "WORDB-1", "WORDB", "ahead alpha"},
	)
	requireWordCount(t, store, "WORDA", "behind", 3)
	requireWordCount(t, store, "WORDA", "", 3)
	requireWordCount(t, store, "WORDA", "ahead", 0)
	requireWordCount(t, store, "WORDB", "ahead", 1)
	check("an insert on both sides of the cursor")

	exec("an update of rows on both sides of the cursor",
		`update search_items set search = search || 'more'::tsvector where project_key = 'WORDA'`)
	exec("a move of a row behind the cursor and of one past it to the project off the list",
		`update search_items set project_key = 'WORDB' where (kind, id) in (('ask', 'a1'), ('comment', 'z'))`)
	exec("a move of a row of the project off the list to the listed one, past its cursor",
		`update search_items set project_key = 'WORDA' where kind = 'issue' and id = 'WORDB-1'`)
	exec("a delete on both sides of the cursor", `delete from search_items where (kind, id) in (('comment', 'c'), ('issue', 'WORDA-1'))`)
	requireWordCount(t, store, "WORDA", "ahead", 0)
}

// The walk fills each listed project exactly and takes it off the list, and answers the rows it
// counted. A second walk runs batch by batch, and between its batches rows of the listed projects
// and of one off the list are inserted, updated and deleted on both sides of the cursor; after
// every batch and every write the counts are those of the rows they hold, and after the last batch
// those of every row.
//
// Negative controls: a walk that counts a row at or before its project's cursor counts the rows
// the triggers counted again and fails the first check after a batch; a walk that leaves the
// cursors where they were counts each batch's rows again in the next; a walk that leaves the
// projects listed at the end of the table fails the list's check.
func TestTheWordCountsWalkFillsTheListedProjectsExactly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	projects := []string{"WORDA", "WORDB", "WORDC"}
	seedWordCountProjects(t, store, projects...)
	check := func(step string) {
		t.Helper()
		requireWordCountsHoldTheirRows(t, store, step, projects...)
	}
	writeWordCountRows(t, store,
		wordCountRow{"ask", "a10", "WORDA", "alpha early"},
		wordCountRow{"ask", "a20", "WORDB", "beta early"},
		wordCountRow{"ask", "a30", "WORDC", "gamma early"},
		wordCountRow{"comment", "c10", "WORDA", "alpha"},
		wordCountRow{"comment", "c20", "WORDA", ""},
		wordCountRow{"comment", "c30", "", "alpha"},
		wordCountRow{"document", "d10", "WORDB", "beta delta"},
		wordCountRow{"document", "d20", "WORDA", "alpha delta"},
		wordCountRow{"issue", "i10", "WORDA", "alpha late"},
		wordCountRow{"issue", "i20", "WORDB", "beta late"},
		wordCountRow{"issue", "i30", "WORDA", "gamma late"},
		wordCountRow{"message", "m10", "WORDB", "beta late"},
		wordCountRow{"message", "m20", "WORDC", "gamma late"},
	)

	recountWordCounts(t, store, "WORDA", "WORDB")
	requireWordCount(t, store, "WORDA", "", 0)
	requireWordCount(t, store, "WORDA", "alpha", 0)
	check("a recount of two projects")
	counted, err := store.FillSearchWordCounts(ctx)
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	// WORDA's a10, c10, d20, i10 and i30 and WORDB's a20, d10, i20 and m10 hold a word.
	if counted != 9 {
		t.Errorf("the walk answers %d rows counted, want 9, the rows of WORDA and WORDB that hold a word", counted)
	}
	if listed := listedWordCountProjects(t, store); len(listed) != 0 {
		t.Errorf("after the walk %v are listed, want none", listed)
	}
	requireWordCount(t, store, "WORDA", "alpha", 4)
	requireWordCount(t, store, "WORDA", "", 5)
	check("a walk to the end")

	recountWordCounts(t, store, "WORDA", "WORDB")
	for batch := 0; ; batch++ {
		if batch == 50 {
			t.Fatal("50 batches of two did not reach the end of search_items: the walk is not moving its cursors")
		}
		result, err := store.fillSearchWordCountsBatch(ctx, 2)
		if err != nil {
			t.Fatalf("batch %d: %v", batch, err)
		}
		check(fmt.Sprintf("batch %d of the walk", batch))
		if result.finished {
			break
		}
		// Every key inserted below sorts before (ask, a10), which the first batch passes, or after
		// (message, m20), the last key of the rows the walk began with, which the walk passes last.
		switch batch {
		case 0:
			writeWordCountRows(t, store,
				wordCountRow{"ask", "a00", "WORDA", "alpha behind"},
				wordCountRow{"message", "m99", "WORDB", "beta ahead"},
				wordCountRow{"ask", "a01", "WORDC", "gamma behind"},
			)
			check("an insert on both sides of the cursor")
		case 1:
			writeWordCountRows(t, store,
				wordCountRow{"ask", "a10", "WORDA", "alpha changed behind"},
				wordCountRow{"message", "m10", "WORDB", "beta changed ahead"},
			)
			check("an update on both sides of the cursor")
		case 2:
			seedSearchItemsExec(t, store, "a delete on both sides of the cursor",
				`delete from search_items where (kind, id) in (('ask', 'a00'), ('issue', 'i30'))`)
			check("a delete on both sides of the cursor")
		case 3:
			seedSearchItemsExec(t, store, "a move of a row behind the cursor and of one past it to the other listed project",
				`update search_items set project_key = case when kind = 'ask' then 'WORDB' else 'WORDA' end
				  where (kind, id) in (('ask', 'a10'), ('message', 'm99'))`)
			check("a move of rows on both sides of the cursor")
		}
	}
	if listed := listedWordCountProjects(t, store); len(listed) != 0 {
		t.Errorf("after the walk by batches %v are listed, want none", listed)
	}
	check("a walk by batches with writes between them")
}

// A project listed again while the walk is partway through the table is filled exactly by the same
// walk, which starts its next batch after the smallest listed cursor, the start of the table, and
// so counts the recounted project's rows behind the other's cursor too.
//
// Negative control (p of cb-hidden-rows): a walk that resumes from its own place, past the largest
// listed cursor or the cursor it last moved, leaves WORDB's early rows uncounted and fails the
// last check.
func TestARecountListedMidWalkEndsExact(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	seedWordCountProjects(t, store, "WORDA", "WORDB")
	writeWordCountRows(t, store,
		wordCountRow{"ask", "a10", "WORDA", "alpha"},
		wordCountRow{"ask", "a20", "WORDB", "early beta"},
		wordCountRow{"ask", "a30", "WORDB", "early"},
		wordCountRow{"comment", "c10", "WORDA", "alpha"},
		wordCountRow{"comment", "c20", "WORDB", "early beta"},
		wordCountRow{"document", "d10", "WORDA", "alpha"},
		wordCountRow{"document", "d20", "WORDB", "late beta"},
		wordCountRow{"issue", "i10", "WORDA", "alpha"},
		wordCountRow{"issue", "i20", "WORDB", "late"},
	)
	recountWordCounts(t, store, "WORDA")
	for batch := range 3 {
		if result, err := store.fillSearchWordCountsBatch(ctx, 2); err != nil || result.finished {
			t.Fatalf("batch %d = finished %v, %v; want a walk still partway", batch, result.finished, err)
		}
	}
	var cursorKind, cursorID *string
	if err := store.Pool.QueryRow(ctx, `select cursor_kind, cursor_id from search_word_projects where project_key = 'WORDA'`).
		Scan(&cursorKind, &cursorID); err != nil {
		t.Fatalf("read WORDA's cursor: %v", err)
	}
	if cursorKind == nil || *cursorKind == "ask" {
		t.Fatalf("WORDA's cursor after three batches of two is (%v, %v), want one past the ask kind, where WORDB's early rows lie behind it",
			cursorKind, cursorID)
	}

	recountWordCounts(t, store, "WORDB")
	requireWordCount(t, store, "WORDB", "early", 0)
	requireWordCountsHoldTheirRows(t, store, "a recount of WORDB while WORDA's walk is partway", "WORDA", "WORDB")
	if _, err := store.FillSearchWordCounts(ctx); err != nil {
		t.Fatalf("walk to the end: %v", err)
	}
	if listed := listedWordCountProjects(t, store); len(listed) != 0 {
		t.Errorf("after the walk %v are listed, want none", listed)
	}
	requireWordCount(t, store, "WORDB", "early", 3)
	requireWordCount(t, store, "WORDB", "", 5)
	requireWordCountsHoldTheirRows(t, store, "the walk's end", "WORDA", "WORDB")
}

// A statement that would take a project's counts below zero, a count that a write made without the
// triggers left wrong, still succeeds: the triggers list that project for the walk to recount,
// with no counts and its cursor at the start, record the relist on its row (relists, and
// relisted_word, empty for the item count), and apply the statement's changes to its other projects;
// the walk then fills the project to its rows again, and its last batch names each project it
// takes off the list that a statement relisted. Once at a word count deleted by hand, beside a
// project whose changes apply, and once at an item count set to 0 by hand. A recount by hand
// changes no relist record, and SearchWordCountsRelists answers the relists of every project
// together: 0 before the first, 2 after both.
//
// Negative control: a search_word_counts_add that applies every project's changes fails the
// first delete on the check (items >= 0); one that recounts every project of the statement
// leaves WORDB listed and fails the list's check; one that records no relist fails WORDA's
// record; a RecountSearchWordCounts that counts a relist fails WORDC's; and a
// SearchWordCountsRelists that counts the listed projects fails the last check.
func TestAStatementThatWouldTakeACountBelowZeroListsItsProjectForTheWalk(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	seedWordCountProjects(t, store, "WORDA", "WORDB", "WORDC")
	writeWordCountRows(t, store,
		wordCountRow{"issue", "WORDA-1", "WORDA", "alpha beta"},
		wordCountRow{"issue", "WORDA-2", "WORDA", "beta"},
		wordCountRow{"issue", "WORDB-1", "WORDB", "beta gamma"},
		wordCountRow{"issue", "WORDB-2", "WORDB", "gamma"},
		wordCountRow{"issue", "WORDC-1", "WORDC", "epsilon"},
	)
	requireWordCountsHoldTheirRows(t, store, "the first rows", "WORDA", "WORDB", "WORDC")
	if relists, err := store.SearchWordCountsRelists(ctx); err != nil || relists != 0 {
		t.Errorf("SearchWordCountsRelists = %d, %v before any count was found wrong, want 0", relists, err)
	}
	// relistOf reads project's relist record: how many times a statement listed it again, and the
	// count it found wrong the last time, "<null>" for none.
	relistOf := func(project string) string {
		t.Helper()
		var relists int
		var word *string
		if err := store.Pool.QueryRow(ctx, `select relists, relisted_word from search_word_projects where project_key = $1`,
			project).Scan(&relists, &word); err != nil {
			t.Fatalf("read %s's relist record: %v", project, err)
		}
		if word == nil {
			return fmt.Sprintf("%d <null>", relists)
		}
		return fmt.Sprintf("%d %q", relists, *word)
	}
	// listedAtTheStart reads whether project is listed with no item and its cursor at the start.
	listedAtTheStart := func(project string) bool {
		t.Helper()
		var listed bool
		if err := store.Pool.QueryRow(ctx, `
			select listed and items = 0 and cursor_kind is null and cursor_id is null
			  from search_word_projects where project_key = $1`, project).Scan(&listed); err != nil {
			t.Fatalf("read %s's place on the list: %v", project, err)
		}
		return listed
	}

	seedSearchItemsExec(t, store, "WORDA's count of alpha deleted by hand",
		`delete from search_word_counts where project_key = 'WORDA' and word = 'alpha'`)
	seedSearchItemsExec(t, store, "a delete that would take WORDA's count of alpha below zero, beside a row of WORDB",
		`delete from search_items where (kind, id) in (('issue', 'WORDA-1'), ('issue', 'WORDB-1'))`)
	if !listedAtTheStart("WORDA") {
		t.Error("WORDA is not listed with no item and its cursor at the start after a change took its count below zero")
	}
	requireWordCount(t, store, "WORDA", "beta", 0)
	if got := relistOf("WORDA"); got != `1 "alpha"` {
		t.Errorf("WORDA's relist record = %s, want 1 \"alpha\": one statement found its count of alpha wrong", got)
	}
	if got := relistOf("WORDB"); got != "0 <null>" {
		t.Errorf("WORDB's relist record = %s, want 0 <null>: its changes applied", got)
	}
	if listed := listedWordCountProjects(t, store); !slices.Equal(listed, []string{"WORDA"}) {
		t.Errorf("after the delete %v are listed, want WORDA alone: WORDB's changes apply", listed)
	}
	requireWordCount(t, store, "WORDB", "gamma", 1)
	requireWordCountsHoldTheirRows(t, store, "the delete", "WORDA", "WORDB")

	seedSearchItemsExec(t, store, "WORDB's item count set to 0 by hand",
		`update search_word_projects set items = 0 where project_key = 'WORDB'`)
	seedSearchItemsExec(t, store, "a delete that would take WORDB's item count below zero",
		`delete from search_items where kind = 'issue' and id = 'WORDB-2'`)
	if !listedAtTheStart("WORDB") {
		t.Error("WORDB is not listed with no item and its cursor at the start after a change took its item count below zero")
	}
	requireWordCount(t, store, "WORDB", "gamma", 0)
	if got := relistOf("WORDB"); got != `1 ""` {
		t.Errorf("WORDB's relist record = %s, want 1 \"\": one statement found its item count wrong", got)
	}

	recountWordCounts(t, store, "WORDC")
	if got := relistOf("WORDC"); got != "0 <null>" {
		t.Errorf("WORDC's relist record after a recount by hand = %s, want 0 <null>: a recount by hand is no relist", got)
	}
	writeWordCountRows(t, store, wordCountRow{"issue", "WORDB-3", "WORDB", "delta"})
	var relisted []string
	for batch := 0; ; batch++ {
		if batch == 50 {
			t.Fatal("50 batches did not reach the end of search_items")
		}
		result, err := store.fillSearchWordCountsBatch(ctx, SearchWordCountsFillBatch)
		if err != nil {
			t.Fatalf("batch %d of the walk: %v", batch, err)
		}
		if result.finished {
			relisted = result.relisted
			break
		}
	}
	if want := []string{`WORDA relists=1 relisted_word="alpha"`, `WORDB relists=1 relisted_word=""`}; !slices.Equal(relisted, want) {
		t.Errorf("the walk's last batch names the relisted projects it took off the list as %q, want %q", relisted, want)
	}
	if listed := listedWordCountProjects(t, store); len(listed) != 0 {
		t.Errorf("after the walk %v are listed, want none", listed)
	}
	requireWordCount(t, store, "WORDA", "beta", 1)
	requireWordCount(t, store, "WORDB", "delta", 1)
	requireWordCount(t, store, "WORDC", "epsilon", 1)
	requireWordCountsHoldTheirRows(t, store, "the walk after the recounts", "WORDA", "WORDB", "WORDC")

	recountWordCounts(t, store, "WORDA")
	if got := relistOf("WORDA"); got != `1 "alpha"` {
		t.Errorf("WORDA's relist record after a recount by hand = %s, want 1 \"alpha\" as it was", got)
	}
	if relists, err := store.SearchWordCountsRelists(ctx); err != nil || relists != 2 {
		t.Errorf("SearchWordCountsRelists = %d, %v; want 2, WORDA's and WORDB's, and none for the recounts by hand", relists, err)
	}
}

// The walk writes, as it begins, one line for each listed project that a statement listed again for
// a count it found wrong, naming the project, how many times (relists) and the count it found wrong
// the last time (relisted_word), before its first batch, so a relist reaches the server's log when
// the walk that recounts it starts and not only when that walk ends; a project listed by a recount
// by hand, and one off the list, get none.
//
// Negative controls: a walk that writes no such line fails the first check; one that writes it for
// every listed project fails it on WORDC; one that writes it at its end fails the order's check.
func TestTheWordCountsWalkNamesEachRelistedProjectAsItBegins(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault) to read the walk's lines.
	ctx := context.Background()
	store := openTestStore(t)
	seedWordCountProjects(t, store, "WORDA", "WORDB", "WORDC")
	writeWordCountRows(t, store,
		wordCountRow{"issue", "WORDA-1", "WORDA", "alpha beta"},
		wordCountRow{"issue", "WORDA-2", "WORDA", "beta"},
		wordCountRow{"issue", "WORDB-1", "WORDB", "gamma"},
		wordCountRow{"issue", "WORDC-1", "WORDC", "epsilon"},
	)
	seedSearchItemsExec(t, store, "WORDA's count of alpha deleted by hand",
		`delete from search_word_counts where project_key = 'WORDA' and word = 'alpha'`)
	seedSearchItemsExec(t, store, "a delete that would take WORDA's count of alpha below zero",
		`delete from search_items where kind = 'issue' and id = 'WORDA-1'`)
	recountWordCounts(t, store, "WORDC")
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)

	if _, err := store.FillSearchWordCounts(ctx); err != nil {
		t.Fatalf("the walk: %v", err)
	}
	var named []string
	for _, line := range loggedLines(records, searchWordCountsWalkRelistedLine) {
		named = append(named, fmt.Sprintf("%s relists=%d relisted_word=%q", loggedAttr(t, line, "project").String(),
			loggedAttr(t, line, "relists").Int64(), loggedAttr(t, line, "relisted_word").String()))
	}
	if want := []string{`WORDA relists=1 relisted_word="alpha"`}; !slices.Equal(named, want) {
		t.Errorf("as it begins the walk names %q as relisted, want %q: a recount by hand listed WORDC, and WORDB is off the list", named, want)
	}
	var order []string
	for _, record := range records.Records() {
		if record.Message == searchWordCountsWalkRelistedLine || record.Message == searchWordCountsWalkFinishedLine {
			order = append(order, record.Message)
		}
	}
	if want := []string{searchWordCountsWalkRelistedLine, searchWordCountsWalkFinishedLine}; !slices.Equal(order, want) {
		t.Errorf("the walk wrote %q in this order, want the relisted project's line before the walk's end", order)
	}
	requireWordCountsHoldTheirRows(t, store, "the walk", "WORDA", "WORDB", "WORDC")
}

// A project made after the migration is off the list from its creation (SearchWordCountsListedSQL
// reads false for it), and its counts are kept from its first row with no walk.
//
// Negative control (n of cb-hidden-rows): a trigger on projects, or a default, that lists a new
// project leaves its first row uncounted and fails the first count.
func TestAProjectMadeAfterTheWordCountsMigrationIsKeptFromItsFirstRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	seedWordCountProjects(t, store, "WORDN")
	var listed bool
	if err := store.Pool.QueryRow(ctx, `select `+SearchWordCountsListedSQL, "WORDN").Scan(&listed); err != nil {
		t.Fatalf("read whether WORDN is listed: %v", err)
	}
	if listed {
		t.Fatal("a project made after the migration reads listed, want off the list")
	}
	writeWordCountRows(t, store, wordCountRow{"issue", "WORDN-1", "WORDN", "first words"})
	requireWordCount(t, store, "WORDN", "first", 1)
	requireWordCount(t, store, "WORDN", "", 1)
	writeWordCountRows(t, store,
		wordCountRow{"comment", "n1", "WORDN", "words again"},
		wordCountRow{"issue", "WORDN-1", "WORDN", "first edit"},
	)
	requireWordCount(t, store, "WORDN", "words", 1)
	requireWordCountsHoldTheirRows(t, store, "a new project's first rows", "WORDN")
	if owed, err := store.SearchWordCountsListed(ctx); err != nil || owed {
		t.Errorf("SearchWordCountsListed = %v, %v; want no walk owed", owed, err)
	}
}

// The migration lists every project of projects with its cursor at the start and no counts, and
// reads no row of search_items; the walk then fills them to the rows the table held before it.
//
// Negative control: a migration that lists no project leaves the rows written before it
// uncounted, which the walk then never counts, and fails the list's check; one that counts the
// rows itself fails the check that the counts are empty.
func TestTheWordCountsMigrationListsEveryProjectAtTheStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	before := migrationBefore(t, searchWordCountsVersion)
	store := openMigratedTestStore(t, before)
	seedWordCountProjects(t, store, "WORDA", "WORDB")
	writeWordCountRows(t, store,
		wordCountRow{"issue", "WORDA-1", "WORDA", "alpha beta"},
		wordCountRow{"comment", "c1", "WORDA", ""},
		wordCountRow{"document", "d1", "WORDB", "beta"},
	)
	migrateAbove(t, store, before, searchWordCountsVersion)

	rows, err := store.Pool.Query(ctx, `
		select project_key, items, listed, cursor_kind is null and cursor_id is null
		  from search_word_projects order by project_key`)
	if err != nil {
		t.Fatalf("read the list: %v", err)
	}
	var got []string
	for rows.Next() {
		var project string
		var items int64
		var listed, atStart bool
		if err := rows.Scan(&project, &items, &listed, &atStart); err != nil {
			t.Fatalf("read the list: %v", err)
		}
		got = append(got, fmt.Sprintf("%s items %d listed %v at the start %v", project, items, listed, atStart))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the list: %v", err)
	}
	want := []string{"WORDA items 0 listed true at the start true", "WORDB items 0 listed true at the start true"}
	if !slices.Equal(got, want) {
		t.Errorf("after the migration search_word_projects holds %q, want %q", got, want)
	}
	var words int64
	if err := store.Pool.QueryRow(ctx, `select count(*) from search_word_counts`).Scan(&words); err != nil || words != 0 {
		t.Errorf("after the migration search_word_counts holds %d rows (%v), want none: it reads no row of search_items", words, err)
	}
	if owed, err := store.SearchWordCountsListed(ctx); err != nil || !owed {
		t.Errorf("SearchWordCountsListed = %v, %v; want a walk owed", owed, err)
	}

	if counted, err := store.FillSearchWordCounts(ctx); err != nil || counted != 2 {
		t.Fatalf("the walk = %d, %v; want 2 rows, WORDA-1 and d1", counted, err)
	}
	if listed := listedWordCountProjects(t, store); len(listed) != 0 {
		t.Errorf("after the walk %v are listed, want none", listed)
	}
	requireWordCount(t, store, "WORDA", "beta", 1)
	requireWordCount(t, store, "WORDB", "beta", 1)
	requireWordCountsHoldTheirRows(t, store, "the walk after the migration", "WORDA", "WORDB")
}

// The migration takes the search items lock in its two-key form, the store's one statement for it
// (lockSearchItemsQuery), before it creates the triggers and makes the list, so no writer's batch
// commits between the two.
//
// Negative control: the one-key form, pg_advisory_xact_lock(hashtext('dispatch-search-items')),
// another lock that no writer takes, fails it, and so does the lock taken after the triggers.
func TestTheWordCountsMigrationTakesTheSearchItemsLockBeforeItsTriggers(t *testing.T) {
	t.Parallel()
	sql, err := migrationFiles.ReadFile("migrations/20261219040000_search_word_counts.up.sql")
	if err != nil {
		t.Fatalf("read %d: %v", searchWordCountsVersion, err)
	}
	text := string(sql)
	lock := strings.Index(text, "\n"+lockSearchItemsQuery+";")
	trigger := strings.Index(text, "\ncreate trigger ")
	list := strings.Index(text, "\ninsert into public.search_word_projects")
	if lock < 0 || trigger < 0 || list < 0 || lock > trigger || lock > list {
		t.Errorf("the migration takes the search items lock (%q) at %d, creates its first trigger at %d and makes the list at %d: "+
			"want the lock first, as a statement of its own", lockSearchItemsQuery, lock, trigger, list)
	}
}

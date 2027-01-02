package store

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const searchWordCountsVersion = 20261219040000

type wordCountRow struct {
	kind, id, project, words string
}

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

func seedWordCountProjects(t *testing.T, store *Store, keys ...string) {
	t.Helper()
	for _, key := range keys {
		seedSearchItemsExec(t, store, "project "+key,
			`insert into projects (key, name, default_assignee) values ($1, $1, 'alice@d.example')`, key)
	}
}

const wordCountsOwedQuery = `
	with held as (
	  select s.project_key, s.search
	    from search_items s
	    left join search_word_projects p on p.project_key = s.project_key
	   where s.project_key = any($1)
	     and (p.listed is not true or (s.kind, s.id) <= (p.cursor_kind, p.cursor_id))
	)
	select h.project_key, '', count(*) from held h where length(h.search) > 0 group by h.project_key
	union all
	select h.project_key, w.word, count(*) from held h cross join lateral unnest(tsvector_to_array(h.search)) as w (word)
	 group by h.project_key, w.word`

const wordCountsKeptQuery = `
	with kept (project_key, word, items) as (
	  select project_key, '', items from search_word_projects
	  union all
	  select project_key, word, items from search_word_counts
	  union all
	  select project_key, '', items from search_word_changes
	  union all
	  select c.project_key, u.word, u.change from search_word_changes c cross join lateral unnest(c.words, c.changes) as u (word, change)
	)
	select project_key, word, sum(items) from kept where project_key = any($1) group by project_key, word having sum(items) <> 0`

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

func requireWordCountsHoldTheirRows(t *testing.T, store *Store, step string, projects ...string) {
	t.Helper()
	requireWordCountsOf(t, store, wordCountsKeptQuery, step, projects...)
}

func requireWordCountsOf(t *testing.T, store *Store, query, step string, projects ...string) {
	t.Helper()
	owed := readWordCounts(t, store, wordCountsOwedQuery, projects)
	kept := readWordCounts(t, store, query, projects)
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

func requireWordCount(t *testing.T, store *Store, project, word string, want int64) {
	t.Helper()
	if got := readWordCounts(t, store, wordCountsKeptQuery, []string{project})[wordCountKey(project, word)]; got != want {
		t.Errorf("%s = %d, want %d", wordCountKey(project, word), got, want)
	}
}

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

func recountWordCounts(t *testing.T, store *Store, projects ...string) {
	t.Helper()
	for _, project := range projects {
		if err := store.RecountSearchWordCounts(context.Background(), project); err != nil {
			t.Fatalf("recount %s: %v", project, err)
		}
	}
}

func beginSearchItemsWrite(ctx context.Context, t *testing.T, store *Store, statement string) pgx.Tx {
	t.Helper()
	writer, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writer: %v", err)
	}
	t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
	if _, err := writer.Exec(ctx, lockSearchItemsQuery); err != nil {
		t.Fatalf("take the writer's search items lock: %v", err)
	}
	if _, err := writer.Exec(ctx, statement); err != nil {
		t.Fatalf("write a row in the open writer: %v", err)
	}
	return writer
}

func commitOnceWaitedFor(ctx context.Context, t *testing.T, store *Store, writer pgx.Tx, run func(other *Store) error) {
	t.Helper()
	other := &Store{Pool: otherProcessPool(t, store, 1)}
	ended := make(chan error, 1)
	go func() { ended <- run(other) }()
	holdUntilWaitedFor(t, store, 0, "%", func() bool { return len(ended) > 0 })
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the writer: %v", err)
	}
	if err := testwait.Receive(t, "the transaction that met the writer to end", ended); err != nil {
		t.Fatalf("run beside the writer: %v", err)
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

// A statement reads and writes no total, so a transaction that holds an old snapshot makes no later
// statement slower. The pass after it fetches the count of each word the statement changed that has
// one, once in the merge and, where the statement counted a row out, once in the check of a count below
// zero, and no other count: under a plan made for the pass's values and under one the session made for
// a small write and keeps, where the last analyze saw every count, two, one or none.
//
// Negative controls: without migration 20270102060000 a statement writes the totals itself. Without the
// function's setting a plan scans the table. With
// plain equalities in its two joins, and hash joins, merge joins and materialized rows off too, the
// plans kept from one count and from none walk the whole primary key for each changed word, which
// the index counts as one scan a word.
func TestAStatementTouchesNoTotalAndItsPassOnlyThoseOfTheWordsItChanged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	seedWordCountProjects(t, store, "WORDA")
	seedSearchItemsExec(t, store, "the statistics of the word counts kept to this test's analyze",
		`alter table search_word_counts set (autovacuum_enabled = false)`)
	const words = 3000
	wordsOf := func(prefix string, n int) string {
		all := make([]string, n)
		for i := range all {
			all[i] = fmt.Sprintf("%s%05d", prefix, i)
		}
		return strings.Join(all, " ")
	}
	const (
		insert = `insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
			values ('document', $1, 'WORDA', now(), 'document', $1, '', array_to_tsvector(string_to_array($2, ' ')))`
		update = `update search_items set search = array_to_tsvector(string_to_array($2, ' ')) where kind = 'document' and id = $1`
		remove = `delete from search_items where kind = 'document' and id = $1`
	)
	requireFetches := func(mode, seen string, emptied bool, kept string) {
		t.Helper()
		tx, err := store.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the writes: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		exec := func(statement string, args ...any) {
			t.Helper()
			if _, err := tx.Exec(ctx, statement, args...); err != nil {
				t.Fatalf("%s, %s at the analyze: %.80s: %v", mode, seen, statement, err)
			}
		}
		const pass = `select public.search_word_changes_apply(500)`
		written := func(statement string, args ...any) {
			t.Helper()
			exec(statement, args...)
			exec(pass)
		}
		reads := func() (scanned, fetched, wrote int64) {
			t.Helper()
			if err := tx.QueryRow(ctx, `select coalesce(c.seq_tup_read, 0), coalesce(c.idx_tup_fetch, 0),
				c.n_tup_ins + c.n_tup_upd + c.n_tup_del + p.n_tup_ins + p.n_tup_upd + p.n_tup_del
				from pg_stat_xact_user_tables c, pg_stat_xact_user_tables p
				where c.relid = 'public.search_word_counts'::regclass and p.relid = 'public.search_word_projects'::regclass`).Scan(&scanned, &fetched, &wrote); err != nil {
				t.Fatalf("read the reads and writes of the totals: %v", err)
			}
			return scanned, fetched, wrote
		}
		fill := func() {
			t.Helper()
			written(insert, "changed", wordsOf("old", words))
			written(insert, "beside", wordsOf("beside", words))
		}

		exec(`select set_config('plan_cache_mode', $1, true)`, mode)
		fill()
		if emptied {
			written(`delete from search_items`)
			written(insert, "kept", kept)
		}
		exec(`analyze search_word_counts`)
		written(insert, "small", wordsOf("small", 20))
		written(update, "small", wordsOf("little", 20))
		written(remove, "small")
		if emptied {
			fill()
		}

		for _, row := range []struct {
			name, statement string
			args            []any
			fetched         int64
		}{
			{"an insert of words that have counts", insert, []any{"second", wordsOf("old", words)}, words},
			{"an update of every word", update, []any{"changed", wordsOf("new", words)}, 2 * words},
			{"a delete", remove, []any{"changed"}, 2 * words},
		} {
			exec(`savepoint before`)
			scannedBefore, fetchedBefore, wroteBefore := reads()
			exec(row.statement, row.args...)
			if scanned, fetched, wrote := reads(); scanned != scannedBefore || fetched != fetchedBefore || wrote != wroteBefore {
				t.Errorf("%s under %s, %s at the analyze, read %d counts and wrote %d totals in its own transaction, want none",
					row.name, mode, seen, scanned-scannedBefore+fetched-fetchedBefore, wrote-wroteBefore)
			}
			exec(pass)
			scanned, fetched, _ := reads()
			if scanned, fetched = scanned-scannedBefore, fetched-fetchedBefore; scanned != 0 || fetched != row.fetched {
				t.Errorf("the pass after %s under %s, %s at the analyze, read %d rows of search_word_counts by scans of the table and fetched %d by its key, want 0 and %d",
					row.name, mode, seen, scanned, fetched, row.fetched)
			}
			exec(`rollback to savepoint before`)
		}
	}
	for _, mode := range explaintest.PlanCacheModes {
		requireFetches(mode, "every count", false, "")
		requireFetches(mode, "two counts", true, "alpha beta")
		requireFetches(mode, "one count", true, "alpha")
		requireFetches(mode, "no count", true, "")
	}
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
// those of every row. The comments' ids sort before the last ask's.
//
// Negative controls: a walk that starts a kind after the last id of the kind before finds no comment
// to end a batch at and fails; one that counts a row at or before its project's cursor counts the rows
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
		wordCountRow{"comment", "010", "WORDA", "alpha"},
		wordCountRow{"comment", "020", "WORDA", ""},
		wordCountRow{"comment", "030", "", "alpha"},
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
	counted, err := store.FillSearchWordCounts(ctx, map[string]int{})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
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

// A batch of the walk that meets a writer waits for its commit, and counts the row as the writer left
// it.
//
// Negative control: a batch that takes no search items lock counts the row's old word and fails on
// both words.
func TestAWalkBatchCountsTheRowOfTheWriterItWaitedFor(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := openTestStore(t)
	seedWordCountProjects(t, store, "WORDX")
	writeWordCountRows(t, store, wordCountRow{"issue", "WORDX-1", "WORDX", "alpha"})
	recountWordCounts(t, store, "WORDX")
	writer := beginSearchItemsWrite(ctx, t, store,
		`update search_items set text = 'beta', search = 'beta'::tsvector where id = 'WORDX-1'`)
	commitOnceWaitedFor(ctx, t, store, writer, func(other *Store) error {
		_, err := other.fillSearchWordCountsBatch(ctx, 1)
		return err
	})
	if _, err := store.FillSearchWordCounts(ctx, map[string]int{}); err != nil {
		t.Fatalf("finish the walk: %v", err)
	}
	requireWordCount(t, store, "WORDX", "alpha", 0)
	requireWordCount(t, store, "WORDX", "beta", 1)
	requireWordCountsHoldTheirRows(t, store, "a writer beside one batch", "WORDX")
}

// A recount that meets a writer waits for its commit, so the word the writer's trigger counted goes
// with the others, and the walk counts its row once.
//
// Negative control: a recount that takes no search items lock deletes the counts it can see, leaves
// the writer's, and fails on them.
func TestARecountTakesTheCountsOfTheWriterItWaitedFor(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := openTestStore(t)
	seedWordCountProjects(t, store, "WORDX")
	writeWordCountRows(t, store, wordCountRow{"issue", "WORDX-1", "WORDX", "alpha"})
	writer := beginSearchItemsWrite(ctx, t, store, `
		insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
		values ('issue', 'WORDX-2', 'WORDX', now(), 'issue', 'WORDX-2', 'beta', 'beta'::tsvector)`)
	commitOnceWaitedFor(ctx, t, store, writer, func(other *Store) error {
		return other.RecountSearchWordCounts(ctx, "WORDX")
	})
	if listed := listedWordCountProjects(t, store); !slices.Equal(listed, []string{"WORDX"}) {
		t.Errorf("after both commits %v are listed, want WORDX", listed)
	}
	requireWordCountsHoldTheirRows(t, store, "the writer and the recount both committed", "WORDX")
	if _, err := store.FillSearchWordCounts(ctx, map[string]int{}); err != nil {
		t.Fatalf("walk: %v", err)
	}
	if listed := listedWordCountProjects(t, store); len(listed) != 0 {
		t.Errorf("after the recount's walk %v are listed, want none", listed)
	}
	requireWordCount(t, store, "WORDX", "alpha", 1)
	requireWordCount(t, store, "WORDX", "beta", 1)
	requireWordCountsHoldTheirRows(t, store, "the walk after the writer and the recount", "WORDX")
}

// The counts equal their rows after every batch of the worker as it writes the first rows and takes
// edits and deletes, and of the walk with an edit between its batches.
func TestTheWordCountsHoldThroughTheWorkerAndTheWalk(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	fixture := seedSearchItems(t, database)
	seedSearchItemsIssue(t, database, 2, "The second issue")
	seedSearchItemsIssue(t, database, 3, "The third issue")
	check := func(step string) {
		t.Helper()
		requireWordCountsHoldTheirRows(t, database, step, "SRCH")
	}
	drain := func(step string) {
		t.Helper()
		for batch := range 100 {
			drained, _, _, err := database.drainSearchItemsQueueBatch(ctx, versions.HeadForm, SearchItemsAsk{Rows: 3, Files: 3}, false)
			if err != nil {
				t.Fatalf("%s, worker batch %d: %v", step, batch, err)
			}
			check(fmt.Sprintf("%s, worker batch %d", step, batch))
			if drained.Taken == 0 {
				requireSearchItems(t, storedSearchItems(t, database), expectedSearchItems(t, database))
				return
			}
		}
		t.Fatalf("%s: 100 worker batches did not finish", step)
	}
	drain("the first rows of all five source kinds")

	seedSearchItemsExec(t, database, "an issue title edit",
		`update issues set title = 'quokka' where key = 'SRCH-2'`)
	seedSearchItemsVersion(t, database, fixture.spec, 2, "The narwhal.")
	seedSearchItemsVersion(t, database, fixture.projectDocument, 3, "The axolotl.")
	seedSearchItemsExec(t, database, "a comment edit",
		`update comments set body = 'okapi', edited_at = now() where id = $1`, fixture.issueComment)
	seedSearchItemsExec(t, database, "an ask edit",
		`update asks set question = 'capybara', edited_at = now() where id = $1`, fixture.issueAsk)
	seedSearchItemsExec(t, database, "a message edit",
		`update messages set body = 'gecko', edited_at = now() where id = $1`, fixture.issueMessage)
	drain("edits of all five source kinds")
	requireWordCount(t, database, "SRCH", "quokka", 1)
	requireWordCount(t, database, "SRCH", "axolotl", 1)
	requireWordCount(t, database, "SRCH", "okapi", 1)

	seedSearchItemsExec(t, database, "a comment whose body is removed",
		`update comments set body = '', edited_at = now() where id = $1`, fixture.issueComment)
	drain("the empty comment")
	requireWordCount(t, database, "SRCH", "okapi", 0)

	for _, step := range []struct {
		name, id   string
		statements []string
	}{
		{"a comment's deletion", fixture.documentComment, []string{`delete from comments where id = $1`}},
		{"an ask's deletion", fixture.issueAsk, []string{`delete from asks where id = $1`}},
		{"a message's deletion", fixture.issueMessage, []string{`delete from messages where id = $1`}},
		{"a document's deletion", fixture.issueDocument, []string{
			`delete from artifact_versions where artifact_id = $1`,
			`delete from document_search where artifact_id = $1`,
			`delete from artifacts where id = $1`,
		}},
		{"an issue's deletion", "SRCH-2", []string{`delete from issues where key = $1`}},
	} {
		for _, statement := range step.statements {
			seedSearchItemsExec(t, database, step.name+": "+statement, statement, step.id)
		}
		drain(step.name)
	}
	requireWordCount(t, database, "SRCH", "quokka", 0)

	recountWordCounts(t, database, "SRCH")
	for batch := 0; ; batch++ {
		if batch == 50 {
			t.Fatal("50 count fill batches did not finish")
		}
		result, err := database.fillSearchWordCountsBatch(ctx, 2)
		if err != nil {
			t.Fatalf("count fill batch %d: %v", batch, err)
		}
		check(fmt.Sprintf("count fill batch %d", batch))
		if result.finished {
			break
		}
		if batch == 0 {
			seedSearchItemsExec(t, database, "an ask edited while its project is listed",
				`update asks set question = 'ibex', edited_at = now() where id = $1`, fixture.blockAsk)
			drain("an edit during the counts walk")
		}
	}
	if listed := listedWordCountProjects(t, database); len(listed) != 0 {
		t.Errorf("after filling the source rows %v are listed, want none", listed)
	}
	requireWordCount(t, database, "SRCH", "ibex", 1)
	check("the counts walk after source changes")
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
	var cursorKind, cursorID string
	if err := store.Pool.QueryRow(ctx, `select cursor_kind, cursor_id from search_word_projects where project_key = 'WORDA'`).
		Scan(&cursorKind, &cursorID); err != nil {
		t.Fatalf("read WORDA's cursor: %v", err)
	}
	if cursorKind == "" || cursorKind == "ask" {
		t.Fatalf("WORDA's cursor after three batches of two is (%v, %v), want one past the ask kind, where WORDB's early rows lie behind it",
			cursorKind, cursorID)
	}

	recountWordCounts(t, store, "WORDB")
	requireWordCount(t, store, "WORDB", "early", 0)
	requireWordCountsHoldTheirRows(t, store, "a recount of WORDB while WORDA's walk is partway", "WORDA", "WORDB")
	if _, err := store.FillSearchWordCounts(ctx, map[string]int{}); err != nil {
		t.Fatalf("walk to the end: %v", err)
	}
	if listed := listedWordCountProjects(t, store); len(listed) != 0 {
		t.Errorf("after the walk %v are listed, want none", listed)
	}
	requireWordCount(t, store, "WORDB", "early", 3)
	requireWordCount(t, store, "WORDB", "", 5)
	requireWordCountsHoldTheirRows(t, store, "the walk's end", "WORDA", "WORDB")
}

type wordCountBatchLimits struct {
	limits []int
	before map[int]func()
}

func (seen *wordCountBatchLimits) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	switch data.SQL {
	case "begin":
		if run := seen.before[len(seen.limits)]; run != nil {
			run()
		}
	case searchWordCountsEndQuery:
		seen.limits = append(seen.limits, data.Args[len(data.Args)-1].(int))
	}
	return ctx
}

func (*wordCountBatchLimits) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A walk reads one row where it starts a kind and where it starts the table, whatever size the kind
// before it reached. The clock stands still, so each batch holds the lock for no time and the size
// doubles inside a kind. The comment kind enters after a full batch that ended the asks, the document
// kind after the comments past the cursor were deleted between two batches, and the ask kind again
// after a pass of another connection relisted a project between two batches.
//
// The walk warns of that relist once, after the batch that follows it, with the count that was wrong;
// and the next walk, of the same project recounted by hand, does not warn of it again.
//
// Negative controls: a walk that takes a kind's end from a short batch reads the first comment at a
// limit of four; one that takes it from a look, after each batch, for one more row of the kind reads
// the first document at a limit of four; one that keeps its size when it starts the table again reads
// the first ask at a limit of two; one that warns only as it begins and ends logs the relist too
// late; one that forgets what it warned of logs it again.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the walks' warnings.
func TestAWalkStartsEachKindAtOneRowAndWarnsOnceOfARelistWhileItRuns(t *testing.T) {
	ctx := testwait.Context(t)
	store := openTestStore(t)
	seedWordCountProjects(t, store, "WORDA", "WORDB")
	writeWordCountRows(t, store,
		wordCountRow{"ask", "a10", "WORDA", "alpha"},
		wordCountRow{"ask", "a20", "WORDA", "alpha"},
		wordCountRow{"ask", "a30", "WORDA", "alpha"},
		wordCountRow{"comment", "c10", "WORDA", "alpha"},
		wordCountRow{"comment", "c20", "WORDB", "beta"},
		wordCountRow{"comment", "c30", "WORDB", "beta"},
		wordCountRow{"comment", "c40", "WORDA", "alpha"},
		wordCountRow{"comment", "c50", "WORDA", "alpha"},
		wordCountRow{"document", "d10", "WORDB", "beta"},
		wordCountRow{"document", "d20", "WORDB", "beta gamma"},
		wordCountRow{"issue", "i10", "WORDB", "gamma"},
	)
	recountWordCounts(t, store, "WORDA")
	var logs logtest.Recorder
	logtest.SetDefault(t, &logs)
	warned := func() []string {
		t.Helper()
		var relists []string
		for _, record := range logs.Records() {
			if record.Level == slog.LevelWarn && record.Message == searchWordCountsWalkRelistedLine {
				relists = append(relists, fmt.Sprintf("%s relists=%s relisted_word=%s", loggedAttr(t, record, "project"),
					loggedAttr(t, record, "relists"), loggedAttr(t, record, "relisted_word")))
			}
		}
		return relists
	}
	var warnedMidWalk []string
	seen := &wordCountBatchLimits{before: map[int]func(){
		4: func() {
			seedSearchItemsExec(t, store, "the comments past the cursor deleted",
				`delete from search_items where kind = 'comment' and id in ('c40', 'c50')`)
		},
		5: func() {
			applyWordCountChanges(t, store)
			seedSearchItemsExec(t, store, "WORDB's count of beta deleted by hand",
				`delete from search_word_counts where project_key = 'WORDB' and word = 'beta'`)
			seedSearchItemsExec(t, store, "a delete that would take WORDB's count of beta below zero",
				`delete from search_items where kind = 'document' and id = 'd20'`)
			applyWordCountChanges(t, store)
		},
		6: func() { warnedMidWalk = warned() },
	}}
	walk := &Store{Pool: tracedProcessPool(t, store, 1, seen)}
	walk.locking.Clock = clocktest.New(time.Unix(0, 0).UTC())
	relistsWarned := map[string]int{}
	if _, err := walk.FillSearchWordCounts(ctx, relistsWarned); err != nil {
		t.Fatalf("walk: %v", err)
	}
	if want := []int{1, 2, 1, 2, 1, 1, 2, 1, 2, 1, 1}; !slices.Equal(seen.limits, want) {
		t.Errorf("the walk's batches could read %v rows, want %v: one row at the start of the table and of each kind", seen.limits, want)
	}
	once := []string{"WORDB relists=1 relisted_word=beta"}
	if got := warned(); !slices.Equal(warnedMidWalk, once) || !slices.Equal(got, once) {
		t.Errorf("the walk warned of the relists %q by the second batch after the relist and %q by its end, want %q by both", warnedMidWalk, got, once)
	}
	if listed := listedWordCountProjects(t, store); len(listed) != 0 {
		t.Errorf("after the walk %v are listed, want none", listed)
	}
	requireWordCountsHoldTheirRows(t, store, "a walk with a relist while it ran", "WORDA", "WORDB")

	recountWordCounts(t, store, "WORDB")
	if _, err := walk.FillSearchWordCounts(ctx, relistsWarned); err != nil {
		t.Fatalf("walk again: %v", err)
	}
	if got := warned(); !slices.Equal(got, once) {
		t.Errorf("after a recount by hand and its walk the relists warned of are %q, want %q as before", got, once)
	}
	requireWordCountsHoldTheirRows(t, store, "the walk of a recount by hand", "WORDA", "WORDB")
}

// A pass that would take a project's counts below zero, a count that a write made without the
// triggers left wrong, still succeeds: it lists that project for the walk to recount, with no counts,
// no open change and its cursor at the start, records the relist on its row (relists, and
// relisted_word, empty for the item count), and adds the changes of the other projects;
// the walk then fills the project to its rows again, and its last batch names each project it
// takes off the list that a pass relisted. Once at a word count deleted by hand, beside a
// project whose changes apply, and once at an item count set to 0 by hand. A recount by hand
// changes no relist record, and SearchWordCountsOwed answers the relists of every project together:
// 0 before the first, 2 after both.
//
// Negative control: a search_word_changes_apply that applies every project's changes fails the
// first pass on the check (items >= 0); one that recounts every project of the pass
// leaves WORDB listed and fails the list's check; one that records no relist fails WORDA's
// record; a RecountSearchWordCounts that counts a relist fails WORDC's; and a SearchWordCountsOwed
// that counts the listed projects fails the last check.
func TestAPassThatWouldTakeACountBelowZeroListsItsProjectForTheWalk(t *testing.T) {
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
	if listed, relists, err := store.SearchWordCountsOwed(ctx); err != nil || listed || relists != 0 {
		t.Errorf("SearchWordCountsOwed = %v, %d, %v before any count was found wrong, want no walk owed and no relist", listed, relists, err)
	}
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
	listedAtTheStart := func(project string) bool {
		t.Helper()
		var listed bool
		if err := store.Pool.QueryRow(ctx, `
			select listed and items = 0 and cursor_kind = '' and cursor_id = ''
			  from search_word_projects where project_key = $1`, project).Scan(&listed); err != nil {
			t.Fatalf("read %s's place on the list: %v", project, err)
		}
		return listed
	}

	applyWordCountChanges(t, store)
	seedSearchItemsExec(t, store, "WORDA's count of alpha deleted by hand",
		`delete from search_word_counts where project_key = 'WORDA' and word = 'alpha'`)
	seedSearchItemsExec(t, store, "a delete that would take WORDA's count of alpha below zero, beside a row of WORDB",
		`delete from search_items where (kind, id) in (('issue', 'WORDA-1'), ('issue', 'WORDB-1'))`)
	applyWordCountChanges(t, store)
	if !listedAtTheStart("WORDA") {
		t.Error("WORDA is not listed with no item and its cursor at the start after a change took its count below zero")
	}
	requireWordCount(t, store, "WORDA", "beta", 0)
	if got := relistOf("WORDA"); got != `1 "alpha"` {
		t.Errorf("WORDA's relist record = %s, want 1 \"alpha\": one pass found its count of alpha wrong", got)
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
	applyWordCountChanges(t, store)
	if !listedAtTheStart("WORDB") {
		t.Error("WORDB is not listed with no item and its cursor at the start after a change took its item count below zero")
	}
	requireWordCount(t, store, "WORDB", "gamma", 0)
	if got := relistOf("WORDB"); got != `1 ""` {
		t.Errorf("WORDB's relist record = %s, want 1 \"\": one pass found its item count wrong", got)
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
			relisted = describeRelists(result.relisted)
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
	if listed, relists, err := store.SearchWordCountsOwed(ctx); err != nil || !listed || relists != 2 {
		t.Errorf("SearchWordCountsOwed = %v, %d, %v; want a walk owed for WORDA, and 2 relists, WORDA's and WORDB's, and none for the recounts by hand",
			listed, relists, err)
	}
}

// A project made after the migration is off the list from its creation, and its counts are kept from
// its first row with no walk.
//
// Negative control (n of cb-hidden-rows): a trigger on projects, or a default, that lists a new
// project leaves its first row uncounted and fails the first count.
func TestAProjectMadeAfterTheWordCountsMigrationIsKeptFromItsFirstRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	seedWordCountProjects(t, store, "WORDN")
	if listed := listedWordCountProjects(t, store); len(listed) != 0 {
		t.Fatalf("after a project was made %v are listed, want none", listed)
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
	if listed, relists, err := store.SearchWordCountsOwed(ctx); err != nil || listed || relists != 0 {
		t.Errorf("SearchWordCountsOwed = %v, %d, %v; want no walk owed and no relist", listed, relists, err)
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
		select project_key, items, listed, cursor_kind = '' and cursor_id = ''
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
	if listed, relists, err := store.SearchWordCountsOwed(ctx); err != nil || !listed || relists != 0 {
		t.Errorf("SearchWordCountsOwed = %v, %d, %v; want a walk owed and no relist", listed, relists, err)
	}

	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("apply the later migrations: %v", err)
	}
	if counted, err := store.FillSearchWordCounts(ctx, map[string]int{}); err != nil || counted != 2 {
		t.Fatalf("the walk = %d, %v; want 2 rows, WORDA-1 and d1", counted, err)
	}
	if listed := listedWordCountProjects(t, store); len(listed) != 0 {
		t.Errorf("after the walk %v are listed, want none", listed)
	}
	requireWordCount(t, store, "WORDA", "beta", 1)
	requireWordCount(t, store, "WORDB", "beta", 1)
	requireWordCountsHoldTheirRows(t, store, "the walk after the migration", "WORDA", "WORDB")
}

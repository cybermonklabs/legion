package textversions

import (
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
)

// keepGivenWords keeps the words that the fill passes to its two functions: it gives the table its column body again, and
// the functions the form in which they write it.
func keepGivenWords(t *testing.T, database *store.Store) {
	t.Helper()
	functions, err := fs.ReadFile(store.Migrations(), "migrations/20270102100000_search_text_version_writes.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `alter table public.search_text_versions add column body text;
		`+strings.ReplaceAll(string(functions), "create function", "create or replace function"), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("keep the words that the fill passes: %v", err)
	}
}

func TestEachVersionFindsItsWordsInTheirOnePlace(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	keepGivenWords(t, database)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()
	fill := testFiller(database, events.NewHorizon(database.Pool), io.Discard)
	toHorizon := func() {
		t.Helper()
		if err := fill.toHorizon(t.Context()); err != nil {
			t.Fatalf("fill the keyword table: %v", err)
		}
	}
	plan := func(n int) string { return fmt.Sprintf("Plan %d.\n\n%s", n, longCommentBody()) }
	const short = "The plan is in the spec."

	textversionstest.WriteIssue(t, database, broker, 2)
	for _, kind := range []string{kindComment, kindMessage} {
		writePost(t, database, broker, kind, plan(1))
		replaced := writePost(t, database, broker, kind, plan(2))
		correctPost(t, database, broker, kind, replaced.id, plan(3), false)
		correctPost(t, database, broker, kind, replaced.id, short, false)
		later, deleted := writePost(t, database, broker, kind, plan(4)), writePost(t, database, broker, kind, plan(5))
		toHorizon()
		correctPost(t, database, broker, kind, later.id, plan(6), false)
		correctPost(t, database, broker, kind, later.id, plan(6), false)
		toHorizon()
		correctPost(t, database, broker, kind, later.id, plan(7), false)
		correctPost(t, database, broker, kind, deleted.id, "", true)
	}
	moved := writePost(t, database, broker, kindMessage, plan(10))
	correctPost(t, database, broker, kindMessage, moved.id, plan(11), false)
	toHorizon()
	correctPost(t, database, broker, kindComment, moved.id, plan(12), false)
	correctPost(t, database, broker, kindComment, moved.id, short, false)
	unkept := writeComment(t, database, broker, plan(8), true)
	reviseComment(t, database, broker, unkept.id, short)
	editComment(t, database, broker, unkept.id, plan(9))
	correctPost(t, database, broker, kindComment, unkept.id, short, false)
	toHorizon()

	rows, err := database.Pool.Query(t.Context(), `
		select v.kind || ' ' || v.id || ' at ' || v.event_seq, v.body_from, v.body = `+store.TextVersionWords("v")+` is true
		  from search_text_versions v`)
	if err != nil {
		t.Fatalf("read the words of every version: %v", err)
	}
	var sources []string
	var row, source string
	var same bool
	if _, err := pgx.ForEachRow(rows, []any{&row, &source, &same}, func() error {
		sources = append(sources, source)
		if !same {
			t.Errorf("the version of %s, whose words came from %q, finds other words in their one place", row, source)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the words of every version: %v", err)
	}
	slices.Sort(sources)
	if got, want := slices.Compact(sources), []string{bodyFromBlocks, bodyFromCut, bodyFromEvent, bodyFromHistory, bodyFromRow}; !slices.Equal(got, want) {
		t.Errorf("the versions took their words from %q, want from each of %q", got, want)
	}
}

func TestTheFillFindsTheWordsBeforeAnEventInTheirOnePlace(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()
	fill := testFiller(database, events.NewHorizon(database.Pool), io.Discard)
	fillRows := func() (rows int) {
		t.Helper()
		if err := fill.toHorizon(t.Context()); err != nil {
			t.Fatalf("fill the keyword table: %v", err)
		}
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_text_versions`).Scan(&rows); err != nil {
			t.Fatalf("count the keyword table's rows: %v", err)
		}
		return rows
	}

	const title = "Audit the verifiers"
	long := longCommentBody()
	var issue textversionstest.WrittenIssue
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		issue = textversionstest.InsertIssue(t, tx, 2, title, "# Audit\n\nList each verifier.")
		textversionstest.AppendEvents(t, tx, broker, issue.Event("issue.created", title))
	})
	short, cut := writePost(t, database, broker, kindComment, "Rotate the staging key first."), writePost(t, database, broker, kindComment, long)
	before := fillRows()

	textversionstest.CommitEvents(t, database, broker, issue.Event("issue.updated", title))
	correctPost(t, database, broker, kindComment, short.id, "Rotate the staging key first.", false)
	correctPost(t, database, broker, kindComment, cut.id, long, false)
	if after := fillRows(); after != before {
		t.Errorf("a title and two comments saved with the words that they had start %d versions, want none", after-before)
	}

	const markdown = "# Audit\n\nList each verifier and its key."
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		textversionstest.AppendEvents(t, tx, broker, issue.InsertVersion(t, tx, 2, markdown))
	})
	fillRows()
	var whole bool
	if err := database.Pool.QueryRow(t.Context(), `
		select v.search = issue_search_vector(v.id, $2, $3) from search_text_versions v
		 where v.kind = 'issue' and v.id = $1 and v.spec_version = 2`, issue.Key, title, markdown).Scan(&whole); err != nil {
		t.Fatalf("read the issue's version with its second spec: %v", err)
	}
	if !whole {
		t.Error("the version that a saved spec starts is not found by the issue's title and the spec's words")
	}
}

func TestAnEditStartsAVersionWhileTheWordsBeforeItAreNotYetKept(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()
	fill := testFiller(database, events.NewHorizon(database.Pool), io.Discard)
	first, second := longCommentBody()+" The keys go to the north gate.", longCommentBody()+" The keys go to the south gate."
	comment := writeComment(t, database, broker, first, true)
	for _, body := range []string{second, first} {
		if err := fill.toHorizon(t.Context()); err != nil {
			t.Fatalf("fill the keyword table: %v", err)
		}
		correctPost(t, database, broker, kindComment, comment.id, body, false)
	}
	if _, err := database.Pool.Exec(t.Context(), `delete from text_editions
		where correction_id = (select max(e.correction_id) from text_editions e where e.comment_id = $1::uuid)`, comment.id); err != nil {
		t.Fatalf("take the newest kept words away: %v", err)
	}
	if err := fill.toHorizon(t.Context()); err != nil {
		t.Fatalf("fill the keyword table: %v", err)
	}

	rows, err := database.Pool.Query(t.Context(), `select `+store.TextVersionWords("v")+`
		  from search_text_versions v where v.kind = 'comment' and v.id = $1 order by v.event_seq`, comment.id)
	if err != nil {
		t.Fatalf("read the comment's versions: %v", err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the comment's versions: %v", err)
	}
	if !slices.EqualFunc(read, []string{first, second, first}, func(got, whole string) bool { return got != "" && strings.HasPrefix(whole, got) }) {
		t.Errorf("a comment with two edits has the versions %q, want three that find their own words or the start of them", read)
	}
}

func TestANewTitleStartsAVersionOfAnIssueWhoseLogLacksItsStart(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedProject(t, database)
	broker := events.NewBroker()
	fill := testFiller(database, events.NewHorizon(database.Pool), io.Discard)
	var issue textversionstest.WrittenIssue
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		issue = textversionstest.InsertIssue(t, tx, 1, "Rotate the signing keys", "# Rotation\n\nMove each signing key.")
		textversionstest.AppendEvents(t, tx, broker, issue.InsertVersion(t, tx, 2, "# Rotation\n\nMove each signing key to its successor."))
	})
	words := func() (read []string) {
		t.Helper()
		if err := fill.toHorizon(t.Context()); err != nil {
			t.Fatalf("fill the keyword table: %v", err)
		}
		rows, err := database.Pool.Query(t.Context(), `select coalesce(`+store.TextVersionWords("v")+`, '') from search_text_versions v order by v.event_seq`)
		if err != nil {
			t.Fatalf("read the issue's titles: %v", err)
		}
		if read, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatalf("read the issue's titles: %v", err)
		}
		return read
	}
	if got, want := words(), []string{issue.Title}; !slices.Equal(got, want) {
		t.Fatalf("before the new title the versions have the titles %q, want %q", got, want)
	}
	const title = "Retire the signing keys"
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		if _, err := tx.Exec(t.Context(), `update issues set title = $2 where key = $1`, issue.Key, title); err != nil {
			t.Fatalf("retitle the issue: %v", err)
		}
		textversionstest.AppendEvents(t, tx, broker, issue.Event("issue.updated", title))
	})
	if got, want := words(), []string{"", title}; !slices.Equal(got, want) {
		t.Errorf("after the new title the versions have the titles %q, want %q: no title for the one before, which nothing holds", got, want)
	}
}

func TestTheReReadFindsTheWordsOfAVersionInTheirOnePlace(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()
	horizon := events.NewHorizon(database.Pool)
	long := longCommentBody()
	message := writePost(t, database, broker, kindMessage, long)
	correctPost(t, database, broker, kindMessage, message.id, "Can the rotation wait for Friday?", false)
	older := testFiller(database, horizon, io.Discard)
	older.rules = &rulesVersion1

	for _, fill := range []struct {
		of     string
		by     *filler
		source string
	}{{"rules version 1", older, bodyFromRow}, {"this build", testFiller(database, horizon, io.Discard), bodyFromHistory}} {
		if err := fill.by.toHorizon(t.Context()); err != nil {
			t.Fatalf("a fill of %s: %v", fill.of, err)
		}
		var source string
		var whole bool
		if err := database.Pool.QueryRow(t.Context(), `
			select v.body_from, v.search = search_vector('', search_text($2)) and `+store.TextVersionWords("v")+` = $2
			  from search_text_versions v where v.event_id = $1`, message.event, long).Scan(&source, &whole); err != nil {
			t.Fatalf("read the message's first version: %v", err)
		}
		if source != fill.source || whole != (source == bodyFromHistory) {
			t.Errorf("after a fill of %s the message's first version comes from %q, and has its whole words: %t; want %q and %t",
				fill.of, source, whole, fill.source, fill.source == bodyFromHistory)
		}
	}
}

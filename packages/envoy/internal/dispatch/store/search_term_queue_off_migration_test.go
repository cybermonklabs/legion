package store

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

const (
	searchTermQueueOff   = 20270101032000
	searchTermTablesGone = 20270102060007
)

func TestAWriteQueuesNoSearchTermChangeOnceTheQueueIsOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, searchTermQueueOff-1)
	seedCoreWithADefaultAssignee(t, store)

	writeEveryKind := func(number int) {
		t.Helper()
		key := seedIssueWithSpec(t, ctx, store, number, "Tide tables", "The lighthouse keeper logs the tide.\n")
		// The insert into messages also makes a comment, which the last write deletes.
		for _, write := range []string{
			`insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'The keeper sleeps.')`,
			`insert into asks (issue_key, author, question, options) values ($1, '{"kind":"session","id":"s"}', 'Which lens?', '[]')`,
			`insert into messages (issue_key, author, body) values ($1, '{"kind":"session","id":"s"}', 'The lens is clean.')`,
			`update comments set body = 'The keeper wakes.' where issue_key = $1 and id not in (select id from messages)`,
			`update asks set question = 'Which lamp?' where issue_key = $1`,
			`update messages set body = 'The lamp is lit.' where issue_key = $1`,
			`update issues set title = 'Tide and current tables' where key = $1`,
			`delete from comments where issue_key = $1 and id not in (select id from messages)`,
			`delete from asks where issue_key = $1`,
			`delete from messages where issue_key = $1`,
			`delete from comments where issue_key = $1`,
		} {
			if tag, err := store.Pool.Exec(ctx, write, key); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("%s: %d rows, %v", write, tag.RowsAffected(), err)
			}
		}
	}
	queuedByWrites := func(number int) map[string]int {
		t.Helper()
		contentExec(t, store, `delete from search_term_queue`)
		writeEveryKind(number)
		rows, err := store.Pool.Query(ctx, `select kind, count(*)::int from search_term_queue group by kind`)
		if err != nil {
			t.Fatalf("read the queue: %v", err)
		}
		queued := map[string]int{}
		var kind string
		var count int
		if _, err := pgx.ForEachRow(rows, []any{&kind, &count}, func() error { queued[kind] = count; return nil }); err != nil {
			t.Fatalf("read the queue: %v", err)
		}
		return queued
	}
	functions := func() []string {
		t.Helper()
		rows, err := store.Pool.Query(ctx, `
			select concat_ws(' ', proname, proowner::regrole, 'definer', prosecdef, proconfig, 'grants', proacl)
			from pg_proc where pronamespace = 'public'::regnamespace and proname like '%\_search\_term\_queue' order by 1`)
		if err != nil {
			t.Fatalf("read the trigger functions: %v", err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the trigger functions: %v", err)
		}
		return found
	}

	before := functions()
	kinds := slices.Sorted(maps.Keys(queuedByWrites(1)))
	if want := []string{"ask", "comment", "document", "issue", "message"}; !slices.Equal(kinds, want) || len(before) != len(want) {
		t.Fatalf("before the migration the writes queue %q through the functions %q, want %q, one function for each", kinds, before, want)
	}
	if err := store.migrate(ctx, migrationsThrough(t, searchTermQueueOff)); err != nil {
		t.Fatalf("turn the queue off: %v", err)
	}
	if queued := queuedByWrites(2); len(queued) != 0 {
		t.Errorf("after the migration the writes queue %v, want nothing", queued)
	}
	if after := functions(); !slices.Equal(after, before) {
		t.Errorf("the migration left the trigger functions as\n%q, want their owner, rights, search path and grants as they were\n%q", after, before)
	}

	const named = `select concat_ws(' ',
		(select count(*) from pg_class where relkind = 'r' and relname like 'search\_term\_%'), 'tables',
		(select count(*) from pg_trigger where not tgisinternal and tgname like '%\_search\_term\_queue'), 'triggers',
		(select count(*) from pg_proc where pronamespace = 'public'::regnamespace and concat_ws(' ', proname, prosrc) like '%search\_term\_%'), 'functions')`
	contentWant(t, store, named, "3 tables 5 triggers 5 functions")
	if err := store.migrate(ctx, migrationsThrough(t, searchTermTablesGone)); err != nil {
		t.Fatalf("drop the older count of words: %v", err)
	}
	contentWant(t, store, named, "0 tables 0 triggers 0 functions")
	writeEveryKind(3)
}

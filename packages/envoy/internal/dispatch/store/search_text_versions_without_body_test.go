package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const textVersionsWithoutBody = 20270102110000

// A server of the release before still writes through the two functions that had the words, with statements that it
// prepared before the column went. Its fill holds the row of search_text_versions_fill through a batch, so the migration
// gives way to a batch that has written nothing yet, and asks for the table only between two batches.
func TestTheKeywordFillWritesOnWhileTheWordsLeaveItsTable(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, textVersionsWithoutBody-1)
	ctx := t.Context()
	execFixture(t, ctx, store, "the cursor of the fill", `insert into search_text_versions_fill (id, event_id, rules) values (1, 0, 1)`)
	older, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { older.Close(context.Background()) })
	for name, call := range map[string]string{
		"add": `select public.search_text_version_add('comment', 'c', null, 'CORE', $1::integer, $1::integer, now(), $2::text, 'event', null, null,
			to_tsvector('english', $2::text), false)`,
		"rewrite": `select public.search_text_version_rewrite('comment', 'c', $1::integer, $2::text, 'row', to_tsvector('english', $2::text))`,
	} {
		if _, err := older.Prepare(ctx, name, call); err != nil {
			t.Fatalf("prepare the call that writes (%s): %v", name, err)
		}
	}
	write := func(name string, seq int, words string) {
		t.Helper()
		var wrote bool
		if err := older.QueryRow(ctx, name, seq, words).Scan(&wrote); err != nil || !wrote {
			t.Fatalf("%s version %d: wrote it: %t, %v", name, seq, wrote, err)
		}
	}
	write("add", 1, "before the migration")

	batch, err := older.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := batch.Exec(ctx, `select from search_text_versions_fill where id = 1 for update`); err != nil {
		t.Fatalf("begin a batch as the fill does: %v", err)
	}
	fake := underLocking(store, time.Minute)
	migrated := make(chan error, 1)
	go func() {
		migrated <- store.migrate(context.WithoutCancel(ctx), migrationsThrough(t, textVersionsWithoutBody))
	}()
	awaitThePause(t, fake, 1)
	write("add", 2, "while the migration waits")
	if err := batch.Commit(ctx); err != nil {
		t.Fatalf("commit the batch: %v", err)
	}
	fake.Advance(retryPause(1))
	if err := testwait.Receive(t, "the migration to end after the batch", migrated); err != nil {
		t.Fatalf("migrate to %d: %v", textVersionsWithoutBody, err)
	}
	write("add", 3, "after the migration")
	write("rewrite", 1, "the first words again")

	if got := catalogList(t, ctx, store, `select attname::text from pg_attribute
		where attrelid = 'public.search_text_versions'::regclass and attname = 'body'`); len(got) != 0 {
		t.Errorf("the keyword table still has the column %q", got)
	}
	got := catalogList(t, ctx, store, `select event_seq || ' ' || body_from || ' ' || search::text from search_text_versions order by event_seq`)
	want := []string{"1 row 'first':2 'word':3", "2 event 'migrat':3 'wait':4", "3 event 'migrat':3"}
	if !slices.Equal(got, want) {
		t.Errorf("the keyword table holds the versions %q, want %q", got, want)
	}
}

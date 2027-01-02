package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The write counts of embeddings (migration 20261224022140_embeddings_write_counts, with the
// triggers the server installs, InstallEmbeddingsWriteCountsTriggers): three statement-level AFTER
// triggers append to embeddings_write_counts one row for each class a write statement wrote,
// stamped with the writing transaction's now(), inside that transaction.

// storeOfAVector stores the queued text of a comment's row with a vector, as the server's worker does.
func storeOfAVector(id string) string {
	return `select from embeddings_store(array['comment'], array['` + id + `'], array['[1' || repeat(',0', 1535) || ']'], 'wc-model')`
}

// storeOfABlankText stores a queued text that has nothing to embed, so no vector.
const storeOfABlankText = `select from embeddings_store(array['comment'], array['wc-settle'], array[null]::text[], 'wc-model')`

const clearOfAVector = `update embeddings set embedded_hash = null, model = null, embedded_at = null where kind = 'comment' and id = 'wc-null'`

// writeCountsUpsert is one statement that inserts wc-upsert-new and updates wc-upsert-old, the
// conflict update embeddings_enqueue makes on a text change: the update keeps the vector.
const writeCountsUpsert = `insert into embeddings (kind, id, text_snapshot, content_hash)
	values ('comment', 'wc-upsert-new', 'a new text', 'upsert-new'), ('comment', 'wc-upsert-old', 'a changed text', 'upsert-changed')
	on conflict (kind, id) do update
	set text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash, attempt_count = 0,
	    confirmed_failures = 0, next_attempt_at = now(), dead = false
	where embeddings.content_hash is distinct from excluded.content_hash`

// seedWriteCountRows inserts, in one committed statement of its own, the rows the writes below
// change: comments' rows, a kind that has no vector in meaning_vectors. It queues the texts that the
// writes store, in the same transaction, and answers its start and how many rows it inserted.
func seedWriteCountRows(t *testing.T, database *Store) (time.Time, int64) {
	t.Helper()
	started := countedTx(t, database, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedded_at)
		values
		  ('comment', 'wc-vector', 'a vector', 'h1', 'h1', 'wc-model', now()),
		  ('comment', 'wc-keep', 'a vector kept', 'h2', 'h2', 'wc-model', now()),
		  ('comment', 'wc-delete', 'a vector deleted', 'h3', 'h3', 'wc-model', now()),
		  ('comment', 'wc-settle', '   ', 'h4', null, null, null),
		  ('comment', 'wc-upsert-old', 'an old text', 'upsert-old', null, null, null),
		  ('comment', 'wc-other', 'another vector', 'h5', 'h5', 'wc-model', now()),
		  ('comment', 'wc-embed', 'a first vector', 'h6', null, null, null),
		  ('comment', 'wc-null', 'a vector removed', 'h7', 'h7', 'wc-model', now())`,
		`insert into embedding_queue (kind, id, text_snapshot, content_hash)
		 select kind, id, text_snapshot, content_hash from embeddings where id in ('wc-vector', 'wc-other', 'wc-embed', 'wc-settle')`)
	return started, 8
}

// countedTx runs statements in one transaction of its own on database, commits it and answers
// the transaction's start, now() as the transaction reads it before its first statement. It
// sleeps 20 ms between that read and the first statement, so a count stamped at any later moment
// of the transaction, its statement's start or its trigger's clock, is not that start.
func countedTx(t *testing.T, database *Store, statements ...string) time.Time {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	started := transactionStart(t, tx)
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("write %q: %v", firstLine(statement), err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
	return started
}

// transactionStart reads now() in tx, then sleeps 20 ms (countedTx says why).
func transactionStart(t *testing.T, tx pgx.Tx) time.Time {
	t.Helper()
	var started time.Time
	if err := tx.QueryRow(context.Background(), `select now()`).Scan(&started); err != nil {
		t.Fatalf("read the transaction's start: %v", err)
	}
	if _, err := tx.Exec(context.Background(), `select pg_sleep(0.02)`); err != nil {
		t.Fatalf("sleep past the transaction's start: %v", err)
	}
	return started
}

// firstLine is the first line of a statement, trimmed, for a failure to name it.
func firstLine(statement string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(statement), "\n")
	return line
}

// writeCountsAt is the counts embeddings_write_counts holds stamped at exactly at, summed by class.
func writeCountsAt(t *testing.T, database *Store, at time.Time) map[string]int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select class, sum(n)::bigint from embeddings_write_counts where at = $1 group by class`, at)
	if err != nil {
		t.Fatalf("read the counts at %s: %v", at.Format(time.RFC3339Nano), err)
	}
	counts := map[string]int64{}
	for rows.Next() {
		var class string
		var n int64
		if err := rows.Scan(&class, &n); err != nil {
			t.Fatalf("scan a count: %v", err)
		}
		counts[class] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the counts at %s: %v", at.Format(time.RFC3339Nano), err)
	}
	return counts
}

// writeCountHour is one hour of the hourly read, its start in UTC, and one class.
type writeCountHour struct {
	hour  time.Time
	class string
}

// hourlyWriteCounts is the hourly read of the counts: the rows summed by the UTC hour of their
// time and by class.
func hourlyWriteCounts(t *testing.T, database *Store) map[writeCountHour]int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select date_trunc('hour', at, 'UTC'), class, sum(n)::bigint from embeddings_write_counts group by 1, 2`)
	if err != nil {
		t.Fatalf("read the hourly counts: %v", err)
	}
	counts := map[writeCountHour]int64{}
	for rows.Next() {
		var hour time.Time
		var class string
		var n int64
		if err := rows.Scan(&hour, &class, &n); err != nil {
			t.Fatalf("scan an hourly count: %v", err)
		}
		counts[writeCountHour{hour.UTC(), class}] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the hourly counts: %v", err)
	}
	return counts
}

// hourOf is the start of the UTC hour that holds at.
func hourOf(at time.Time) time.Time {
	return at.UTC().Truncate(time.Hour)
}

// TestEmbeddingsCarriesThreeStatementTriggersThatKeepTheWriteCounts reads pg_trigger: embeddings
// carries the three triggers of the write counts, each an AFTER trigger for each statement, one
// for INSERT with a NEW TABLE, one for UPDATE with both tables and one for DELETE with an OLD
// TABLE, all enabled and all calling the one function.
func TestEmbeddingsCarriesThreeStatementTriggersThatKeepTheWriteCounts(t *testing.T) {
	t.Parallel()
	database := openWriteCountsStore(t)
	rows, err := database.Pool.Query(context.Background(), `
		select t.tgname, t.tgtype::int, t.tgenabled::text, coalesce(t.tgoldtable::text, ''), coalesce(t.tgnewtable::text, ''),
		       t.tgfoid::regproc::text
		from pg_trigger t
		where t.tgrelid = 'public.embeddings'::regclass and t.tgname like 'embeddings_write_counts_%'
		order by t.tgname`)
	if err != nil {
		t.Fatalf("read pg_trigger: %v", err)
	}
	type trigger struct {
		tgtype                      int
		enabled, old, new, function string
	}
	got := map[string]trigger{}
	for rows.Next() {
		var name string
		var tg trigger
		if err := rows.Scan(&name, &tg.tgtype, &tg.enabled, &tg.old, &tg.new, &tg.function); err != nil {
			t.Fatalf("scan pg_trigger: %v", err)
		}
		got[name] = tg
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read pg_trigger: %v", err)
	}
	// tgtype's bits (PostgreSQL's catalog/pg_trigger.h): 1 a row trigger, 2 BEFORE, 4 INSERT,
	// 8 DELETE, 16 UPDATE, 32 TRUNCATE, 64 INSTEAD OF. A statement-level AFTER trigger of one event
	// holds that event's bit alone.
	want := map[string]trigger{
		"embeddings_write_counts_insert": {4, "O", "", "n", "embeddings_write_counts_append"},
		"embeddings_write_counts_update": {16, "O", "o", "n", "embeddings_write_counts_append"},
		"embeddings_write_counts_delete": {8, "O", "o", "", "embeddings_write_counts_append"},
	}
	if !maps.Equal(got, want) {
		t.Fatalf("embeddings carries the write-count triggers %+v, want %+v", got, want)
	}
}

// countedStatement commits statement in a transaction of its own (countedTx) and answers the
// transaction's start and the rows of embeddings_write_counts the commit added, every new row
// whatever its time, by time, then class, then count.
func countedStatement(t *testing.T, database *Store, statement string) (time.Time, []writeCountRow) {
	t.Helper()
	before := writeCountRows(t, database)
	started := countedTx(t, database, statement)
	added := writeCountRows(t, database)
	for _, row := range before {
		if i := slices.IndexFunc(added, func(r writeCountRow) bool { return r.at.Equal(row.at) && r.class == row.class && r.n == row.n }); i >= 0 {
			added = slices.Delete(added, i, i+1)
		}
	}
	return started, added
}

// statementRows is the rows one statement of a transaction that started at started must add:
// one for each class of want, with its count, at that start.
func statementRows(started time.Time, want map[string]int64) []writeCountRow {
	rows := make([]writeCountRow, 0, len(want))
	for _, class := range slices.Sorted(maps.Keys(want)) {
		rows = append(rows, writeCountRow{started.UTC(), class, want[class]})
	}
	return rows
}

// sameRows reports whether a and b hold the same rows in the same order.
func sameRows(a, b []writeCountRow) bool {
	return slices.EqualFunc(a, b, func(x, y writeCountRow) bool { return x.at.Equal(y.at) && x.class == y.class && x.n == y.n })
}

// TestEachCommittedWriteToEmbeddingsCountsOnceInItsClassAtItsTransactionsStart commits each class
// of write in a transaction of its own, and reads every row the commit added: one row for each
// class the statement wrote, with its count, stamped at the transaction's start, and no other row.
// A store of a row's first vector is update_embed; a store over a vector, or a clear of one, is
// update_vector; a store of a blank text over a row with no vector is an update that keeps it; and
// an upsert that inserts one row and updates another adds one insert and one update. The seed's one
// statement of eight rows adds one row of eight inserts.
func TestEachCommittedWriteToEmbeddingsCountsOnceInItsClassAtItsTransactionsStart(t *testing.T) {
	t.Parallel()
	database := openWriteCountsStore(t)
	seeded, inserted := seedWriteCountRows(t, database)
	if got, want := writeCountRows(t, database), statementRows(seeded, map[string]int64{"insert": inserted}); !sameRows(got, want) {
		t.Fatalf("the seed of %d rows in one statement added %v, want %v", inserted, got, want)
	}
	for _, write := range []struct {
		what, statement string
		want            map[string]int64
	}{
		{"an insert", `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment', 'wc-new', 'a new row', 'new')`,
			map[string]int64{"insert": 1}},
		{"a store over a vector", storeOfAVector("wc-vector"), map[string]int64{"update_vector": 1}},
		{"a store of a row's first vector", storeOfAVector("wc-embed"), map[string]int64{"update_embed": 1}},
		{"a clear of a vector", clearOfAVector, map[string]int64{"update_vector": 1}},
		{"an update that keeps the vector, as the queue's claim", `update embeddings set next_attempt_at = now() + interval '10 minutes'
			where kind = 'comment' and id = 'wc-keep'`, map[string]int64{"update_keep": 1}},
		{"a store of a blank text", storeOfABlankText, map[string]int64{"update_keep": 1}},
		{"a delete", `delete from embeddings where kind = 'comment' and id = 'wc-delete'`, map[string]int64{"delete": 1}},
		{"an upsert that inserts one row and updates another", writeCountsUpsert, map[string]int64{"insert": 1, "update_keep": 1}},
	} {
		started, added := countedStatement(t, database, write.statement)
		if want := statementRows(started, write.want); !sameRows(added, want) {
			t.Errorf("%s added %v, want %v", write.what, added, want)
		}
	}
}

// TestAWriteThatChangesNoRowOfEmbeddingsCountsNothing makes, each in a transaction of its own,
// each write that its statement's triggers fire for with empty transition tables: an upsert whose
// every row conflicts and whose update writes nothing, an insert that conflicts on every row with
// do nothing, an update and a delete that match no row. Each commits and adds no row: no row of a
// count of 0, which the table refuses, and no row at all.
func TestAWriteThatChangesNoRowOfEmbeddingsCountsNothing(t *testing.T) {
	t.Parallel()
	database := openWriteCountsStore(t)
	seedWriteCountRows(t, database)
	for _, write := range []struct{ what, statement string }{
		{"an upsert whose every row conflicts and changes nothing", `insert into embeddings (kind, id, text_snapshot, content_hash)
			values ('comment', 'wc-upsert-old', 'an old text', 'upsert-old')
			on conflict (kind, id) do update set text_snapshot = excluded.text_snapshot
			where embeddings.content_hash is distinct from excluded.content_hash`},
		{"an insert that conflicts and does nothing", `insert into embeddings (kind, id, text_snapshot, content_hash)
			values ('comment', 'wc-keep', 'a vector kept', 'h2') on conflict (kind, id) do nothing`},
		{"an update of no row", `update embeddings set next_attempt_at = now() where kind = 'comment' and id = 'wc-none'`},
		{"a delete of no row", `delete from embeddings where kind = 'comment' and id = 'wc-none'`},
	} {
		if _, added := countedStatement(t, database, write.statement); len(added) != 0 {
			t.Errorf("%s added %v, want no row", write.what, added)
		}
	}
}

// updateRowsOfSeveralKinds seeds rows of four kinds that share one id, then updates them in one
// statement: it stores the vector of two (one where there was none) and keeps the vector of two.
// It answers the statement's transaction start and the rows it added (countedStatement).
func updateRowsOfSeveralKinds(t *testing.T, database *Store) (time.Time, []writeCountRow) {
	t.Helper()
	countedTx(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedded_at)
		values ('comment', 'wc-mixed', 'a', 'h', 'h', 'wc-model', now()),
		       ('ask', 'wc-mixed', 'a', 'h', 'h', 'wc-model', now()),
		       ('message', 'wc-mixed', 'a', 'h', null, null, null),
		       ('document', 'wc-mixed', 'a', 'h', 'h', 'wc-model', now())`)
	return countedStatement(t, database, `update embeddings
		set embedded_hash = content_hash, model = 'wc-model',
		    embedded_at = case when kind in ('comment', 'message') then now() else embedded_at end,
		    next_attempt_at = now()
		where id = 'wc-mixed'`)
}

// TestOneUpdateOfRowsOfSeveralKindsCountsEachRowInItsClass updates, in one statement, rows of four
// kinds that share one id (updateRowsOfSeveralKinds): the statement adds one row of one update that
// gives a row its first vector, one of one update that replaces a vector, and one of two updates
// that keep it, each row paired with its own old row by kind and id.
func TestOneUpdateOfRowsOfSeveralKindsCountsEachRowInItsClass(t *testing.T) {
	t.Parallel()
	database := openWriteCountsStore(t)
	started, added := updateRowsOfSeveralKinds(t, database)
	if want := statementRows(started, map[string]int64{"update_embed": 1, "update_vector": 1, "update_keep": 2}); !sameRows(added, want) {
		t.Fatalf("one update of four kinds' rows added %v, want %v", added, want)
	}
}

// TestAWriteToEmbeddingsThatRollsBackCountsNothing makes every class of write in one transaction
// and rolls it back: embeddings_write_counts holds no row more than before. The same writes then
// committed are counted, so the read sees these writes when they commit.
func TestAWriteToEmbeddingsThatRollsBackCountsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openWriteCountsStore(t)
	seedWriteCountRows(t, database)
	writes := []string{
		`insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment', 'wc-new', 'a new row', 'new')`,
		storeOfAVector("wc-vector"),
		storeOfAVector("wc-embed"),
		clearOfAVector,
		`update embeddings set next_attempt_at = now() + interval '10 minutes' where kind = 'comment' and id = 'wc-keep'`,
		storeOfABlankText,
		`delete from embeddings where kind = 'comment' and id = 'wc-delete'`,
		writeCountsUpsert,
	}
	before := hourlyWriteCounts(t, database)

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writes: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, write := range writes {
		if _, err := tx.Exec(ctx, write); err != nil {
			t.Fatalf("write %q: %v", firstLine(write), err)
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll the writes back: %v", err)
	}
	if after := hourlyWriteCounts(t, database); !maps.Equal(after, before) {
		t.Fatalf("after a rollback the counts are %v, want them as before it, %v", after, before)
	}

	started := countedTx(t, database, writes...)
	want := map[string]int64{"insert": 2, "update_embed": 1, "update_vector": 2, "update_keep": 3, "delete": 1}
	if got := writeCountsAt(t, database, started); !maps.Equal(got, want) {
		t.Fatalf("the same writes committed counted %v, want %v", got, want)
	}
}

// TestEachVectorChangeAndTheDeleteCountInTheHourTheirTransactionStarted replaces one row's vector
// in two transactions and then deletes the row in a third. Each count is stamped with its own
// transaction's start, exactly, so the hourly read puts each in the hour its transaction started:
// a test cannot move the database's clock across an hour, so it reads the stored times, and the
// real-process check (scripts/e2e/write-counts.sh) waits for a real hour boundary. The two vector
// changes stay where they were after the delete.
func TestEachVectorChangeAndTheDeleteCountInTheHourTheirTransactionStarted(t *testing.T) {
	t.Parallel()
	database := openWriteCountsStore(t)
	seeded, inserted := seedWriteCountRows(t, database)
	first := countedTx(t, database, storeOfAVector("wc-vector"))
	second := countedTx(t, database, storeOfAVector("wc-vector"))
	deleted := countedTx(t, database, `delete from embeddings where kind = 'comment' and id = 'wc-vector'`)

	for _, write := range []struct {
		what    string
		started time.Time
		want    map[string]int64
	}{
		{"the first vector change", first, map[string]int64{"update_vector": 1}},
		{"the second vector change", second, map[string]int64{"update_vector": 1}},
		{"the delete", deleted, map[string]int64{"delete": 1}},
	} {
		if got := writeCountsAt(t, database, write.started); !maps.Equal(got, write.want) {
			t.Errorf("%s counted %v at its transaction's start %s, want %v", write.what, got, write.started.Format(time.RFC3339Nano), write.want)
		}
	}
	want := map[writeCountHour]int64{{hourOf(seeded), "insert"}: inserted}
	want[writeCountHour{hourOf(first), "update_vector"}]++
	want[writeCountHour{hourOf(second), "update_vector"}]++
	want[writeCountHour{hourOf(deleted), "delete"}]++
	if got := hourlyWriteCounts(t, database); !maps.Equal(got, want) {
		t.Fatalf("the hourly read is %v, want %v", got, want)
	}
}

// TestTwoWritersThatCommitAtOnceAreBothCounted opens two transactions that each replace the vector
// of a row of their own, and commits them at once: each is counted at its own start.
func TestTwoWritersThatCommitAtOnceAreBothCounted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openWriteCountsStore(t)
	seedWriteCountRows(t, database)
	writers := make([]pgx.Tx, 2)
	starts := make([]time.Time, 2)
	for i, id := range []string{"wc-vector", "wc-other"} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin writer %d: %v", i, err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		starts[i] = transactionStart(t, tx)
		if _, err := tx.Exec(ctx, storeOfAVector(id)); err != nil {
			t.Fatalf("writer %d's update: %v", i, err)
		}
		writers[i] = tx
	}
	var wg sync.WaitGroup
	release := make(chan struct{})
	errs := make([]error, 2)
	for i, tx := range writers {
		wg.Go(func() {
			<-release
			errs[i] = tx.Commit(ctx)
		})
	}
	close(release)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("commit writer %d: %v", i, err)
		}
	}
	want := map[time.Time]map[string]int64{}
	for _, started := range starts {
		if want[started] == nil {
			want[started] = map[string]int64{}
		}
		want[started]["update_vector"]++
	}
	for started, counts := range want {
		if got := writeCountsAt(t, database, started); !maps.Equal(got, counts) {
			t.Errorf("the writers that started at %s counted %v, want %v", started.Format(time.RFC3339Nano), got, counts)
		}
	}
}

// writeCountsVectorShape is one way an update can leave a row's vector: whether the row held one,
// the SET clause of the update, and the class that the update must count.
type writeCountsVectorShape struct {
	id, what string
	embedded bool
	set      string
	want     string
}

var writeCountsVectorShapes = []writeCountsVectorShape{
	{"wc-shape-other-column", "an update of another column keeps the vector", true, "next_attempt_at = now() + interval '1 minute'", "update_keep"},
	{"wc-shape-text", "a new text beside the vector of the text before keeps it", true, "text_snapshot = 'a new text', content_hash = 'new'", "update_keep"},
	{"wc-shape-stored-again", "a vector stored again is a write of it, whatever its value", true, "embedded_at = now()", "update_vector"},
	{"wc-shape-null-to-vector", "a first vector where there was none embeds it", false, "embedded_hash = content_hash, model = 'wc-model', embedded_at = now()", "update_embed"},
	{"wc-shape-vector-to-null", "a cleared vector changes it", true, "embedded_hash = null, model = null, embedded_at = null", "update_vector"},
	{"wc-shape-null-to-null", "a clear of a row with no vector keeps it", false, "embedded_hash = null, model = null, embedded_at = null", "update_keep"},
}

// statementCounts is the counts a statement's added rows hold, by class, for a statement of a
// transaction that started at started. A row stamped at another time, or a second row of a class,
// is kept under its own key ("<class>@<time>", "<class>#2"), so it never passes as a count of the
// statement.
func statementCounts(started time.Time, added []writeCountRow) map[string]int64 {
	counts := map[string]int64{}
	for _, row := range added {
		key := row.class
		if !row.at.Equal(started) {
			key += "@" + row.at.Format(time.RFC3339Nano)
		}
		if _, ok := counts[key]; ok {
			key += "#2"
		}
		counts[key] = row.n
	}
	return counts
}

// classifyVectorShapes seeds a row for each shape, then makes each shape's update in a
// transaction of its own, and answers the counts of the rows each added (statementCounts).
func classifyVectorShapes(t *testing.T, database *Store) map[string]map[string]int64 {
	t.Helper()
	values := make([]string, 0, len(writeCountsVectorShapes))
	for _, shape := range writeCountsVectorShapes {
		vector := "null, null, null"
		if shape.embedded {
			vector = "'" + shape.id + "', 'wc-model', now()"
		}
		values = append(values, fmt.Sprintf("('comment', '%s', 'a shape', '%s', %s)", shape.id, shape.id, vector))
	}
	countedTx(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedded_at) values `+strings.Join(values, ", "))
	got := map[string]map[string]int64{}
	for _, shape := range writeCountsVectorShapes {
		started, added := countedStatement(t, database, `update embeddings set `+shape.set+` where kind = 'comment' and id = '`+shape.id+`'`)
		got[shape.id] = statementCounts(started, added)
	}
	return got
}

// TestAnUpdateCountsAVectorChangeExactlyWhenItWritesEmbeddedAt makes each shape of update: the vector
// stands in another table, so an update counts as one that changes it exactly when it changes
// embedded_at, which every store and every clear of a vector writes.
func TestAnUpdateCountsAVectorChangeExactlyWhenItWritesEmbeddedAt(t *testing.T) {
	t.Parallel()
	database := openWriteCountsStore(t)
	got := classifyVectorShapes(t, database)
	for _, shape := range writeCountsVectorShapes {
		if want := map[string]int64{shape.want: 1}; !maps.Equal(got[shape.id], want) {
			t.Errorf("%s: counted %v, want %v", shape.what, got[shape.id], want)
		}
	}
}

// replaceInWriteCountsFunction rewrites the trigger function on database with old replaced by
// replacement, as a wrong build of it would be, and fails unless the function's text holds old
// exactly once.
func replaceInWriteCountsFunction(t *testing.T, database *Store, old, replacement string) {
	t.Helper()
	ctx := context.Background()
	var definition string
	if err := database.Pool.QueryRow(ctx,
		`select pg_get_functiondef('public.embeddings_write_counts_append()'::regprocedure)`).Scan(&definition); err != nil {
		t.Fatalf("read the trigger function: %v", err)
	}
	if strings.Count(definition, old) != 1 {
		t.Fatalf("the trigger function holds %q %d times, want once:\n%s", old, strings.Count(definition, old), definition)
	}
	if _, err := database.Pool.Exec(ctx, strings.Replace(definition, old, replacement, 1)); err != nil {
		t.Fatalf("replace the trigger function: %v", err)
	}
}

// firstVector is the trigger function's test of an update that gives a row its first vector, as
// the migration writes it.
const firstVector = "when o.embedded_at is null and n.embedded_at is not null then 'update_embed'"

// TestTheVectorShapesCatchAFirstVectorCountedAsAChange is the control of update_embed: with the
// trigger function's test of a first vector removed, as a wrong build of it would be, a first
// vector counts as an update that changes the vector, and of the vector shapes
// (TestAnUpdateCountsAVectorChangeExactlyWhenItWritesEmbeddedAt) the one that gives a row with no
// vector its first one is miscounted, and no other.
func TestTheVectorShapesCatchAFirstVectorCountedAsAChange(t *testing.T) {
	t.Parallel()
	database := openWriteCountsStore(t)
	replaceInWriteCountsFunction(t, database, firstVector+"\n", "")
	got := classifyVectorShapes(t, database)
	var missed []string
	for _, shape := range writeCountsVectorShapes {
		if !maps.Equal(got[shape.id], map[string]int64{shape.want: 1}) {
			missed = append(missed, shape.id)
		}
	}
	if !slices.Equal(missed, []string{"wc-shape-null-to-vector"}) || !maps.Equal(got["wc-shape-null-to-vector"], map[string]int64{"update_vector": 1}) {
		t.Fatalf("without the test of a first vector the shapes miscounted %v (counts %v), want wc-shape-null-to-vector alone, counted as update_vector", missed, got)
	}
}

// TestTheExactRowsCatchAFunctionThatCountsWrongly is the control of the exact-row reads: a
// function that appends one row for each row an insert wrote, in place of one row of their count,
// keeps every class's total but adds three rows for a statement of three, which the read refuses;
// one that pairs an updated row with its old row by id alone counts the update of four kinds'
// rows of one id wrongly; and a function that appends a count of 0 for an insert of no row fails
// that write, which TestAWriteThatChangesNoRowOfEmbeddingsCountsNothing refuses.
func TestTheExactRowsCatchAFunctionThatCountsWrongly(t *testing.T) {
	t.Parallel()
	const insertBranch = "select 'insert', pg_catalog.count(*) from n having pg_catalog.count(*) > 0;"
	t.Run("a row for each written row", func(t *testing.T) {
		t.Parallel()
		database := openWriteCountsStore(t)
		replaceInWriteCountsFunction(t, database, insertBranch, "select 'insert', 1 from n;")
		started, added := countedStatement(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash)
			values ('comment', 'wc-a', 'a', 'h'), ('comment', 'wc-b', 'b', 'h'), ('comment', 'wc-c', 'c', 'h')`)
		if sameRows(added, statementRows(started, map[string]int64{"insert": 3})) || len(added) != 3 {
			t.Fatalf("the wrong function added %v, want three rows of one insert each, which the exact read refuses", added)
		}
	})
	t.Run("a pair joined by id alone", func(t *testing.T) {
		t.Parallel()
		database := openWriteCountsStore(t)
		replaceInWriteCountsFunction(t, database, "on n.kind = o.kind and n.id = o.id", "on n.id = o.id")
		started, added := updateRowsOfSeveralKinds(t, database)
		if sameRows(added, statementRows(started, map[string]int64{"update_embed": 1, "update_vector": 1, "update_keep": 2})) {
			t.Fatalf("the wrong function, which pairs rows by id alone, added %v, which the exact read accepts", added)
		}
	})
	t.Run("a count of no row", func(t *testing.T) {
		t.Parallel()
		database := openWriteCountsStore(t)
		replaceInWriteCountsFunction(t, database, insertBranch, "select 'insert', pg_catalog.count(*) from n;")
		countedTx(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment', 'wc-a', 'a', 'h')`)
		if _, err := database.Pool.Exec(context.Background(), `insert into embeddings (kind, id, text_snapshot, content_hash)
			values ('comment', 'wc-a', 'a', 'h') on conflict (kind, id) do nothing`); err == nil || !strings.Contains(err.Error(), "embeddings_write_counts_n_check") {
			t.Fatalf("an insert of no row under the wrong function answered %v, want the table's check to refuse a count of 0", err)
		}
	})
}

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

const embeddingsWriteCountsVersion = 20261224022140

// embeddingsWriteCountsMigrationFiles is the migration of the write counts: it creates its table,
// its index and its function, and takes no lock on an existing table.
var embeddingsWriteCountsMigrationFiles = []migrationLockSpec{
	{"20261224022140_embeddings_write_counts.up.sql", map[string][]string{}, []string{"embeddings_write_counts"}},
}

// keptByToastValue is the test of the trigger function that takes an updated row's vector as
// kept, without reading it, when the old and the new row hold the same TOAST value. The controls
// below replace it in the function's text, so it is written here exactly as the migration writes it.
const keptByToastValue = "pg_catalog.pg_column_toast_chunk_id(o.embedding) = pg_catalog.pg_column_toast_chunk_id(n.embedding)"

// writeCountsVector is the SQL of a vector(1536) whose every element is x.
func writeCountsVector(x string) string {
	return `('[' || array_to_string(array_fill(` + x + `::real, array[1536]), ',') || ']')::vector`
}

// writeCountsSettle is the queue's settle of a row whose text has nothing to embed, the SET clause
// of embedqueue's settledNothingToEmbed with the identity written out: it sets embedded_at and
// every hash and retry column, and leaves the vector null.
const writeCountsSettle = `update embeddings e set embedding = null, embedded_hash = e.content_hash,
	model = 'wc-model'::text, embedded_at = now(), attempt_count = 0, confirmed_failures = 0, dead = false,
	dead_model = null, next_attempt_at = now()
	where e.kind = 'comment' and e.id = 'wc-settle'`

// writeCountsUpsert is one statement that inserts wc-upsert-new and updates wc-upsert-old, the
// conflict update embeddings_enqueue makes on a text change: the update keeps the vector.
const writeCountsUpsert = `insert into embeddings (kind, id, text_snapshot, content_hash)
	values ('comment', 'wc-upsert-new', 'a new text', 'upsert-new'), ('comment', 'wc-upsert-old', 'a changed text', 'upsert-changed')
	on conflict (kind, id) do update
	set text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash, attempt_count = 0,
	    confirmed_failures = 0, next_attempt_at = now(), dead = false
	where embeddings.content_hash is distinct from excluded.content_hash`

// seedWriteCountRows inserts, in one committed statement of its own, the rows the writes below
// change: comments' rows, a kind no meaning-vector trigger copies. It answers the start of the
// seed's transaction and how many rows it inserted.
func seedWriteCountRows(t *testing.T, database *Store) (time.Time, int64) {
	t.Helper()
	started := countedTx(t, database, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at)
		values
		  ('comment', 'wc-vector', 'a vector', 'h1', 'h1', 'wc-model', `+writeCountsVector("0.01")+`, now()),
		  ('comment', 'wc-keep', 'a vector kept', 'h2', 'h2', 'wc-model', `+writeCountsVector("0.01")+`, now()),
		  ('comment', 'wc-delete', 'a vector deleted', 'h3', 'h3', 'wc-model', `+writeCountsVector("0.01")+`, now()),
		  ('comment', 'wc-settle', '   ', 'h4', null, null, null, null),
		  ('comment', 'wc-upsert-old', 'an old text', 'upsert-old', null, null, null, null),
		  ('comment', 'wc-other', 'another vector', 'h5', 'h5', 'wc-model', `+writeCountsVector("0.02")+`, now()),
		  ('comment', 'wc-embed', 'a first vector', 'h6', null, null, null, null),
		  ('comment', 'wc-null', 'a vector removed', 'h7', 'h7', 'wc-model', `+writeCountsVector("0.01")+`, now())`)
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

// TestTheWriteCountsMigrationTakesNoAccessExclusiveLockOnReadTables proves that applying the
// migration waits for no reader or writer of embeddings: it locks no existing table above ACCESS
// SHARE (requireMigrationsTakeNoAccessExclusiveLock says how), since the triggers, which need
// SHARE ROW EXCLUSIVE on embeddings, are the server's to install.
func TestTheWriteCountsMigrationTakesNoAccessExclusiveLockOnReadTables(t *testing.T) {
	t.Parallel()
	requireMigrationsTakeNoAccessExclusiveLock(t, embeddingsWriteCountsVersion, embeddingsWriteCountsMigrationFiles, nil)
}

// TestTheWriteCountsRemovalScriptDropsEverythingAndTheServerRestoresIt runs the migration's
// by-hand removal script as an operator would, in one transaction, with the triggers installed:
// embeddings then carries no trigger of the write counts, the function and the table are gone,
// schema_migrations no longer records the version, and a write to embeddings still commits. The
// next run of the migration runner applies the migration again, with no trigger, and the next
// install puts the three back, which count a write.
func TestTheWriteCountsRemovalScriptDropsEverythingAndTheServerRestoresIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openWriteCountsStore(t)
	script, err := migrationFiles.ReadFile("migrations/20261224022140_embeddings_write_counts.down.sql")
	if err != nil {
		t.Fatalf("read the removal script: %v", err)
	}
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Exec(ctx, string(script))
	conn.Release()
	if err != nil {
		t.Fatalf("run the removal script: %v", err)
	}
	var triggers, recorded int
	var function, table *string
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from pg_trigger where tgrelid = 'public.embeddings'::regclass and tgname like 'embeddings_write_counts_%'),
		       to_regprocedure('public.embeddings_write_counts_append()')::text, to_regclass('public.embeddings_write_counts')::text,
		       (select count(*) from schema_migrations where version = $1)`, embeddingsWriteCountsVersion).Scan(&triggers, &function, &table, &recorded); err != nil {
		t.Fatalf("read what the removal left: %v", err)
	}
	if triggers != 0 || function != nil || table != nil || recorded != 0 {
		t.Fatalf("after the removal embeddings carries %d write-count triggers, the function is %v, the table %v and schema_migrations records the version %d times, want none of them",
			triggers, function, table, recorded)
	}
	countedTx(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment', 'wc-after-removal', 'a row', 'h')`)

	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate after the removal: %v", err)
	}
	if n := writeCountTriggers(t, database); n != 0 {
		t.Fatalf("after the runner ran again embeddings carries %d write-count triggers, want none until the install", n)
	}
	if _, _, err := InstallEmbeddingsWriteCountsTriggers(ctx, database.Pool); err != nil {
		t.Fatalf("install after the runner ran again: %v", err)
	}
	started := countedTx(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment', 'wc-after-migrate', 'a row', 'h')`)
	if got := writeCountsAt(t, database, started); writeCountTriggers(t, database) != 3 || !maps.Equal(got, map[string]int64{"insert": 1}) {
		t.Fatalf("after the install an insert counted %v, want one insert under the three triggers", got)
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
// An update that gives a row with no vector its first one is update_embed; one that replaces a
// vector, or sets one to null, is update_vector; the queue's settle, which sets embedded_at and
// leaves the vector null, is an update that keeps the vector; and an upsert that inserts one row
// and updates another adds one insert and one update. The seed's one statement of eight rows adds
// one row of eight inserts.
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
		{"an update that replaces the vector", `update embeddings set embedding = ` + writeCountsVector("0.03") + `, embedded_at = now()
			where kind = 'comment' and id = 'wc-vector'`, map[string]int64{"update_vector": 1}},
		{"an update that gives a row with no vector its first one", `update embeddings set embedding = ` + writeCountsVector("0.03") + `, embedded_at = now()
			where kind = 'comment' and id = 'wc-embed'`, map[string]int64{"update_embed": 1}},
		{"an update that sets a vector to null", `update embeddings set embedding = null where kind = 'comment' and id = 'wc-null'`,
			map[string]int64{"update_vector": 1}},
		{"an update that keeps the vector, as the queue's claim", `update embeddings set next_attempt_at = now() + interval '10 minutes'
			where kind = 'comment' and id = 'wc-keep'`, map[string]int64{"update_keep": 1}},
		{"the queue's settle, which sets embedded_at with no vector", writeCountsSettle, map[string]int64{"update_keep": 1}},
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
// statement: it changes the vector of two (one where there was none) and keeps the vector of two.
// It answers the statement's transaction start and the rows it added (countedStatement).
func updateRowsOfSeveralKinds(t *testing.T, database *Store) (time.Time, []writeCountRow) {
	t.Helper()
	countedTx(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash, embedding)
		values ('comment', 'wc-mixed', 'a', 'h', `+writeCountsVector("0.01")+`),
		       ('ask', 'wc-mixed', 'a', 'h', `+writeCountsVector("0.01")+`),
		       ('message', 'wc-mixed', 'a', 'h', null),
		       ('document', 'wc-mixed', 'a', 'h', `+writeCountsVector("0.01")+`)`)
	return countedStatement(t, database, `update embeddings
		set embedding = case kind
		                  when 'comment' then `+writeCountsVector("0.02")+`
		                  when 'message' then `+writeCountsVector("0.01")+`
		                  else embedding
		                end,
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
		`update embeddings set embedding = ` + writeCountsVector("0.03") + ` where kind = 'comment' and id = 'wc-vector'`,
		`update embeddings set embedding = ` + writeCountsVector("0.03") + ` where kind = 'comment' and id = 'wc-embed'`,
		`update embeddings set embedding = null where kind = 'comment' and id = 'wc-null'`,
		`update embeddings set next_attempt_at = now() + interval '10 minutes' where kind = 'comment' and id = 'wc-keep'`,
		writeCountsSettle,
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
	first := countedTx(t, database, `update embeddings set embedding = `+writeCountsVector("0.03")+` where kind = 'comment' and id = 'wc-vector'`)
	second := countedTx(t, database, `update embeddings set embedding = `+writeCountsVector("0.04")+` where kind = 'comment' and id = 'wc-vector'`)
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
		if _, err := tx.Exec(ctx, `update embeddings set embedding = `+writeCountsVector("0.05")+` where kind = 'comment' and id = $1`, id); err != nil {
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

// writeCountsVectorShape is one way an update can leave a row's vector, from the vector the row
// held (old, SQL or null) to the new one the update writes (set, a SET clause), with the class
// that update must count. A stored vector(1536) is 6,152 bytes, which PostgreSQL always moves out
// of line (vector's storage is EXTERNAL), so no stored vector is inline; the inline side of a
// comparison is the new row of an update that writes a vector, which the update has not yet
// stored as a TOAST value, and a null vector, whose TOAST value is null too.
type writeCountsVectorShape struct {
	id, what, old, set, want string
}

var writeCountsVectorShapes = []writeCountsVectorShape{
	{"wc-shape-other-column", "an update of another column keeps the vector", writeCountsVector("0.01"), "next_attempt_at = now() + interval '1 minute'", "update_keep"},
	{"wc-shape-itself", "set embedding = embedding keeps the vector", writeCountsVector("0.01"), "embedding = embedding", "update_keep"},
	{"wc-shape-equal", "the same vector written again, as a new TOAST value, keeps it", writeCountsVector("0.01"), "embedding = " + writeCountsVector("0.01"), "update_keep"},
	{"wc-shape-another", "another vector changes it", writeCountsVector("0.01"), "embedding = " + writeCountsVector("0.02"), "update_vector"},
	{"wc-shape-null-to-vector", "a first vector where there was none embeds it", "null", "embedding = " + writeCountsVector("0.01"), "update_embed"},
	{"wc-shape-vector-to-null", "a vector set to null changes it", writeCountsVector("0.01"), "embedding = null", "update_vector"},
	{"wc-shape-null-to-null", "an update of a row with no vector that leaves it none keeps it", "null", "embedded_at = now()", "update_keep"},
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
		values = append(values, fmt.Sprintf("('comment', '%s', 'a shape', '%s', %s)", shape.id, shape.id, shape.old))
	}
	countedTx(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash, embedding) values `+strings.Join(values, ", "))
	got := map[string]map[string]int64{}
	for _, shape := range writeCountsVectorShapes {
		started, added := countedStatement(t, database, `update embeddings set `+shape.set+` where kind = 'comment' and id = '`+shape.id+`'`)
		got[shape.id] = statementCounts(started, added)
	}
	return got
}

// TestAnUpdateCountsAVectorChangeExactlyWhenTheVectorDiffers makes each shape of update: an update
// counts as one that changes the vector exactly when its old and new vector are distinct, null
// included, whether the comparison could take both from one TOAST value or had to read them.
func TestAnUpdateCountsAVectorChangeExactlyWhenTheVectorDiffers(t *testing.T) {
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

// replaceWriteCountsTest puts replacement in the place of the trigger function's test of a kept
// TOAST value (replaceInWriteCountsFunction).
func replaceWriteCountsTest(t *testing.T, database *Store, replacement string) {
	t.Helper()
	replaceInWriteCountsFunction(t, database, keptByToastValue, replacement)
}

// firstVector is the trigger function's test of an update that gives a row its first vector, as
// the migration writes it.
const firstVector = "when o.embedding is null and n.embedding is not null then 'update_embed'"

// TestTheVectorShapesCatchAFirstVectorCountedAsAChange is the control of update_embed: with the
// trigger function's test of a first vector removed, as a wrong build of it would be, a first
// vector counts as an update that changes the vector, and of the vector shapes
// (TestAnUpdateCountsAVectorChangeExactlyWhenTheVectorDiffers) the one that gives a row with no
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

// TestTheVectorShapesCatchATestThatTakesANullToastValueAsKept is the control of the shapes: a
// function that took a null TOAST value as a kept vector would read neither vector of a row whose
// new vector is not yet stored, or whose vector is or becomes null, and count it as kept. Each
// such wrong test, put in the function's place on a database of its own, counts the shapes it
// cannot see wrongly, so TestAnUpdateCountsAVectorChangeExactlyWhenTheVectorDiffers fails on it.
func TestTheVectorShapesCatchATestThatTakesANullToastValueAsKept(t *testing.T) {
	t.Parallel()
	for _, wrong := range []struct {
		name, test string
		missed     []string
	}{
		{"a null value of either side is kept", "coalesce(" + keptByToastValue + ", true)",
			[]string{"wc-shape-another", "wc-shape-null-to-vector", "wc-shape-vector-to-null"}},
		{"two null values are one value", strings.Replace(keptByToastValue, " = ", " is not distinct from ", 1),
			[]string{"wc-shape-null-to-vector"}},
	} {
		t.Run(wrong.name, func(t *testing.T) {
			t.Parallel()
			database := openWriteCountsStore(t)
			replaceWriteCountsTest(t, database, wrong.test)
			got := classifyVectorShapes(t, database)
			var missed []string
			for _, shape := range writeCountsVectorShapes {
				if !maps.Equal(got[shape.id], map[string]int64{shape.want: 1}) {
					missed = append(missed, shape.id)
				}
			}
			if !slices.Equal(missed, wrong.missed) {
				t.Fatalf("the wrong test %q miscounted the shapes %v (counts %v), want %v", wrong.test, missed, got, wrong.missed)
			}
		})
	}
}

// toastBlocksOfAKeptVectorUpdate updates next_attempt_at, and no other column, of every row of
// embeddings in one statement, on one connection, and answers the blocks of embeddings' TOAST
// table that the statement read or found in shared buffers (pg_statio_user_tables), and the
// counts of the rows the statement added (statementCounts). The statistics are flushed before
// each reading (pg_stat_force_next_flush), on the connection that made the update.
func toastBlocksOfAKeptVectorUpdate(t *testing.T, database *Store) (int64, map[string]int64) {
	t.Helper()
	ctx := context.Background()
	rowsBefore := writeCountRows(t, database)
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection: %v", err)
	}
	defer conn.Release()
	toastBlocks := func() int64 {
		if _, err := conn.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
			t.Fatalf("flush the statistics: %v", err)
		}
		var blocks int64
		if err := conn.QueryRow(ctx, `select coalesce(toast_blks_read, 0) + coalesce(toast_blks_hit, 0)
			from pg_statio_user_tables where relid = 'public.embeddings'::regclass`).Scan(&blocks); err != nil {
			t.Fatalf("read embeddings' TOAST blocks: %v", err)
		}
		return blocks
	}
	before := toastBlocks()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the update: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	started := transactionStart(t, tx)
	if _, err := tx.Exec(ctx, `update embeddings set next_attempt_at = now() + interval '1 minute'`); err != nil {
		t.Fatalf("update every row: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the update: %v", err)
	}
	blocks := toastBlocks() - before
	added := writeCountRows(t, database)
	for _, row := range rowsBefore {
		if i := slices.IndexFunc(added, func(r writeCountRow) bool { return r.at.Equal(row.at) && r.class == row.class && r.n == row.n }); i >= 0 {
			added = slices.Delete(added, i, i+1)
		}
	}
	return blocks, statementCounts(started, added)
}

// TestTheWriteCountsTouchNoToastBlockOfAnUpdateThatKeepsTheVector updates 50 rows that each hold a
// vector, which lives in embeddings' TOAST table, and changes no vector, once with the write
// counts' update trigger and once with it disabled, and counts the blocks of that TOAST table each
// update touched: read from disk or found in shared buffers, the two summed. The two updates touch
// the same number, so the trigger touches none, and the first counts 50 updates that keep the
// vector. The update itself touches each row's vector once, without the trigger too: the update is
// not HOT (next_attempt_at is a key of embeddings_pending), so it adds an entry for the new row
// version to every index of embeddings, embeddings_cosine's HNSW graph among them, and that insert
// detoasts the vector. Autovacuum is off on embeddings and its TOAST table in the test's database,
// so no vacuum or analyze touches that table between two readings. The count does not tell a read
// from a hit: on a large, cold table, a detoast that follows the index insert's finds its pages in
// shared buffers.
//
// Its control is the comparison without the test of a kept TOAST value, which detoasts both
// vectors of each row to compare them: put in the function's place on the same database, the same
// update touches more blocks of the TOAST table than the update without the trigger, and counts
// the same classes.
func TestTheWriteCountsTouchNoToastBlockOfAnUpdateThatKeepsTheVector(t *testing.T) {
	t.Parallel()
	database := openWriteCountsStore(t)
	countedTx(t, database,
		`alter table embeddings set (autovacuum_enabled = false, toast.autovacuum_enabled = false)`,
		`insert into embeddings (kind, id, text_snapshot, content_hash, embedding)
		 select 'comment', 'wc-toast-' || g, 'a vector', 'h' || g, `+writeCountsVector("0.01")+`
		 from generate_series(1, 50) g`)
	want := map[string]int64{"update_keep": 50}
	counting, counted := toastBlocksOfAKeptVectorUpdate(t, database)
	if !maps.Equal(counted, want) {
		t.Fatalf("an update of 50 rows that keeps their vectors counted %v, want %v", counted, want)
	}
	execFixture(t, context.Background(), database, "disable the write counts' update trigger",
		`alter table embeddings disable trigger embeddings_write_counts_update`)
	uncounted, _ := toastBlocksOfAKeptVectorUpdate(t, database)
	execFixture(t, context.Background(), database, "enable the write counts' update trigger",
		`alter table embeddings enable trigger embeddings_write_counts_update`)
	if counting != uncounted {
		t.Fatalf("an update of 50 rows that keeps their vectors touched %d TOAST blocks (read or hit) with the write counts' trigger and %d without it, want the same", counting, uncounted)
	}
	t.Logf("the update touched %d TOAST blocks (read or hit) with the trigger and without it", counting)

	replaceWriteCountsTest(t, database, "false")
	comparing, counted := toastBlocksOfAKeptVectorUpdate(t, database)
	if comparing <= uncounted || !maps.Equal(counted, want) {
		t.Fatalf("the control, which compares both vectors of each row, touched %d TOAST blocks (read or hit) and counted %v, want more than the %d without the trigger and %v", comparing, counted, uncounted, want)
	}
	t.Logf("the control touched %d TOAST blocks (read or hit)", comparing)
}

//go:build testhooks

package storetest

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

//nolint:paralleltest // it sets the oracle of the process.
func TestTheWriteOracleCountsEachCommitAndCatchesAMissedWrite(t *testing.T) {
	WithoutWriteOracle(t)
	ctx := t.Context()
	sent := new(SentStatements)
	pool := SentStore(t, Open(t), sent).Pool
	if _, err := pool.Exec(ctx, `
		create table oracle_items (id int);
		create function oracle_item() returns int language sql as 'insert into oracle_items values (1) returning id'
	`); err != nil {
		t.Fatal(err)
	}
	const missed = `select oracle_item()`
	run := func(end func(pgx.Tx, context.Context) error, statements ...string) (roundTrips int) {
		t.Helper()
		before := sent.RoundTripCount()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		for _, statement := range statements {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		if err := end(tx, ctx); err != nil {
			t.Fatalf("end the transaction of %q: %v", statements, err)
		}
		return sent.RoundTripCount() - before
	}
	without := run(pgx.Tx.Commit, missed)

	var out bytes.Buffer
	planted := &writeOracle{out: &out}
	store.SetWriteOracleForTest(planted.check)
	run(pgx.Tx.Commit, `select 1`)
	run(pgx.Tx.Commit, `insert into oracle_items values (2)`)
	run(pgx.Tx.Commit, `insert into request_keys (login, idempotency_key, request_digest, method, path) values ('oracle', 'k', 'd', 'POST', '/')`)
	run(pgx.Tx.Rollback, missed)
	if code := planted.exitCode(0); code != 0 || out.String() != "write oracle: 3 commits checked, 0 misses\n" {
		t.Errorf("three commits that their records state: exit %d and %q, want 0 and 3 commits checked, 0 misses", code, out.String())
	}

	out.Reset()
	if with := run(pgx.Tx.Commit, `select 1`, missed); with != without+1 {
		t.Errorf("the recorder lists %d round trips under the oracle, want %d: one more for the first statement and none for the oracle's", with, without+1)
	}
	if code := planted.exitCode(0); code != 1 {
		t.Errorf("a run with a miss exits %d, want 1", code)
	}
	for _, want := range []string{`wrote ["oracle_items"]`, `Read "select 1"`, `Read "` + missed + `"`, "write oracle: 4 commits checked, 1 misses\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the oracle's report %q lacks %q", out.String(), want)
		}
	}
	for _, statement := range sent.Statements() {
		if strings.HasPrefix(statement.SQL, writeOracleMark) {
			t.Error("the recorder lists the oracle's statement")
		}
	}
	if blind := sent.Blind(); len(blind) != 0 {
		t.Errorf("the recorder lost a connection: %q", blind)
	}
}

//nolint:paralleltest // it sets the oracle of the process.
func TestTheWriteOracleLetsTheQueueTablesLockPassWithoutAWriteAlone(t *testing.T) {
	WithoutWriteOracle(t)
	ctx := t.Context()
	pool := Open(t).Pool
	if _, err := pool.Exec(ctx, `
		create table oracle_items (id int);
		create function oracle_item() returns void language sql as 'insert into oracle_items values (1)';
		create function oracle_queue_row() returns void language sql as
			$$insert into embedding_queue (kind, id, text_snapshot, content_hash) values ('issue', 'ORCL-1', 'text', 'hash')$$;
	`); err != nil {
		t.Fatal(err)
	}
	const takesAnID = "select marking and activated_at is not null\n\t\tfrom search_upkeep_state where id for share"
	for _, transaction := range []struct {
		name, beside string
		misses       int
	}{
		{"the lock and no write", store.SaveStatementTimeout, 0},
		{"a read that the list does not hold", `select 1`, 1},
		{"a hidden insert into a table that the lock names", `select oracle_queue_row()`, 1},
		{"a hidden insert into a table that the lock does not name", `select oracle_item()`, 1},
	} {
		var out bytes.Buffer
		planted := &writeOracle{out: &out}
		restore := store.SetWriteOracleForTest(planted.check)
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			for _, statement := range []string{queueTablesLock, takesAnID, transaction.beside} {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return err
				}
			}
			return nil
		})
		restore()
		if err != nil {
			t.Fatalf("%s: %v", transaction.name, err)
		}
		if planted.checked != 1 || planted.misses != transaction.misses {
			t.Errorf("%s: %d commits checked and %d misses, want 1 and %d: %s", transaction.name, planted.checked, planted.misses, transaction.misses, out.String())
		}
	}

	listed := []store.RecordedStatement{{SQL: queueTablesLock, Class: store.Lock}, {SQL: takesAnID, Class: store.Lock}}
	if !onlyLockedQueueTables([]string{"embedding_queue", "embeddings"}, listed) {
		t.Error("the tables of the lock count as written by the listed texts")
	}
	if onlyLockedQueueTables([]string{"embedding_queue", "embeddings", "oracle_items"}, listed) {
		t.Error("a table that the lock does not name passes beside the listed texts")
	}
	if onlyLockedQueueTables([]string{"embeddings"}, listed[1:]) {
		t.Error("a table passes without the lock's own text")
	}
}

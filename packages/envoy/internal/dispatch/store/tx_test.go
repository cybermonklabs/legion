package store_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type txStatement struct {
	name   string
	send   func(ctx context.Context, tx pgx.Tx) error
	writes bool
}

func execOf(sql string) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, sql)
		return err
	}
}

func batchOf(statements ...string) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		var batch pgx.Batch
		for _, sql := range statements {
			batch.Queue(sql)
		}
		return tx.SendBatch(ctx, &batch).Close()
	}
}

const recordedWrite = `insert into tx_items (note) values ('written')`

func statementsOfEachClass() []txStatement {
	const read, lock, books = `select count(*) from tx_items`, `select id from tx_items for update`,
		`update request_keys set leased_at = leased_at where idempotency_key = 'no such key'`
	return []txStatement{
		{"a read", execOf(read), false},
		{"a row lock", execOf(lock), false},
		{"an advisory lock", execOf(`select pg_advisory_xact_lock(7304)`), false},
		{"a write of a bookkeeping table", execOf(books), false},
		{"a write", execOf(recordedWrite), true},
		{"a write read as a row", func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, recordedWrite+` returning id`).Scan(new(int64))
		}, true},
		{"a write read as rows", func(ctx context.Context, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, recordedWrite+` returning id`)
			if err != nil {
				return err
			}
			_, err = pgx.CollectRows(rows, pgx.RowTo[int64])
			return err
		}, true},
		{"a write under a select", execOf(`with written as (` + recordedWrite + ` returning id) select id from written`), true},
		{"a statement that the reader does not know", execOf(`do $$ begin ` + recordedWrite + `; end $$`), true},
		{"a copy", func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.CopyFrom(ctx, pgx.Identifier{"tx_items"}, []string{"note"}, pgx.CopyFromRows([][]any{{"copied"}}))
			return err
		}, true},
		{"a batch that reads and locks", batchOf(read, lock, books), false},
		{"a batch with one write", batchOf(read, recordedWrite, lock), true},
	}
}

func TestATransactionKnowsWhatItWrote(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := store.OpenTestStore(t).Pool
	if _, err := pool.Exec(ctx, `create table tx_items (id bigint generated always as identity, note text not null)`); err != nil {
		t.Fatal(err)
	}
	onSavepoint := func(end func(context.Context, pgx.Tx) error) func(context.Context, pgx.Tx, txStatement) error {
		return func(ctx context.Context, tx pgx.Tx, statement txStatement) error {
			savepoint, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			return errors.Join(statement.send(ctx, savepoint), end(ctx, savepoint))
		}
	}
	commit := func(ctx context.Context, tx pgx.Tx) error { return tx.Commit(ctx) }
	rollback := func(ctx context.Context, tx pgx.Tx) error { return tx.Rollback(ctx) }
	places := []struct {
		name string
		run  func(context.Context, pgx.Tx, txStatement) error
		kept bool
	}{
		{"in the transaction", func(ctx context.Context, tx pgx.Tx, statement txStatement) error { return statement.send(ctx, tx) }, true},
		{"in a savepoint that is released", onSavepoint(commit), true},
		{"in a savepoint that is rolled back", onSavepoint(rollback), false},
		{"in a savepoint that is rolled back and released", onSavepoint(store.RollbackAndRelease), false},
		{"in a savepoint left open", onSavepoint(func(context.Context, pgx.Tx) error { return nil }), true},
		{"in a savepoint whose outer one is released first", func(ctx context.Context, tx pgx.Tx, statement txStatement) error {
			outer, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			inner, err := outer.Begin(ctx)
			if err != nil {
				return err
			}
			return errors.Join(statement.send(ctx, inner), outer.Commit(ctx))
		}, true},
		{"in a savepoint whose outer one is rolled back", func(ctx context.Context, tx pgx.Tx, statement txStatement) error {
			outer, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			return errors.Join(onSavepoint(commit)(ctx, outer, statement), outer.Rollback(ctx))
		}, false},
		{"beside a savepoint that is rolled back", func(ctx context.Context, tx pgx.Tx, statement txStatement) error {
			savepoint, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			return errors.Join(execOf(recordedWrite)(ctx, savepoint), savepoint.Rollback(ctx), statement.send(ctx, tx))
		}, true},
	}
	for _, place := range places {
		for _, statement := range statementsOfEachClass() {
			t.Run(statement.name+" "+place.name, func(t *testing.T) {
				steps := 0
				stepped := store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error {
					steps++
					return nil
				})
				tx, err := pool.Begin(stepped)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if err := place.run(ctx, tx, statement); err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				want := 0
				if statement.writes && place.kept {
					want = 1
				}
				if steps != want {
					t.Errorf("the commit took its step %d times, want %d", steps, want)
				}
			})
		}
	}
}

func TestATransactionCountsWhatItsBeginSent(t *testing.T) {
	t.Parallel()
	pool := store.OpenTestStore(t).Pool
	ctx := t.Context()
	for begin, wrote := range map[string]bool{
		"begin isolation level repeatable read":                                          false,
		"begin; set local statement_timeout = 5000":                                      false,
		"begin; create table begun (id int)":                                             true,
		"begin; set local statement_timeout = 5000; insert into begun_before values (1)": true,
		"start transaction; select 1":                                                    true,
		"begin /* ; select 1 -- */; create table begun_behind_a_comment (id int)":        true,
	} {
		t.Run(begin, func(t *testing.T) {
			if _, err := pool.Exec(ctx, `create table if not exists begun_before (id int)`); err != nil {
				t.Fatal(err)
			}
			stepped := false
			tx, err := pool.BeginTx(store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error {
				stepped = true
				return nil
			}), pgx.TxOptions{BeginQuery: begin})
			if err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if stepped != wrote {
				t.Errorf("the commit took its step: %t, want %t", stepped, wrote)
			}
		})
	}
}

func TestATransactionRefusesWhatGoesPastItsRecord(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sent := new(storetest.SentStatements)
	pool := storetest.SentStore(t, store.OpenTestStore(t), sent).Pool
	if _, err := pool.Exec(ctx, `create table tx_items (id bigint generated always as identity, note text not null)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.BeginTx(ctx, pgx.TxOptions{CommitQuery: "commit; select 1"}); !refusedMethod(err) {
		t.Errorf("a transaction with a commit of its caller's own: %v, want it refused", err)
	}
	var control *store.TransactionControlError
	if tx, err := pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: "begin; insert into tx_items (note) values ('lost'); commit; begin"}); !errors.As(err, &control) {
		t.Errorf("a begin query that commits what it wrote: %v, want a *store.TransactionControlError", err)
		if err == nil {
			_ = tx.Rollback(ctx)
		}
	}
	var opening pgx.Batch
	opening.BeginTx(pgx.TxOptions{})
	opening.Queue(recordedWrite)
	begun := pool.SendBatch(ctx, &opening)
	if tx := begun.Tx(); tx != nil {
		t.Errorf("a batch on the pool gave the transaction that it began, a %T", tx)
		_ = begun.Close()
		_ = tx.Rollback(ctx)
	} else if err := begun.Close(); !refusedMethod(err) {
		t.Errorf("a batch on the pool that begins a transaction: %v, want it refused", err)
	}
	if ran := sent.Statements(); slices.ContainsFunc(ran, func(statement storetest.SentStatement) bool { return strings.HasPrefix(statement.SQL, "begin") }) {
		t.Errorf("a refused begin was sent: %v", ran)
	}
	outer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = outer.Rollback(ctx) }()
	savepoint, err := outer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := savepoint.Query(ctx, `select 1`)
	if err != nil {
		t.Fatal(err)
	}
	panicked := func(call func()) (refused bool) {
		defer func() {
			err, _ := recover().(error)
			refused = refusedMethod(err)
		}()
		call()
		return false
	}
	if !panicked(func() { rows.Conn() }) {
		t.Error("the rows of a transaction gave their connection")
	}
	rows.Close()
	before := len(sent.Statements())
	for name, tx := range map[string]pgx.Tx{"transaction": outer, "savepoint": savepoint} {
		if !panicked(func() { tx.Conn() }) {
			t.Errorf("a %s gave its connection", name)
		}
		if !panicked(func() { tx.LargeObjects() }) {
			t.Errorf("a %s gave its large objects", name)
		}
		if _, err := tx.Prepare(ctx, "prepared", recordedWrite); !refusedMethod(err) {
			t.Errorf("a %s prepared a statement: %v", name, err)
		}
		if _, err := tx.Exec(ctx, `select @n`, pgx.NamedArgs{"n": 1}); !refusedMethod(err) {
			t.Errorf("a %s sent a statement that an argument rewrites: %v", name, err)
		}
		for _, control := range []string{
			"commit", "COMMIT AND CHAIN", "end", "rollback", "abort", "begin", "start transaction", "savepoint s",
			"release savepoint s", "rollback to savepoint s", "prepare transaction 'gid'", "select 1; commit",
			"/* first */ commit", "insert into t values (1); rollback",
		} {
			var refused *store.TransactionControlError
			_, execErr := tx.Exec(ctx, control)
			_, queryErr := tx.Query(ctx, control)
			for way, err := range map[string]error{
				"Exec": execErr, "Query": queryErr, "QueryRow": tx.QueryRow(ctx, control).Scan(),
				"SendBatch": batchOf(`select 1`, control)(ctx, tx),
			} {
				if !errors.As(err, &refused) {
					t.Errorf("%s of %q on a %s: %v, want a *store.TransactionControlError", way, control, name, err)
				}
			}
		}
	}
	if after := sent.Statements()[before:]; len(after) != 0 {
		t.Errorf("the refusals sent %v, want nothing", after)
	}
	if err := savepoint.Commit(ctx); err != nil {
		t.Errorf("the savepoint after its refusals: %v", err)
	}
	if err := outer.Commit(ctx); err != nil {
		t.Errorf("the transaction after its refusals: %v", err)
	}
}

func TestAStepThatPanicsLosesNoConnection(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.SingleConnection(t, store.OpenTestStore(t)).Pool
	if _, err := pool.Exec(ctx, `create table tx_items (id bigint generated always as identity, note text not null)`); err != nil {
		t.Fatal(err)
	}
	panicking := store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error { panic("a step that panics") })
	for name, begin := range map[string]func() (pgx.Tx, error){
		"Begin":                   func() (pgx.Tx, error) { return pool.Begin(panicking) },
		"BeginTxWithAcquireBound": func() (pgx.Tx, error) { return pool.BeginTxWithAcquireBound(panicking, ctx, pgx.TxOptions{}) },
	} {
		tx, err := begin()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		func() {
			defer func() {
				if recovered := recover(); recovered == nil {
					t.Errorf("%s: the commit did not reach its step", name)
				}
			}()
			defer func() { _ = tx.Rollback(ctx) }()
			if err := execOf(recordedWrite)(ctx, tx); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			_ = tx.Commit(ctx)
		}()
		if held := pool.Stat().AcquiredConns(); held != 0 {
			_ = store.InnerTxForTest(tx).Rollback(ctx)
			t.Fatalf("%s: the pool lacks %d of its connections after the panic, want none", name, held)
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin after the panics: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var stored int
	if err := tx.QueryRow(ctx, `select count(*) from tx_items`).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("the transactions whose step panicked stored %d rows, %v; want none", stored, err)
	}
}

func refusedMethod(err error) bool {
	var refused *store.RefusedMethodError
	return errors.As(err, &refused)
}

func TestRollbackAndReleaseLeavesNoSavepoint(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sent := new(storetest.SentStatements)
	pool := storetest.SentStore(t, store.OpenTestStore(t), sent).Pool
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := store.RollbackAndRelease(ctx, tx); !errors.Is(err, store.ErrNotSavepoint) {
		t.Errorf("RollbackAndRelease of a transaction: %v, want %v", err, store.ErrNotSavepoint)
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := savepoint.Exec(ctx, `select 1/0`); err == nil {
		t.Fatal("a division by zero passed")
	}
	if err := store.RollbackAndRelease(ctx, savepoint); err != nil {
		t.Fatalf("end a savepoint whose statement failed: %v", err)
	}
	for name, err := range map[string]error{
		"a second RollbackAndRelease": store.RollbackAndRelease(ctx, savepoint), "Rollback": savepoint.Rollback(ctx),
		"Commit": savepoint.Commit(ctx), "Exec": execOf(`select 1`)(ctx, savepoint), "SendBatch": batchOf(`select 1`)(ctx, savepoint),
	} {
		if !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("%s of an ended savepoint: %v, want %v", name, err, pgx.ErrTxClosed)
		}
	}
	if err := execOf(`select 1`)(ctx, tx); err != nil {
		t.Fatalf("the transaction after its savepoint: %v", err)
	}
	opened := sent.Savepoints()
	if len(opened) != 1 {
		t.Fatalf("the transaction opened the savepoints %q, want one", opened)
	}
	if _, err := store.ConnForTest(tx).Exec(ctx, `release savepoint `+opened[0]); !store.ReadSQLState(err).Is(pgerrcode.InvalidSavepointSpecification) {
		t.Errorf("release the ended savepoint %s: %v, want no such savepoint", opened[0], err)
	}
}

func TestTheClassesOfStatementsAreKeptWithinTheirBound(t *testing.T) {
	t.Parallel()
	kept := store.NewClassCacheForTest()
	long := strings.Repeat("0", store.ClassedTextKept/8)
	text := func(i int) string { return fmt.Sprintf("select %d /* %s */", i, long) }
	var sizes []int
	for i := range 20 {
		if class := kept.Class(text(i)); class != store.Read {
			t.Fatalf("text %d is a %v, want a %v", i, class, store.Read)
		}
		sizes = append(sizes, kept.Bytes())
	}
	if largest := slices.Max(sizes); largest > store.ClassedTextKept {
		t.Errorf("the texts kept hold %d bytes, want at most %d", largest, store.ClassedTextKept)
	}
	if kept.Class(text(19)); kept.Bytes() != sizes[19] {
		t.Errorf("a text that was kept was kept again: %d bytes, want %d", kept.Bytes(), sizes[19])
	}

	alone, together := store.NewClassCacheForTest(), store.NewClassCacheForTest()
	alone.Class(text(0))
	var misses sync.WaitGroup
	start := make(chan struct{})
	for range 4 {
		misses.Go(func() {
			<-start
			together.Class(text(0))
		})
	}
	close(start)
	misses.Wait()
	if alone.Bytes() != together.Bytes() {
		t.Errorf("a text that four readers missed at once counts %d bytes, want %d", together.Bytes(), alone.Bytes())
	}
	if class := alone.Class("select 1 /* " + strings.Repeat("0", store.ClassedTextKept) + " */"); class != store.Read || alone.Bytes() != together.Bytes() {
		t.Errorf("a text longer than the bound is a %v and leaves %d bytes, want a %v and %d: it is not kept", class, alone.Bytes(), store.Read, together.Bytes())
	}
}

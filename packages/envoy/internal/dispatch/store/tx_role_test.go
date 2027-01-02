//go:build testhooks

package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// OwnerSwitchesForTest are the texts that change the role of a request's transaction, to the tables' owner and back.
var OwnerSwitchesForTest = [2]string{switchToOwnerSQL, switchBackSQL}

const noteRole = `set_config('probe.worked_as', current_user, true)`

var waysToSend = []struct {
	name     string
	readOnly bool
	send     func(ctx context.Context, tx pgx.Tx) error
}{
	{name: "a text alone", send: func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select `+noteRole)
		return err
	}},
	{name: "a statement with an argument", send: func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select `+noteRole+` where $1`, true)
		return err
	}},
	{name: "several commands in one text", send: func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select `+noteRole+`; select 1`)
		return err
	}},
	{name: "a statement with an option", send: func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select `+noteRole+` where $1`, pgx.QueryExecModeExec, true)
		return err
	}},
	{name: "a query", send: func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select `+noteRole+` where $1`, true)
		if err != nil {
			return err
		}
		_, err = pgx.CollectExactlyOneRow(rows, pgx.RowTo[string])
		return err
	}},
	{name: "a query of one row", send: func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select `+noteRole+` where $1`, true).Scan(new(string))
	}},
	{name: "a batch", send: func(ctx context.Context, tx pgx.Tx) error {
		batch, first := &pgx.Batch{}, 0
		batch.Queue(`select $1::int`, 7).QueryRow(func(row pgx.Row) error { return row.Scan(&first) })
		batch.Queue(`select ` + noteRole)
		if err := tx.SendBatch(ctx, batch).Close(); err != nil || first != 7 {
			return errors.Join(err, errors.New("the batch's first result is lost"))
		}
		return nil
	}},
	{name: "a batch with a read of the owner in it", send: func(ctx context.Context, tx pgx.Tx) error {
		batch := &pgx.Batch{}
		if err := QueueReadAsOwner(ctx, tx, batch, probeRule, func(b *pgx.Batch) { b.Queue(`select 1`) }); err != nil {
			return err
		}
		batch.Queue(`select ` + noteRole)
		return tx.SendBatch(ctx, batch).Close()
	}},
	{name: "copied rows", send: func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"role_probe"}, []string{"id"}, pgx.CopyFromRows([][]any{{1}})); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `select set_config('probe.worked_as', (select worked_as from role_probe), true)`)
		return errors.Join(err, execIn(ctx, tx, `delete from role_probe`))
	}},
	{name: "a savepoint's statement", send: func(ctx context.Context, tx pgx.Tx) error {
		return pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) error { return execIn(ctx, tx, `select `+noteRole) })
	}},
	{name: "a batch that prepares nothing", readOnly: true, send: func(ctx context.Context, tx pgx.Tx) error {
		batch := &pgx.Batch{}
		batch.Queue(`select ` + noteRole)
		return (baseConn{p: &Pool{}}).SendTxBatchUnnamed(ctx, tx, batch).Close()
	}},
}

func sendBy(t *testing.T, ctx context.Context, tx pgx.Tx, way string) error {
	t.Helper()
	for _, known := range waysToSend {
		if known.name == way {
			return known.send(ctx, tx)
		}
	}
	t.Fatalf("no way to send is named %q", way)
	return nil
}

func execIn(ctx context.Context, tx pgx.Tx, sql string, args ...any) error {
	_, err := tx.Exec(ctx, sql, args...)
	return err
}

// openRoleProbe opens a request pool and the context of a request, with a table that keeps who stored a row.
func openRoleProbe(t *testing.T) (*Store, *Pool, context.Context) {
	t.Helper()
	system, request := openRequestProbe(t)
	execFixture(t, t.Context(), system, "make a table that keeps who stored a row", `create table role_probe (id int, worked_as text default current_user)`)
	execFixture(t, t.Context(), system, "let requests use it", `grant select, insert, delete on role_probe to `+RequestRole+`, `+OpenRole)
	return system, request, WithViewer(context.Background(), Viewer{Sees: []string{"PUB"}})
}

func TestEveryStatementRunsInTheRoleOfItsPlace(t *testing.T) {
	t.Parallel()
	_, request, ctx := openRoleProbe(t)
	for _, way := range waysToSend {
		t.Run(way.name, func(t *testing.T) {
			options := pgx.TxOptions{}
			if way.readOnly {
				options.AccessMode = pgx.ReadOnly
			}
			tx, err := request.BeginTx(ctx, options)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			require := func(what string, tx pgx.Tx, asRequest bool) {
				t.Helper()
				if err := way.send(ctx, tx); err != nil {
					t.Fatalf("%s: %v", what, err)
				}
				var role string
				if err := tx.QueryRow(ctx, `select current_setting('probe.worked_as')`).Scan(&role); err != nil || IsRequestRole(role) != asRequest {
					t.Errorf("%s: it ran as %q (%v), want a role of requests: %t", what, role, err, asRequest)
				}
			}
			asOwner := func(what string, tx pgx.Tx) {
				t.Helper()
				if err := AsOwner(ctx, tx, probeRule, func(tx pgx.Tx) error { require(what, tx, false); return nil }); err != nil {
					t.Fatalf("%s: %v", what, err)
				}
			}
			require("before an owner step", tx, true)
			asOwner("in an owner step", tx)
			asOwner("in the next owner step", tx)
			require("after both", tx, true)
			asOwner("in an owner step before a savepoint", tx)
			savepoint, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			require("in the savepoint", savepoint, true)
			if err := savepoint.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			require("after its rollback, which brings the owner back to the connection", tx, true)
			if savepoint, err = tx.Begin(ctx); err != nil {
				t.Fatal(err)
			}
			asOwner("in an owner step of a savepoint", savepoint)
			if err := RollbackAndRelease(ctx, savepoint); err != nil {
				t.Fatal(err)
			}
			require("after the rollback of that savepoint", tx, true)
			asOwner("in the last owner step", tx)
		})
	}
}

// TestAStatementBehindASwitchKeepsItsOwnError sends statements that fail behind a switch. PostgreSQL refuses two of them. pgx
// cannot encode the argument of the third, which ends the transaction too, since the switch was in the same message.
func TestAStatementBehindASwitchKeepsItsOwnError(t *testing.T) {
	t.Parallel()
	_, request, ctx := openRoleProbe(t)
	step := func(tx pgx.Tx, fn func(pgx.Tx) error) error { return AsOwner(ctx, tx, probeRule, fn) }
	unencodable := func(tx pgx.Tx) error { return execIn(ctx, tx, `select $1::int`, struct{}{}) }
	for _, c := range []struct {
		name string
		send func(tx pgx.Tx) error
	}{
		{"in a step", func(tx pgx.Tx) error { return step(tx, unencodable) }},
		{"behind the switch back", func(tx pgx.Tx) error {
			if err := step(tx, func(tx pgx.Tx) error { return execIn(ctx, tx, `select 1`) }); err != nil {
				return errors.New("the step before it failed")
			}
			return unencodable(tx)
		}},
	} {
		t.Run("an argument that pgx cannot encode, "+c.name, func(t *testing.T) {
			tx, err := request.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := c.send(tx); err == nil || !strings.Contains(err.Error(), "encode") {
				t.Errorf("the statement answers %v, want its own error", err)
			}
			if err := tx.Commit(ctx); err == nil {
				t.Error("the transaction committed after it")
			}
		})
	}
	tx, err := request.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for name, sql := range map[string]string{pgerrcode.UndefinedTable: `select * from no_such_table where $1`, pgerrcode.InvalidTextRepresentation: `select 'x'::int where $1`} {
		if err := step(tx, func(tx pgx.Tx) error {
			err := pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) error { return execIn(ctx, tx, sql, true) })
			if !ReadSQLState(err).Is(name) {
				t.Errorf("%s answers %v, want its code %s", sql, err, name)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// TestASwitchBackThatFailsLetsNothingThrough makes the switch back fail with the code of a refused right, which a caller
// could take for the answer to its own statement.
func TestASwitchBackThatFailsLetsNothingThrough(t *testing.T) {
	t.Parallel()
	system, request, ctx := openRoleProbe(t)
	for _, statement := range []string{
		`create schema broken_switch`,
		`create function broken_switch.set_config(text, text, boolean) returns text language plpgsql as $$ begin raise insufficient_privilege; end $$`,
		`grant usage on schema broken_switch to ` + RequestRole + `, ` + OpenRole,
	} {
		execFixture(t, t.Context(), system, "make a switch that fails", statement)
	}
	const commit = "the commit"
	for _, name := range []string{"a text alone", "a statement with an argument", "a statement with an option", "a query of one row", "a batch", "copied rows", commit} {
		t.Run(name, func(t *testing.T) {
			tx, err := request.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := AsOwner(ctx, tx, probeRule, func(tx pgx.Tx) error {
				return errors.Join(execIn(ctx, tx, `insert into role_probe (id) values ($1)`, 1), execIn(ctx, tx, `set local search_path = broken_switch, pg_catalog, public`))
			}); err != nil {
				t.Fatal(err)
			}
			if name == commit {
				err = tx.Commit(ctx)
			} else {
				err = sendBy(t, ctx, tx, name)
			}
			if err == nil || !strings.Contains(err.Error(), "switch the role") || refusedByPolicy(err) {
				t.Errorf("it answers %v, want the failed switch without its code", err)
			}
			if name == commit && !CommitStoredNothing(err) {
				t.Errorf("the commit answers %v, which leaves open that it stored the transaction", err)
			}
			if name != commit {
				if err := tx.Commit(ctx); !errors.Is(err, pgx.ErrTxCommitRollback) {
					t.Errorf("the commit after it answers %v, want a rollback", err)
				}
			}
			stored := -1
			if err := system.Pool.QueryRow(ctx, `select count(*) from role_probe`).Scan(&stored); err != nil || stored != 0 {
				t.Errorf("%d rows are stored (%v), want none", stored, err)
			}
		})
	}
}

func TestAnOwnerStepLeavesNoResultOpen(t *testing.T) {
	t.Parallel()
	_, request, ctx := openRoleProbe(t)
	tx, err := request.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	err = AsOwner(ctx, tx, probeRule, func(tx pgx.Tx) error {
		_, err := tx.Query(ctx, `select generate_series(1, $1::int)`, 2)
		return err
	})
	read := tx.QueryRow(ctx, `select 1`).Scan(new(int))
	if err == nil || !strings.Contains(err.Error(), "left a result open") || !errors.Is(read, pgx.ErrTxClosed) {
		t.Errorf("the step ends with %v and the next read with %v, want a refusal and the transaction closed", err, read)
	}
}

package store_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestAJudgedConnRefusesWhatThePoolRefuses(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := poolOf(t, 1)
	before := backendOf(t, pool)
	conn, err := pool.AcquireJudged(ctx)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) error {
		_, err := conn.Exec(ctx, sql, args...)
		return err
	}
	read := func(sql string, args ...any) error { return conn.QueryRow(ctx, sql, args...).Scan(new(any)) }
	list := func(sql string, args ...any) error {
		rows, err := conn.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		_, err = pgx.CollectRows(rows, pgx.RowTo[any])
		return err
	}
	var control *store.TransactionControlError
	for sender, send := range map[string]func(string, ...any) error{"Exec": exec, "QueryRow": read, "Query": list} {
		if err := send(`select 1; commit`); !errors.As(err, &control) {
			t.Errorf("%s of a commit: %v, want a *store.TransactionControlError", sender, err)
		}
		if err := send(`select $1::int`, pgx.QueryExecModeSimpleProtocol, 1); !refusedMethod(err) {
			t.Errorf("%s of an argument in simple protocol: %v, want a *store.RefusedMethodError", sender, err)
		}
		if err := send(`select $1::int`, 1); err != nil {
			t.Errorf("%s of a read: %v", sender, err)
		}
	}
	if err := conn.QueryRow(ctx, `select 1`).Scan(rowScanner(func(rows pgx.Rows) error {
		if !refusedByPanic(func() { rows.Conn() }) {
			t.Error("the row gave its connection")
		}
		return nil
	})); err != nil {
		t.Error(err)
	}
	rows, err := conn.Query(ctx, `select 1`)
	if err != nil {
		t.Fatal(err)
	}
	if !refusedByPanic(func() { rows.Conn() }) {
		t.Error("the rows gave their connection")
	}
	rows.Close()
	conn.Release()
	if after := backendOf(t, pool); after != before {
		t.Errorf("backend %d follows the judged loan of %d, want the same connection", after, before)
	}

	conn, err = pool.AcquireJudged(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if err := exec(`set standard_conforming_strings = off`); err != nil {
		t.Fatal(err)
	}
	var setting *store.TextSettingError
	for sender, err := range map[string]error{"Exec": exec(`select 1`), "QueryRow": read(`select 1`), "Query": list(`select 1`)} {
		if !errors.As(err, &setting) {
			t.Errorf("%s under standard_conforming_strings off: %v, want a *store.TextSettingError", sender, err)
		}
	}
}

func TestAnArgumentCannotUseTheJudgedConnThatSendsIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := poolOf(t, 1)
	before := backendOf(t, pool)
	senders := map[string]func(conn *store.JudgedConn, argument any) error{
		"Exec": func(conn *store.JudgedConn, argument any) error {
			_, err := conn.Exec(ctx, `select $1::text`, argument)
			return err
		},
		"QueryRow": func(conn *store.JudgedConn, argument any) error {
			return conn.QueryRow(ctx, `select $1::text`, argument).Scan(new(string))
		},
		"Query": func(conn *store.JudgedConn, argument any) error {
			rows, err := conn.Query(ctx, `select $1::text`, argument)
			if err != nil {
				return err
			}
			rows.Close()
			return rows.Err()
		},
	}
	uses := map[string]func(conn *store.JudgedConn) (refused bool){
		"Exec": func(conn *store.JudgedConn) bool {
			_, err := conn.Exec(ctx, `select 1`)
			return refusedMethod(err)
		},
		"QueryRow": func(conn *store.JudgedConn) bool {
			return refusedMethod(conn.QueryRow(ctx, `select 1`).Scan(new(int)))
		},
		"Query": func(conn *store.JudgedConn) bool {
			_, err := conn.Query(ctx, `select 1`)
			return refusedMethod(err)
		},
		"Release": func(conn *store.JudgedConn) bool { return refusedByPanic(conn.Release) },
	}
	for sender, send := range senders {
		for use, call := range uses {
			t.Run(sender+", an argument that calls "+use, func(t *testing.T) {
				conn, err := pool.AcquireJudged(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Release()
				encoded, refused := false, true
				if err := send(conn, encodedArgument{func() (driver.Value, error) {
					encoded = true
					refused = refused && call(conn)
					return "encoded", nil
				}}); err != nil || !encoded || !refused {
					t.Fatalf("the send: %v; its argument was encoded: %t, and its call refused: %t", err, encoded, refused)
				}
				if _, err := conn.Exec(ctx, `select 1`); err != nil {
					t.Errorf("a statement after the send: %v", err)
				}
			})
		}
	}
	if after := backendOf(t, pool); after != before {
		t.Errorf("backend %d follows %d, want the same connection", after, before)
	}
}

func TestAPoolTakesNoStatementAfterAJudgedConnsSettingChanged(t *testing.T) {
	t.Parallel()
	database := openHiddenWrite(t)
	pool := poolOn(t, database, 1)
	conn, err := pool.AcquireJudged(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Exec(context.Background(), `set standard_conforming_strings = off`)
	conn.Release()
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(t.Context(), hiddenWithArgument, 1).Scan(new(any)); err != nil {
		t.Fatal(err)
	}
	requireNoHiddenRow(t, database)
}

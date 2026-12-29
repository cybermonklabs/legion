package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	var control *store.TransactionControlError
	for sender, send := range map[string]func(string, ...any) error{"Exec": exec, "QueryRow": read} {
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
	for sender, err := range map[string]error{"Exec": exec(`select 1`), "QueryRow": read(`select 1`)} {
		if !errors.As(err, &setting) {
			t.Errorf("%s under standard_conforming_strings off: %v, want a *store.TextSettingError", sender, err)
		}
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

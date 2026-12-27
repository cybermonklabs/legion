package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func readerExec(t *testing.T, tx pgx.Tx, statement string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), statement); err != nil {
		t.Fatalf("execute reader fixture SQL: %v\n%s", err, statement)
	}
}

func readerStrings(t *testing.T, q Queryer, statement string) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), statement)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func readerWantStrings(t *testing.T, q Queryer, statement string, want []string) {
	t.Helper()
	if got := readerStrings(t, q, statement); !slices.Equal(got, want) {
		t.Errorf("%s = %v, want %v", statement, got, want)
	}
}

func readerDenied(t *testing.T, tx pgx.Tx, statement string) {
	t.Helper()
	readerExec(t, tx, `savepoint denied_read`)
	_, err := tx.Exec(context.Background(), statement)
	if !ReadSQLState(err).Is("42501") {
		t.Errorf("%s = %v, want SQLSTATE 42501", statement, err)
	}
	if _, err := tx.Exec(context.Background(), `rollback to savepoint denied_read`); err != nil {
		t.Fatal(fmt.Errorf("restore refused read: %w", err))
	}
}

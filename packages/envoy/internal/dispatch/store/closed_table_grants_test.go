package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func readNames(t *testing.T, q Queryer, statement string) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), statement)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(names)
	return names
}

func requireClosedToRequest(t *testing.T, tx pgx.Tx, table string) {
	t.Helper()
	err := pgx.BeginFunc(t.Context(), tx, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), "select from "+pgx.Identifier{"public", table}.Sanitize())
		return err
	})
	if !refusedByPolicy(err) {
		t.Errorf("a request's read of %s returned %v, want it refused with SQLSTATE 42501", table, err)
	}
}

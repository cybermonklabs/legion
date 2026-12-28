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

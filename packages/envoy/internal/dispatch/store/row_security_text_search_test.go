package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

func readAsTextSearcher(t *testing.T, database *Store, viewer Viewer, read func(tx pgx.Tx)) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if err := SetViewer(t.Context(), tx, viewer); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "set local role dispatch_app"); err != nil {
		t.Fatal(err)
	}
	read(tx)
}

package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

func relationshipProbeTransaction(t *testing.T, database *Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

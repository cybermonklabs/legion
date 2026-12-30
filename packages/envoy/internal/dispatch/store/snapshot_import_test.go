package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestASnapshotImportMustBeItsFirstStatement(t *testing.T) {
	t.Parallel()
	trips := &sentTrips{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = trips
		config.MaxConns = 16
	})
	ctx := t.Context()
	open := func() pgx.Tx {
		t.Helper()
		tx, err := database.Pool.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	exporter := open()
	var id string
	if err := exporter.QueryRow(ctx, `select pg_export_snapshot()`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	plain, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Rollback(ctx)
	parent := open()
	savepoint, err := parent.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	read := open()
	if _, err := read.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	batched := open()
	var batch pgx.Batch
	batch.Queue(`select 1`)
	if err := batched.SendBatch(ctx, &batch).Close(); err != nil {
		t.Fatal(err)
	}
	imported := open()
	if err := ImportSnapshot(ctx, imported, id); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		tx   pgx.Tx
		id   string
	}{
		{"no Snapshot", plain, id},
		{"nil", nil, id},
		{"savepoint", savepoint, id},
		{"open savepoint", parent, id},
		{"already read", read, id},
		{"already batched", batched, id},
		{"already imported", imported, id},
		{"invalid id", open(), id + "'; select 1; --"},
	} {
		t.Run(row.name, func(t *testing.T) {
			trips.take()
			var refused *ImportSnapshotError
			err := ImportSnapshot(ctx, row.tx, row.id)
			if !errors.As(err, &refused) {
				t.Errorf("import answered %v, want ImportSnapshotError", err)
			}
			if sent := trips.take(); len(sent) != 0 {
				t.Errorf("refused import sent %q", sent)
			}
		})
	}
	statementClasses.mu.RLock()
	_, cached := statementClasses.kept["set transaction snapshot '"+id+"'"]
	statementClasses.mu.RUnlock()
	if cached {
		t.Error("the class cache keeps a unique exported snapshot id")
	}
}

//go:build testhooks

package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestASnapshotImportsInItsBeginAndTakesAnExportedIDAlone(t *testing.T) {
	t.Parallel()
	trips := &sentTrips{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = trips })
	ctx := t.Context()
	exporter, err := database.Pool.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = exporter.Rollback(context.Background()) }()
	var id string
	if err := exporter.QueryRow(ctx, `select pg_export_snapshot()`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	trips.take()
	imported, err := database.Pool.ImportSnapshot(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = imported.Rollback(context.Background()) }()
	begin := "query: begin isolation level repeatable read read only; set transaction snapshot '" + id + "'"
	if sent := trips.take(); !slices.Contains(sent, begin) {
		t.Errorf("the import sent %q, want it in the begin's one message: %q", sent, begin)
	}
	for _, wrong := range []string{"", "latest", id + "'; select 1; --"} {
		var refused *ImportSnapshotError
		if tx, err := database.Pool.ImportSnapshot(ctx, wrong); tx != nil || !errors.As(err, &refused) || refused.ID != wrong {
			t.Errorf("an import of %q answered tx=%v, %v; want an ImportSnapshotError of it", wrong, tx, err)
		}
		if sent := trips.take(); len(sent) != 0 {
			t.Errorf("a refused import sent %q", sent)
		}
	}
	statementClasses.mu.RLock()
	defer statementClasses.mu.RUnlock()
	for sql := range statementClasses.kept {
		if strings.Contains(sql, id) {
			t.Errorf("the class cache keeps the id of an exported snapshot: %s", sql)
		}
	}
}

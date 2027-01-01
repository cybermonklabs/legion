//go:build testhooks

package store

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestMigrateSkipsVersionRecordedOutsideTheRunner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, 7)
	// Production recorded version 8 from Go (the one-time legacy document
	// conversion) before 0008_legacy_documents.up.sql existed.
	if _, err := store.Pool.Exec(ctx, `insert into schema_migrations (version) values (8)`); err != nil {
		t.Fatalf("record version 8 by hand: %v", err)
	}
	var recordedAt time.Time
	if err := store.Pool.QueryRow(ctx, `select applied_at from schema_migrations where version = 8`).Scan(&recordedAt); err != nil {
		t.Fatalf("read hand-recorded version 8: %v", err)
	}

	set, err := store.migrationSet()
	if err != nil {
		t.Fatalf("the store's migration set: %v", err)
	}
	store.migrations = slices.Clone(set)
	marked := 0
	for i := range store.migrations {
		if store.migrations[i].Version == 8 {
			store.migrations[i].SQL = "create table version_8_applied_again (id integer)"
			marked++
		}
	}
	if marked != 1 {
		t.Fatalf("the store's set holds %d migrations of version 8, want 1", marked)
	}
	if err := store.MigrateThrough(ctx, 9); err != nil {
		t.Fatalf("migrate past a hand-recorded version: %v", err)
	}
	if created := existingTables(t, store, "version_8_applied_again"); len(created) != 0 {
		t.Errorf("the run applied hand-recorded version 8 again: it created %v", created)
	}
	if recorded, want := recordedVersions(t, store), []int{1, 2, 3, 4, 5, 6, 7, 8, 9}; !reflect.DeepEqual(recorded, want) {
		t.Errorf("recorded versions = %v, want %v", recorded, want)
	}
	var appliedAt time.Time
	if err := store.Pool.QueryRow(ctx, `select applied_at from schema_migrations where version = 8`).Scan(&appliedAt); err != nil {
		t.Fatalf("read version 8 after migrate: %v", err)
	}
	if !appliedAt.Equal(recordedAt) {
		t.Errorf("version 8 applied_at changed from %s to %s; the runner re-recorded it", recordedAt, appliedAt)
	}
}

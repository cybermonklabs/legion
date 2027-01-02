package storetest

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func withTestDeadline(t testing.TB, database *store.Store) *store.Store {
	setLockingDeadline(database, clock.DeadlineAt(testwait.GiveUpAt(t)))
	return database
}

// WithTestDeadline gives database's migrations t's give-up as their Deadline, for a store that t
// alone uses: it bounds the lock watch's cutting readings, the diagnosis of a lock's holders and a
// non-transactional migration's settings restore, while the migrations' statements run on the
// caller's context. A test with no deadline, or a build without testhooks, leaves the Deadline zero,
// so production's bounds hold. storetest's own openers (clone, TracedStore, SentStore, Reopened) use
// withTestDeadline instead, which gives a test with no deadline an unbounded Deadline.
func WithTestDeadline(t testing.TB, database *store.Store) *store.Store {
	setLockingDeadline(database, pgmigrate.DeadlineForTest(testwait.GiveUpAt(t)))
	return database
}

// WithBuildDeadline gives database's migrations the binary's give-up as their Deadline, for a
// template its tests share: it bounds the same three as WithTestDeadline, while the migrations'
// statements run on the caller's context. A binary with no deadline, or built without testhooks,
// leaves the Deadline zero, so production's bounds hold.
func WithBuildDeadline(database *store.Store) *store.Store {
	setLockingDeadline(database, pgmigrate.DeadlineForTest(testwait.MainGiveUpAt()))
	return database
}

func MigrationBefore(t testing.TB, version int) int {
	t.Helper()
	migrations, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.Version == version })
	if at < 1 {
		t.Fatalf("no embedded migration stands before %d", version)
	}
	return migrations[at-1].Version
}

// Through names the template of OpenThrough for version.
func Through(version int) From {
	return migratedWith(fmt.Sprintf("this tree's runner through %d", version), func(ctx context.Context, database *store.Store) error {
		return MigrateThrough(ctx, database, version)
	})
}

// OpenThrough gives t a database of its own that this tree's runner migrated through version alone.
func OpenThrough(t testing.TB, version int) *store.Store {
	t.Helper()
	through := Through(version)
	return OpenFrom(t, through.Key, through.Migrate)
}

// Without names the template of OpenWithout for version.
func Without(version int) From {
	return migratedWith(fmt.Sprintf("this tree's runner without %d", version), func(ctx context.Context, database *store.Store) error {
		if err := MigrateWithout(ctx, database, version); err != nil {
			return err
		}
		if _, err := database.Pool.Exec(ctx, facts.HandWrittenRows); err != nil {
			return fmt.Errorf("load the facts of the rows that a test writes by hand: %w", err)
		}
		return nil
	})
}

// OpenWithout gives t a database of its own that has every migration of this tree but the one of version.
func OpenWithout(t testing.TB, version int) *store.Store {
	t.Helper()
	without := Without(version)
	return OpenFrom(t, without.Key, without.Migrate)
}

func migratedWith(key string, migrate func(context.Context, *store.Store) error) From {
	return From{Key: key, Migrate: func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return err
		}
		WithBuildDeadline(database)
		defer database.Pool.Close()
		return migrate(ctx, database)
	}}
}

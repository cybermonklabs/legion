package storetest

import (
	"context"
	"fmt"
	"io/fs"
	"math"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
)

// MigrateThrough applies the embedded migrations up to version, from the newest baseline that covers
// no file above it where the set lacks a covered file, and refuses a version that none of them carries.
func MigrateThrough(ctx context.Context, database *store.Store, version int) error {
	if err := embedded(version); err != nil {
		return err
	}
	set, err := store.EmbeddedMigrations()
	if err != nil {
		return err
	}
	_, err = database.MigrateLoaded(ctx, store.EmbeddedMigrations, pgmigratetest.Through(set, version))
	return err
}

// MigrateOlderEvents applies every embedded migration to a database whose events are older than event_delivery_state.
// Between the two it does what the release before facts.DeliveryStateOnlyVersion does there (facts.CopyDeliveryState).
func MigrateOlderEvents(ctx context.Context, database *store.Store) error {
	if _, err := database.MigrateLoaded(ctx, store.EmbeddedMigrations, pgmigrate.Through(facts.DeliveryStateOnlyVersion-1)); err != nil {
		return err
	}
	if err := facts.CopyDeliveryState(ctx, database.Pool); err != nil {
		return fmt.Errorf("copy the delivery state of the older events: %w", err)
	}
	return database.Migrate(ctx)
}

// MigrateWithTheCopyOpen applies every embedded migration to a database of the schema before release one, and leaves the
// copy of its old messages (store.CopyMovedPosts) to the test. In a deployment the release before ends that copy while it
// serves, and attemptInOneRowReady refuses a database where it has not, so for that one migration the record of the copy
// says done.
func MigrateWithTheCopyOpen(ctx context.Context, database *store.Store) error {
	if _, err := database.MigrateLoaded(ctx, store.EmbeddedMigrations, pgmigrate.Through(attemptInOneRowReady-1)); err != nil {
		return err
	}
	opened, err := database.Pool.Exec(ctx, `update moved_posts_copy set done = true where not done`)
	if err != nil {
		return fmt.Errorf("record the copy of the old messages as done: %w", err)
	}
	if _, err := database.MigrateLoaded(ctx, store.EmbeddedMigrations, pgmigrate.Through(attemptInOneRowReady)); err != nil {
		return err
	}
	if opened.RowsAffected() > 0 {
		if _, err := database.Pool.Exec(ctx, `update moved_posts_copy set done = false`); err != nil {
			return fmt.Errorf("record the copy of the old messages as open again: %w", err)
		}
	}
	return database.Migrate(ctx)
}

// MigrateWithout applies every embedded migration but the one of version, and but each baseline that
// covers it, as a database stands where that one comes late.
func MigrateWithout(ctx context.Context, database *store.Store, version int) error {
	if err := embedded(version); err != nil {
		return err
	}
	set, err := store.EmbeddedMigrations()
	if err != nil {
		return err
	}
	_, err = MigrateVersions(ctx, database, VersionsWithout(set, version))
	return err
}

// VersionsWithout answers the versions of set that a deployed database without the versions lacks can
// record: each other one but the baselines that cover one of lacks. The runner records such a baseline
// beside the gap, but a cut covers only versions that every deployed database records.
func VersionsWithout(set []pgmigrate.Migration, lacks ...int) []int {
	covering := pgmigrate.BaselinesCovering(set, lacks...)
	var versions []int
	for _, m := range set {
		if !slices.Contains(lacks, m.Version) && !slices.Contains(covering, m.Name) {
			versions = append(versions, m.Version)
		}
	}
	return versions
}

// MigrateVersions applies the embedded migrations of versions and answers those that this call recorded.
func MigrateVersions(ctx context.Context, database *store.Store, versions []int) ([]int, error) {
	if err := embedded(versions...); err != nil {
		return nil, err
	}
	return database.MigrateLoaded(ctx, store.EmbeddedMigrations, func(version int) bool { return slices.Contains(versions, version) })
}

// MigrateSet applies the migrations of set, a directory laid out as the embedded one.
func MigrateSet(ctx context.Context, database *store.Store, set fs.FS) error {
	_, err := database.MigrateLoaded(ctx, func() ([]pgmigrate.Migration, error) {
		return pgmigrate.LoadBuilt(set, "migrations")
	}, pgmigrate.Through(math.MaxInt))
	return err
}

func embedded(versions ...int) error {
	set, err := store.EmbeddedMigrations()
	if err != nil {
		return err
	}
	for _, version := range versions {
		if !slices.ContainsFunc(set, func(m pgmigrate.Migration) bool { return m.Version == version }) {
			return fmt.Errorf("no embedded migration carries version %d, none applied", version)
		}
	}
	return nil
}

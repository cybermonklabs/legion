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

// CopiesEndedMigration is the first of the two migrations that refuse a database whose copies have not ended: the one
// of the editions in text_editions, and then the ones of the links in text_links and of the messages in comments.
const CopiesEndedMigration = 20270102082900

// MigrateToMovedPostsCopy applies each embedded migration before CopiesEndedMigration: the schema on which a server
// copies the messages of an older build.
func MigrateToMovedPostsCopy(ctx context.Context, database *store.Store) error {
	_, err := database.MigrateLoaded(ctx, store.EmbeddedMigrations, pgmigrate.Through(CopiesEndedMigration-1))
	return err
}

// CopiesCompared leaves the copies of the links and of the editions as the release before does: every text is copied, and
// a comparison that began after the last older server found no difference.
func CopiesCompared(ctx context.Context, database *store.Store) error {
	_, err := database.Pool.Exec(ctx, `
		update table_copies set copied_at = coalesce(copied_at, now()), compared_at = now(), place = place || jsonb_build_object('stage',
			case copy when 'text_links' then 'both-ways' else 'edition-numbers' end)
		where copy in ('text_links', 'text_editions')`)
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

package store

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/pgdsn"
)

// CheckVersions reads what schema_migrations, on the database databaseURL names, records of each
// version against the migrations this binary embeds, and what the runner's next boot would do
// with each row (pgmigrate.CheckVersions). It holds one connection of its own (ConnConfig), in a
// read-only transaction, and writes nothing. It refuses and names a DSN as Open does (pgdsn).
func CheckVersions(ctx context.Context, databaseURL string) (*pgmigrate.VersionCheck, error) {
	return checkVersions(ctx, databaseURL, false)
}

// CheckRequiredVersions keeps identity checks for every migration, but omits
// pending optional indexes from the schema prerequisites for an operator read.
func CheckRequiredVersions(ctx context.Context, databaseURL string) (*pgmigrate.VersionCheck, error) {
	return checkVersions(ctx, databaseURL, true)
}

func checkVersions(ctx context.Context, databaseURL string, requiredOnly bool) (*pgmigrate.VersionCheck, error) {
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		return nil, fmt.Errorf("migrations refused: %w", err)
	}
	if err := pgdsn.Refusal(DSNSetting, databaseURL); err != nil {
		return nil, err
	}
	config, err := ConnConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	defer conn.Close(ctx)
	check, err := pgmigrate.CheckVersions(ctx, conn, migrations, versionTable)
	if err != nil || !requiredOnly {
		return check, err
	}
	for _, migration := range migrations {
		if deferredIndexVersion(migration.Version) {
			check.Pending = slices.DeleteFunc(check.Pending, func(name string) bool { return name == migration.Name })
		}
	}
	return check, nil
}

// UnappliedRequiredMigrations answers the version of every required migration this binary embeds
// that schema_migrations, read in tx, records no row of, in version order: every one of them, the
// baseline and the files it names among them, where the table does not exist yet
// (pgmigrate.RecordedVersions). It leaves out the optional indexes (deferredIndexVersion): a store
// census needs the required migrations' schema, not those indexes. It writes nothing, so the
// census asks it in its own read-only snapshot rather than probing a table or a column of one
// migration.
func UnappliedRequiredMigrations(ctx context.Context, tx pgx.Tx) ([]int, error) {
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		return nil, fmt.Errorf("migrations refused: %w", err)
	}
	recorded, err := pgmigrate.RecordedVersions(ctx, tx, versionTable)
	if err != nil {
		return nil, err
	}
	var unapplied []int
	for _, migration := range migrations {
		if !recorded[migration.Version] && !deferredIndexVersion(migration.Version) {
			unapplied = append(unapplied, migration.Version)
		}
	}
	return unapplied, nil
}

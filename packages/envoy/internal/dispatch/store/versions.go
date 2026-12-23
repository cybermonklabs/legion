package store

import (
	"context"
	"fmt"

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

// CheckRequiredVersions keeps identity checks for every migration, but keeps in Pending only the
// required migrations the table lacks (requiredUnrecorded), for an operator read that needs the
// schema a step-off boot serves with: it leaves out the optional index migrations
// (deferredIndexVersion), and, as it leaves them out, each baseline that waits for one
// (waitsForDeferredIndex), which a server builds and records once it serves
// (MigrateDeferredIndexes).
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
	pending := make(map[string]bool, len(check.Pending))
	for _, name := range check.Pending {
		pending[name] = true
	}
	recorded := make(map[int]bool, len(migrations))
	for _, migration := range migrations {
		if !pending[migration.Name] {
			recorded[migration.Version] = true
		}
	}
	var required []string
	for _, migration := range requiredUnrecorded(migrations, recorded) {
		required = append(required, migration.Name)
	}
	check.Pending = required
	return check, nil
}

// UnappliedRequiredMigrations answers the version of every required migration this binary embeds
// that schema_migrations, read in tx, records no row of, in version order (requiredUnrecorded); a
// table that does not exist yet records none (pgmigrate.RecordedVersions). It leaves out the
// optional index migrations (deferredIndexVersion), and, as it leaves them out, each baseline that
// waits for one (waitsForDeferredIndex): a store census needs the required migrations' schema, not
// those indexes. It writes nothing, so the census asks it in its own read-only snapshot rather than
// probing a table or a column of one migration.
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
	for _, migration := range requiredUnrecorded(migrations, recorded) {
		unapplied = append(unapplied, migration.Version)
	}
	return unapplied, nil
}

// requiredUnrecorded is each migration of migrations, in their order, that recorded lacks and that a
// step-off boot needs before it serves: neither an optional index migration (deferredIndexVersion)
// nor a baseline that waits for one (waitsForDeferredIndex).
func requiredUnrecorded(migrations []pgmigrate.Migration, recorded map[int]bool) []pgmigrate.Migration {
	var required []pgmigrate.Migration
	for _, migration := range migrations {
		if !recorded[migration.Version] && !deferredIndexVersion(migration.Version) && !waitsForDeferredIndex(migration, recorded) {
			required = append(required, migration)
		}
	}
	return required
}

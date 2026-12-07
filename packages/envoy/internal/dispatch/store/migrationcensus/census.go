package migrationcensus

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/pgdsn"
)

// censusApplicationName is how the census's one connection appears in pg_stat_activity.
const censusApplicationName = "envoy-dispatch census"

// Census takes the pre-deploy census (pgmigrate.Census) of the database databaseURL names against
// the migrations this binary embeds, on one connection of its own (the schema's ConnConfig): a deployment runs
// it before it rolls the service, so it uses no pool and migrates nothing. It refuses and names a
// DSN as store.Open does (pgdsn). It reads under the zero pgmigrate.Locking, the lock discipline of every
// store.Store that store.Open returns (its locking), so it waits for each lock under the lock_timeout the
// deployment's runner then waits under.
func Census(ctx context.Context, schema Schema, databaseURL string) (*pgmigrate.Report, error) {
	return Under(ctx, pgmigrate.Locking{}, schema, databaseURL, pgmigrate.CensusOptions{})
}

// Under is Census under locking, whose Timeout is the lock_timeout each of its lock waits
// runs under. A test that gives its store a shorter Timeout, or a longer one, passes that store's
// Locking (store.Store's locking), so the census of the store's database reads under the bound the store's
// runner waits under.
func Under(ctx context.Context, locking pgmigrate.Locking, schema Schema, databaseURL string, options pgmigrate.CensusOptions) (*pgmigrate.Report, error) {
	migrations, err := pgmigrate.Load(schema.Migrations, "migrations")
	if err != nil {
		return nil, fmt.Errorf("migrations refused: %w", err)
	}
	return Of(ctx, locking, schema, databaseURL, migrations, options)
}

// Of is Under of migrations, a set Load has already read.
func Of(ctx context.Context, locking pgmigrate.Locking, schema Schema, databaseURL string, migrations []pgmigrate.Migration, options pgmigrate.CensusOptions) (*pgmigrate.Report, error) {
	if err := pgdsn.Refusal(schema.DSNSetting, databaseURL); err != nil {
		return nil, err
	}
	config, err := schema.ConnConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	config.RuntimeParams["application_name"] = censusApplicationName
	// The census's one author-written statement is pinned to the extended protocol on its own
	// call (pgmigrate.Census); this pins the connection's default too, so a connection string
	// asking for the simple protocol changes nothing the census runs.
	config.DefaultQueryExecMode = pgx.QueryExecModeDescribeExec
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, pgdsn.ConnectError(schema.DSNSetting, databaseURL, err)
	}
	defer conn.Close(ctx)
	return locking.Census(ctx, conn, migrations, schema.VersionTable, options)
}

// CheckVersions reads what schema_migrations, on the database databaseURL names, records of each
// version against the migrations this binary embeds, and what the runner's next boot would do
// with each row (pgmigrate.CheckVersions). It holds one connection of its own (the schema's ConnConfig), in a
// read-only transaction, and writes nothing. It refuses and names a DSN as store.Open does (pgdsn).
func CheckVersions(ctx context.Context, schema Schema, databaseURL string) (*pgmigrate.VersionCheck, error) {
	migrations, err := pgmigrate.Load(schema.Migrations, "migrations")
	if err != nil {
		return nil, fmt.Errorf("migrations refused: %w", err)
	}
	if err := pgdsn.Refusal(schema.DSNSetting, databaseURL); err != nil {
		return nil, err
	}
	config, err := schema.ConnConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, pgdsn.ConnectError(schema.DSNSetting, databaseURL, err)
	}
	defer conn.Close(ctx)
	return pgmigrate.CheckVersions(ctx, conn, migrations, schema.VersionTable)
}

// UnappliedMigrations answers the version of every migration this binary embeds that
// schema_migrations, read in tx, records no row of, in the order the runner applies them: every
// one of them where the table does not exist yet (pgmigrate.RecordedVersions). It writes nothing,
// so a reader that needs a database migrated to this build - the store census - asks it in its own
// read-only snapshot rather than probing a table or a column of one migration.
func UnappliedMigrations(ctx context.Context, schema Schema, tx pgx.Tx) ([]int, error) {
	migrations, err := pgmigrate.Load(schema.Migrations, "migrations")
	if err != nil {
		return nil, fmt.Errorf("migrations refused: %w", err)
	}
	recorded, err := pgmigrate.RecordedVersions(ctx, tx, schema.VersionTable)
	if err != nil {
		return nil, err
	}
	var unapplied []int
	for _, migration := range migrations {
		if !recorded[migration.Version] {
			unapplied = append(unapplied, migration.Version)
		}
	}
	return unapplied, nil
}

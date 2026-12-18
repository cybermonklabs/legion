// Package migrationversions reads what a Dispatch database records of the migrations a binary embeds.
package migrationversions

import (
	"context"
	"fmt"
	"io/fs"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/pgdsn"
)

// Schema is the Dispatch database's migration set and connection, as the version reads take
// them: the store's Migrations, VersionTable, DSNSetting and ConnConfig. This package cannot
// import the store, whose own tests check versions.
type Schema struct {
	Migrations   fs.FS // the set, its files under migrations/
	VersionTable string
	DSNSetting   string
	ConnConfig   func(databaseURL string) (*pgx.ConnConfig, error)
}

// CheckVersions reads what schema_migrations, on the database databaseURL names, records of each
// version against the migrations this binary embeds, and what the runner's next boot would do
// with each row (pgmigrate.CheckVersions). It holds one connection of its own (ConnConfig), in a
// read-only transaction, and writes nothing. It refuses and names a DSN as Open does (pgdsn).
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

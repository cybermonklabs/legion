package store

// This file holds helpers this package's tests call whose code lives in other packages: the census
// helpers pass every argument they get on to migrationcensus over the store's schema, captureLogs
// is a copy of peoplestore's, readText is a copy of reporename's, and versionTable names
// VersionTable.

import (
	"bytes"
	"context"
	"io/fs"
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/migrationcensus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// captureLogs sends slog's default logger to a buffer until t ends.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	return &logs
}

// readText answers query's one text value.
func readText(t *testing.T, store *Store, query string) string {
	t.Helper()
	var value *string
	if err := store.Pool.QueryRow(context.Background(), query).Scan(&value); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	if value == nil {
		return "null"
	}
	return *value
}

// versionTable is the store's version table (VersionTable), by the name this package's tests read.
const versionTable = VersionTable

// censusSchema is the store's migrations and connection, as migrationcensus reads them.
func censusSchema() migrationcensus.Schema {
	return migrationcensus.Schema{Migrations: migrationFiles, VersionTable: VersionTable, DSNSetting: DSNSetting, ConnConfig: ConnConfig}
}

// Census is migrationcensus.Census of the store's schema.
func Census(ctx context.Context, databaseURL string) (*pgmigrate.Report, error) {
	return migrationcensus.Census(ctx, censusSchema(), databaseURL)
}

// census is migrationcensus.Under of the migrations in fsys under the zero Locking, production's.
func census(ctx context.Context, databaseURL string, fsys fs.FS, options pgmigrate.CensusOptions) (*pgmigrate.Report, error) {
	return censusUnder(ctx, pgmigrate.Locking{}, databaseURL, fsys, options)
}

// censusUnder is migrationcensus.Under of the migrations in fsys under locking.
func censusUnder(ctx context.Context, locking pgmigrate.Locking, databaseURL string, fsys fs.FS, options pgmigrate.CensusOptions) (*pgmigrate.Report, error) {
	schema := censusSchema()
	schema.Migrations = fsys
	return migrationcensus.Under(ctx, locking, schema, databaseURL, options)
}

// censusOf is migrationcensus.Of of migrations, a set Load has already read, over the store's schema.
func censusOf(ctx context.Context, locking pgmigrate.Locking, databaseURL string, migrations []pgmigrate.Migration, options pgmigrate.CensusOptions) (*pgmigrate.Report, error) {
	return migrationcensus.Of(ctx, locking, censusSchema(), databaseURL, migrations, options)
}

// CheckVersions is migrationcensus.CheckVersions of the store's schema.
func CheckVersions(ctx context.Context, databaseURL string) (*pgmigrate.VersionCheck, error) {
	return migrationcensus.CheckVersions(ctx, censusSchema(), databaseURL)
}

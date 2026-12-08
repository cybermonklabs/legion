package store

import (
	"context"
	"io/fs"
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/migrationcensus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func captureLogs(t *testing.T) *logtest.Buffer {
	t.Helper()
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	return &logs
}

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

const versionTable = VersionTable

func censusSchema() migrationcensus.Schema {
	return migrationcensus.Schema{Migrations: migrationFiles, VersionTable: VersionTable, DSNSetting: DSNSetting, ConnConfig: ConnConfig}
}

func Census(ctx context.Context, databaseURL string) (*pgmigrate.Report, error) {
	return migrationcensus.Census(ctx, censusSchema(), databaseURL)
}

func census(ctx context.Context, databaseURL string, fsys fs.FS, options pgmigrate.CensusOptions) (*pgmigrate.Report, error) {
	return censusUnder(ctx, pgmigrate.Locking{}, databaseURL, fsys, options)
}

func censusUnder(ctx context.Context, locking pgmigrate.Locking, databaseURL string, fsys fs.FS, options pgmigrate.CensusOptions) (*pgmigrate.Report, error) {
	schema := censusSchema()
	schema.Migrations = fsys
	return migrationcensus.Under(ctx, locking, schema, databaseURL, options)
}

func censusOf(ctx context.Context, locking pgmigrate.Locking, databaseURL string, migrations []pgmigrate.Migration, options pgmigrate.CensusOptions) (*pgmigrate.Report, error) {
	return migrationcensus.Of(ctx, locking, censusSchema(), databaseURL, migrations, options)
}

func CheckVersions(ctx context.Context, databaseURL string) (*pgmigrate.VersionCheck, error) {
	return migrationcensus.CheckVersions(ctx, censusSchema(), databaseURL)
}

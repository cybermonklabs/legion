package telemetrytest

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/migrator"
)

func MigrateBefore(ctx context.Context, client *telemetry.Client, version int) ([]int, error) {
	migrations, err := telemetry.LoadMigrations()
	if err != nil {
		return nil, fmt.Errorf("load the clickhouse migrations: %w", err)
	}
	i := 0
	for i < len(migrations) && migrations[i].Version < version {
		i++
	}
	applied, err := migrator.Apply(ctx, client, func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }, migrations[:i])
	if err != nil {
		return applied, err
	}
	recorded, err := migrator.ReadRecorded(ctx, client)
	if err != nil {
		return applied, err
	}
	for _, row := range recorded {
		if row.Version >= version {
			return applied, fmt.Errorf("the store records clickhouse migration %d, so it holds a later schema than the release before %d", row.Version, version)
		}
	}
	return applied, nil
}

func MigrationVersion(t testing.TB, name string) int {
	t.Helper()
	migrations, err := telemetry.LoadMigrations()
	if err != nil {
		t.Fatalf("load the clickhouse migrations: %v", err)
	}
	version := 0
	for _, migration := range migrations {
		_, suffix, _ := strings.Cut(migration.Name, "_")
		if suffix == name+".up.sql" {
			if version != 0 {
				t.Fatalf("more than one migration named %s", name)
			}
			version = migration.Version
		}
	}
	if version == 0 {
		t.Fatalf("no migration named %s", name)
	}
	return version
}

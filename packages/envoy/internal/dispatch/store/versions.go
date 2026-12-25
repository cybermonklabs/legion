package store

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/pgdsn"
)

func CheckVersions(ctx context.Context, databaseURL string) (*pgmigrate.VersionCheck, error) {
	return checkVersions(ctx, databaseURL, false)
}

func CheckRequiredVersions(ctx context.Context, databaseURL string) (*pgmigrate.VersionCheck, error) {
	return checkVersions(ctx, databaseURL, true)
}

func checkVersions(ctx context.Context, databaseURL string, requiredOnly bool) (*pgmigrate.VersionCheck, error) {
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		return nil, fmt.Errorf("migrations refused: %w", err)
	}
	if err := pgmigrate.CheckDeferredSupersedes(migrations, DeferredIndexVersion); err != nil {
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
		if DeferredIndexVersion(migration.Version) {
			check.Pending = slices.DeleteFunc(check.Pending, func(name string) bool { return name == migration.Name })
		}
	}
	return check, nil
}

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
		if !recorded[migration.Version] && !DeferredIndexVersion(migration.Version) {
			unapplied = append(unapplied, migration.Version)
		}
	}
	return unapplied, nil
}

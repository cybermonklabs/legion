package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/pgdsn"
)

func CheckVersions(ctx context.Context, databaseURL string) (*pgmigrate.VersionCheck, error) {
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
	return pgmigrate.CheckVersions(ctx, conn, migrations, versionTable)
}

func UnappliedMigrations(ctx context.Context, tx pgx.Tx) ([]int, error) {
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
		if !recorded[migration.Version] {
			unapplied = append(unapplied, migration.Version)
		}
	}
	return unapplied, nil
}

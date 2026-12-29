package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/pgdsn"
)

var checkedEmbeddedMigrations = sync.OnceValues(func() ([]pgmigrate.Migration, error) {
	return pgmigrate.Load(migrationFiles, "migrations")
})

func CheckVersions(ctx context.Context, databaseURL string) (*pgmigrate.VersionCheck, error) {
	return checkVersions(ctx, databaseURL, false)
}

func CheckRequiredVersions(ctx context.Context, databaseURL string) (*pgmigrate.VersionCheck, error) {
	return checkVersions(ctx, databaseURL, true)
}

func checkVersions(ctx context.Context, databaseURL string, requiredOnly bool) (*pgmigrate.VersionCheck, error) {
	migrations, err := checkedEmbeddedMigrations()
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
	if err != nil {
		return check, err
	}
	for _, refusalErr := range check.Refusals {
		var refusal *pgmigrate.Refusal
		if errors.As(refusalErr, &refusal) {
			refusal.File.Replaces = slices.Clone(refusal.File.Replaces)
			if refusal.File.Baseline != nil {
				baseline := *refusal.File.Baseline
				baseline.Covers = slices.Clone(baseline.Covers)
				refusal.File.Baseline = &baseline
			}
		}
	}
	if !requiredOnly {
		selected := planBindingInstallation(migrations, nil, func(int) bool { return true })
		if !selected(planBindingRebuildVersion) {
			check.Pending = slices.DeleteFunc(check.Pending, func(name string) bool { return name == planBindingRebuildName })
		}
		return check, nil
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

func UnappliedRequiredMigrations(ctx context.Context, tx pgx.Tx) ([]int, error) {
	migrations, err := checkedEmbeddedMigrations()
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

func requiredUnrecorded(migrations []pgmigrate.Migration, recorded map[int]bool) []pgmigrate.Migration {
	selected := planBindingInstallation(migrations, recorded, func(int) bool { return true })
	var required []pgmigrate.Migration
	for _, migration := range migrations {
		if selected(migration.Version) && !recorded[migration.Version] && !deferredIndexVersion(migration.Version) && !waitsForDeferredIndex(migration, recorded) {
			required = append(required, migration)
		}
	}
	return required
}

package store

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store/migrationversions"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func versionsSchema() migrationversions.Schema {
	return migrationversions.Schema{
		Migrations:   migrationFiles,
		VersionTable: versionTable,
		DSNSetting:   DSNSetting,
		ConnConfig:   ConnConfig,
	}
}

func CheckVersions(ctx context.Context, databaseURL string) (*pgmigrate.VersionCheck, error) {
	return migrationversions.CheckVersions(ctx, versionsSchema(), databaseURL)
}

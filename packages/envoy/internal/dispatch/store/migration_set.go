package store

import (
	"sync"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

var embeddedMigrations = sync.OnceValues(func() ([]pgmigrate.Migration, error) {
	return loadMigrationsWithTexts(migrationFiles, "migrations", func([]pgmigrate.Migration) pgmigrate.EarlierTexts {
		return earlierTexts
	})
})

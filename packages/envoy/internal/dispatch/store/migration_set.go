package store

import (
	"io/fs"
	"sync"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

var embeddedMigrations = sync.OnceValues(func() ([]pgmigrate.Migration, error) {
	return loadMigrations(migrationFiles, "migrations")
})

// LoadMigrations is the set of the directory fsys: each edited file names its first text as applied.
func LoadMigrations(fsys fs.FS) ([]pgmigrate.Migration, error) {
	return loadMigrations(fsys, ".")
}

func loadMigrations(fsys fs.FS, dir string) ([]pgmigrate.Migration, error) {
	set, err := pgmigrate.LoadBuilt(fsys, dir)
	if err != nil {
		return nil, err
	}
	if err := pgmigrate.RecordEarlierTexts(set, pgmigrate.EarlierTexts{FirstText: true}); err != nil {
		return nil, err
	}
	return set, nil
}

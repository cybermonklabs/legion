package store

import (
	"io/fs"
	"sync"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

var embeddedMigrations = sync.OnceValues(func() ([]pgmigrate.Migration, error) {
	files, err := fs.Sub(Migrations(), "migrations")
	if err != nil {
		return nil, err
	}
	return LoadMigrations(files)
})

// LoadMigrations is the set of the directory fsys: each file whose earlier text this build lists names that text as
// applied.
func LoadMigrations(fsys fs.FS) ([]pgmigrate.Migration, error) {
	set, err := pgmigrate.LoadBuilt(fsys, ".")
	if err != nil {
		return nil, err
	}
	texts := earlierTexts
	texts.Versions = map[int]string{}
	for i := range set {
		version := set[i].Version
		if checksum, ok := earlierTexts.Versions[version]; ok {
			texts.Versions[version] = checksum
		}
	}
	if err := pgmigrate.RecordEarlierTexts(set, texts); err != nil {
		return nil, err
	}
	return set, nil
}

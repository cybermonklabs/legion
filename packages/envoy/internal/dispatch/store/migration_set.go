package store

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

var embeddedMigrations = sync.OnceValues(func() ([]pgmigrate.Migration, error) {
	return loadMigrationsWithTexts(migrationFiles, "migrations", func([]pgmigrate.Migration) pgmigrate.EarlierTexts {
		return earlierTexts
	})
})

func (s *Store) migrationSet() ([]pgmigrate.Migration, error) {
	if s.migrations != nil {
		return s.migrations, nil
	}
	return embeddedMigrations()
}

func extendedMigrations(extra fs.FS) ([]pgmigrate.Migration, error) {
	embedded, err := embeddedMigrations()
	if err != nil {
		return nil, err
	}
	added, err := pgmigrate.LoadBuilt(extra, ".")
	if err != nil {
		return nil, err
	}
	names := make(map[int]string, len(embedded))
	for _, migration := range embedded {
		names[migration.Version] = migration.Name
	}
	var problems []error
	for _, migration := range added {
		if name, ok := names[migration.Version]; ok {
			problems = append(problems, fmt.Errorf(
				"the extra migration %s carries version %d, as the embedded migration %s does: a runner records a migration by its version, so it would apply one of the two and pass over the other as already applied; give it a version no embedded migration carries",
				migration.Name, migration.Version, name))
		}
	}
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	set := slices.Concat(embedded, added)
	slices.SortStableFunc(set, func(a, b pgmigrate.Migration) int { return cmp.Compare(a.Version, b.Version) })
	if err := pgmigrate.ValidateBaselines(set); err != nil {
		return nil, err
	}
	return set, nil
}

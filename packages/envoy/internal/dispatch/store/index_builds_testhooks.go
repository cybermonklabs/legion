//go:build testhooks

package store

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// WithLargeTableBytes replaces LargeTableBytes as the store's bound (Store.LargeTableBytes), so a
// test's table of a few rows reads as large. A bound that is not positive is refused.
func WithLargeTableBytes(bytes int64) OpenOption {
	return func(options *openOptions) {
		if bytes <= 0 {
			options.refuse(fmt.Errorf("store.WithLargeTableBytes(%d): the large-table bound is a positive count of bytes", bytes))
			return
		}
		options.largeTableBytes = bytes
	}
}

// WithExtraMigrations joins the forward migrations and rollback scripts at the root of fsys, named
// as the embedded set's files are (<version>_<name>.up.sql and <version>_<name>.down.sql), to the
// embedded set, so a test process applies, and owes, marked builds of its own beside the release's.
// Open loads the joined set once for the store (extendedMigrations), and Migrate and MigrateThrough
// apply it; it refuses what pgmigrate.LoadBuilt refuses of fsys, and a file of a version an embedded
// file carries, a file of an embedded file's name among them.
func WithExtraMigrations(fsys fs.FS) OpenOption {
	return func(options *openOptions) {
		set, err := extendedMigrations(fsys)
		if err != nil {
			options.refuse(fmt.Errorf("the extra migrations refused: %w", err))
			return
		}
		options.migrations = set
	}
}

// WithRetiredIndexes retires the named indexes beside RetiredIndexes, each written
// schema.table.index: the store's owed set and its declarations (DeclaredIndexes) leave them out,
// and RetireIndexes deletes their declarations and drops each by its name, as it does a listed
// index. It is a test's own retirement of a marked build of its extra migrations.
func WithRetiredIndexes(indexes ...string) OpenOption {
	return func(options *openOptions) {
		retired, err := parseRetiredIndexes(indexes)
		if err != nil {
			options.refuse(err)
			return
		}
		options.retired = append(options.retired, retired...)
	}
}

// CheckRetiredIndexes refuses an entry that is not written schema.table.index, as WithRetiredIndexes'
// Open does.
func CheckRetiredIndexes(entries ...string) error {
	_, err := parseRetiredIndexes(entries)
	return err
}

func parseRetiredIndexes(entries []string) ([]retiredIndex, error) {
	var retired []retiredIndex
	for _, entry := range entries {
		parts := strings.Split(entry, ".")
		if len(parts) != 3 || slices.Contains(parts, "") {
			return nil, fmt.Errorf("store.WithRetiredIndexes(%q): a retired index is written schema.table.index", entry)
		}
		retired = append(retired, retiredIndex{schema: parts[0], table: parts[1], name: parts[2]})
	}
	return retired, nil
}

func (o *openOptions) refuse(err error) {
	o.refusal = errors.Join(o.refusal, err)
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

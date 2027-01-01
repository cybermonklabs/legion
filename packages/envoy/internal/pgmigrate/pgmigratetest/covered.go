package pgmigratetest

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// CoveredAndGone reports whether the newest baseline covers file, an up file or its down file, and migrations holds it no
// longer. A test that names such a file is only out of date: no database runs it again. Any other missing file is a mistake.
func CoveredAndGone(migrations []pgmigrate.Migration, file string) bool {
	up := strings.TrimSuffix(strings.TrimSuffix(file, ".up.sql"), ".down.sql") + ".up.sql"
	newest, found := pgmigrate.NewestBaseline(migrations)
	return found &&
		slices.ContainsFunc(newest.Baseline.Covers, func(covered pgmigrate.Covered) bool { return covered.Identity.Name == up }) &&
		!slices.ContainsFunc(migrations, func(migration pgmigrate.Migration) bool { return migration.Name == up })
}

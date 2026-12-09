// Package pgmigratetest holds the shared checks of Envoy's migration sets: embedding the whole
// directory, numbering the broker's set, and recognizing the tables a migration touches.
package pgmigratetest

import (
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// CheckEmbedsEveryFile reports an error unless embedded holds, in dir, every entry the directory
// dir holds on disk, read from the test's working directory, the store's package directory.
//
// This is where the stores' embed rule is stated. pgmigrate.Load refuses a file named any other way
// than a migration, but only a file it is given, and a //go:embed pattern can leave an entry out
// without an error. A directory pattern without all: drops every name beginning with _ or ., so
// both stores embed all:migrations; beyond that, no directive embeds a symlink, a version-control
// name (.git, .hg, .svn, .bzr), a directory it takes nothing from (an empty one, for instance), a
// file that is not regular (a FIFO, socket or device), or a hidden name Go's module paths refuse
// (one holding a colon, for instance), all: included. A migration file left out would go
// unapplied while it sits in the tree, and a directory left out is an entry Load never judges,
// though it refuses any directory it is given. On today's tree the all: prefix changes nothing,
// since neither directory holds a _ or . name. This check fails for each of those causes and
// names it: a _ or . name, a symlink, a version-control name, a directory, and a file that is not
// regular, falling back to the store's pattern for anything else.
func CheckEmbedsEveryFile(embedded fs.FS, dir string) error {
	onDisk, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("list %s on disk: %w", dir, err)
	}
	inBinary, err := fs.ReadDir(embedded, dir)
	if err != nil {
		return fmt.Errorf("list embedded %s: %w", dir, err)
	}
	embeddedNames := make([]string, len(inBinary))
	for i, entry := range inBinary {
		embeddedNames[i] = entry.Name()
	}
	for _, entry := range onDisk {
		name := entry.Name()
		if slices.Contains(embeddedNames, name) {
			continue
		}
		path := dir + "/" + name
		switch {
		case entry.Type()&fs.ModeSymlink != 0:
			return fmt.Errorf("%s is a symlink, which no //go:embed directive embeds, so no runner would see it; replace it with the file it points to, or remove it (an editor's lock file, such as Emacs's .#<file>, is one)", path)
		case slices.Contains(versionControlNames, name):
			return fmt.Errorf("%s is a version-control name, which no //go:embed directive embeds, all: included; remove it", path)
		case entry.IsDir():
			return fmt.Errorf("%s is a directory //go:embed took nothing from (an empty one, for instance), and a migrations directory holds files alone; remove it", path)
		case !entry.Type().IsRegular():
			return fmt.Errorf("%s is not a regular file (a FIFO, socket or device), which no //go:embed directive embeds; remove it", path)
		case strings.HasPrefix(name, "_") || strings.HasPrefix(name, "."):
			return fmt.Errorf("%s is on disk but not embedded, so no runner would see it; embed the directory with all:, or rename it if all: is already there, since Go's module paths refuse some names (one holding a colon, for instance)", path)
		}
		return fmt.Errorf("%s is on disk but not embedded, so no runner would see it; check the store's //go:embed pattern", path)
	}
	return nil
}

// CheckNumberedOneToN reports an error unless the set pgmigrate.Load reads from dir in fsys is
// numbered 1 to N with no number missing. It reads file names alone, so it needs no database.
//
// pgmigrate.Load does not require this, since a runner does not depend on it: a set with a gap
// applies as written. The repository requires it because a gap is how one migration comes to run
// in two orders. A branch that takes a number ahead of one not yet on main (0054 while another pull
// request holds 0053) passes every other check; if it merges first, production applies 0054, and
// the 0053 merged after it runs after 0054 there while every fresh database runs it before. Holding
// every set to 1 to N keeps such a branch red until the lower number lands, which is the price of
// every database applying one order.
func CheckNumberedOneToN(fsys fs.FS, dir string) error {
	migrations, err := pgmigrate.Load(fsys, dir)
	if err != nil {
		return err
	}
	for i, migration := range migrations {
		if migration.Version != i+1 {
			return fmt.Errorf(
				"migration %s is numbered %d where %d comes next: every version from 1 to the highest is taken once, or a lower number could merge after a higher one and run after it in production, before it everywhere else; take the next free number on main",
				migration.Name, migration.Version, i+1)
		}
	}
	return nil
}

var (
	createTable = regexp.MustCompile(`(?is)\bcreate\s+table\s+(?:if\s+not\s+exists\s+)?(?:public\.)?([a-z_][a-z0-9_]*)`)
	renameTable = regexp.MustCompile(`(?is)\balter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?(?:public\.)?([a-z_][a-z0-9_]*)\s+rename\s+to\s+([a-z_][a-z0-9_]*)`)
	// versionControlNames are the names cmd/go's embed walk skips under every pattern, all:
	// included (isBadEmbedName), which CheckEmbedsEveryFile names as such.
	versionControlNames = []string{".git", ".hg", ".svn", ".bzr"}
)

// CheckTouchedTablesAreKnown reports an error unless every table pgmigrate.TouchedTables finds in
// a migration is one the set creates in that migration or an earlier one. It reads file text
// alone and needs no database, so a store's plain unit tests, run without a test database, still
// catch a name the extractor misread. It does not catch a statement form the extractor misses.
func CheckTouchedTablesAreKnown(fsys fs.FS, dir string) error {
	migrations, err := pgmigrate.Load(fsys, dir)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, migration := range migrations {
		for _, match := range createTable.FindAllStringSubmatch(migration.SQL, -1) {
			known[strings.ToLower(match[1])] = true
		}
		for _, match := range renameTable.FindAllStringSubmatch(migration.SQL, -1) {
			known[strings.ToLower(match[2])] = true
		}
		for _, table := range pgmigrate.TouchedTables(migration.SQL) {
			if !known[table] {
				return fmt.Errorf("migration %s touches %q, which no migration up to it creates: either the migration names a table that does not exist or pgmigrate.TouchedTables misread a statement; fix the extractor's patterns in touched.go", migration.Name, table)
			}
		}
	}
	return nil
}

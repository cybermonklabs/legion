package pgmigrate

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/migrationid"
)

// versionLayout is how a timestamped version reads as a UTC instant, YYYYMMDDHHMMSS, as
// migrationid's identifier rule writes it.
const versionLayout = "20060102150405"

// OrderCheck is CheckOrder's answer for one change to one store's set.
type OrderCheck struct {
	Store string
	// Change names the change in Write's lines: "this change", a tree against its base, or
	// "entry <commit> (<subject>)", one entry of a merged range.
	Change string
	// Newest is the newest forward migration landed before the change; its Name is "" where the
	// set held none.
	Newest Migration
	// Added are the forward migrations the change adds, those of versions the landed set lacks, in
	// version order.
	Added []Migration
	// Refused are the migrations of Added whose version does not sort above Newest's.
	Refused []Migration
	// Rename, where Refused holds any, is the command, run from the repository's root, that gives
	// each migration of Added a fresh version in the order Added has them (freshVersions): a git mv
	// of its file, and of its rollback script where it has one, joined by &&.
	Rename string
}

// CheckOrder holds the forward migrations a change adds to sort above every migration landed before
// it. landed is the store's set as it stood before the change, head the set with the change, each
// in version order as Load or Named gives it; a migration of head is added when landed holds no
// migration of its version. The runner applies each version a database lacks in version order, so
// an added migration that sorts below one already landed runs after that one on every database that
// ran it and before it on a fresh database: the two apply the migrations in two orders. The rule
// is the one a non-linear migration lint holds a change to, and it reads versions alone, never a
// file's text, so a change whose migrations would commute in either order is refused all the same.
//
// The remedy renames every migration the change adds, not only those refused, so they keep the
// order their author gave them. In a set whose newest landed version is a timestamp, which
// Dispatch's and the event store's are, the first takes fresh, the check's clock, truncated to the
// second, or the second after Newest where the clock does not read later than Newest's instant,
// and each later one the second after the one before it. In a numbered set, which the broker's is,
// whose guard asks for the next free number, they take the numbers above Newest's, each written
// with Newest's count of digits. dir is the set's directory below the repository's root, which the
// git mv commands name. Only Version, Name and DownName are read from a migration.
func CheckOrder(store, change, dir string, landed, head []Migration, fresh time.Time) *OrderCheck {
	check := &OrderCheck{Store: store, Change: change}
	versions := make(map[int]bool, len(landed))
	for _, migration := range landed {
		versions[migration.Version] = true
	}
	if len(landed) > 0 {
		check.Newest = landed[len(landed)-1]
	}
	for _, migration := range head {
		if versions[migration.Version] {
			continue
		}
		check.Added = append(check.Added, migration)
		if check.Newest.Name != "" && migration.Version <= check.Newest.Version {
			check.Refused = append(check.Refused, migration)
		}
	}
	if len(check.Refused) > 0 {
		check.Rename = renameCommand(dir, check.Added, check.Newest, fresh)
	}
	return check
}

// freshVersions are the versions the renamed migrations take, count of them, each the version the
// migration of that place in Added gets: the seconds from firstFresh on, in a set whose newest
// landed version is a timestamp, else the numbers above newest's, each written with as many digits
// as newest's file name gives its version.
func freshVersions(newest Migration, fresh time.Time, count int) []string {
	versions := make([]string, count)
	if newest.Version < migrationid.NarrowerThanATimestamp {
		digits, _, _ := strings.Cut(newest.Name, "_")
		for i := range versions {
			versions[i] = fmt.Sprintf("%0*d", len(digits), newest.Version+1+i)
		}
		return versions
	}
	start := firstFresh(newest.Version, fresh)
	for i := range versions {
		versions[i] = start.Add(time.Duration(i) * time.Second).Format(versionLayout)
	}
	return versions
}

// firstFresh is the instant the first renamed migration of a timestamped set takes: fresh,
// truncated to the second, or the second after newest where fresh does not pass newest's instant.
func firstFresh(newest int, fresh time.Time) time.Time {
	start := fresh.UTC().Truncate(time.Second)
	if at, err := time.ParseInLocation(versionLayout, strconv.Itoa(newest), time.UTC); err == nil && !start.After(at) {
		return at.Add(time.Second)
	}
	return start
}

// renameCommand gives each of added, in its order, its version of freshVersions: git mv of its
// file and of its rollback script, each path below dir, joined by &&.
func renameCommand(dir string, added []Migration, newest Migration, fresh time.Time) string {
	versions := freshVersions(newest, fresh, len(added))
	moves := make([]string, 0, 2*len(added))
	for i, migration := range added {
		moves = append(moves, move(dir, migration.Name, versions[i]))
		if migration.DownName != "" {
			moves = append(moves, move(dir, migration.DownName, versions[i]))
		}
	}
	return strings.Join(moves, " && ")
}

// move is the git mv of the file of name below dir to the same name under version.
func move(dir, name, version string) string {
	_, rest, _ := strings.Cut(name, "_")
	return "git mv " + shellWord(path.Join(dir, name)) + " " + shellWord(path.Join(dir, version+"_"+rest))
}

// shellWord is s as one word of a POSIX shell: as it is where it holds only letters, digits and
// ._/-, else in single quotes.
func shellWord(s string) string {
	if strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._/-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Write prints the check, one fact to a line, each naming the store: the count of migrations the
// change adds and the newest landed before it, then each refusal, then the rename that fixes them.
// A change that adds no migration says so.
func (c *OrderCheck) Write(w io.Writer) {
	prefix := "edited-migrations: " + c.Store + ": order: "
	if len(c.Added) == 0 {
		_, _ = fmt.Fprintf(w, "%s%s adds no migration\n", prefix, c.Change)
		return
	}
	if c.Newest.Name == "" {
		_, _ = fmt.Fprintf(w, "%s%s adds %s, and no migration landed before it: 0 refused\n", prefix, c.Change, migrationCount(len(c.Added)))
		return
	}
	_, _ = fmt.Fprintf(w, "%s%s adds %s; the newest migration landed before it is %s: %d refused\n",
		prefix, c.Change, migrationCount(len(c.Added)), c.Newest.Name, len(c.Refused))
	for _, migration := range c.Refused {
		_, _ = fmt.Fprintf(w, "%sREFUSED %s: its version %d does not sort above %d, the version of %s, the newest migration landed before %s: a database that ran %s applies %s after it, while a fresh database applies it before, so the two apply the migrations in two orders\n",
			prefix, migration.Name, migration.Version, c.Newest.Version, c.Newest.Name, c.Change, c.Newest.Name, migration.Name)
	}
	if c.Rename != "" {
		fresh := "timestamp"
		if c.Newest.Version < migrationid.NarrowerThanATimestamp {
			fresh = "number"
		}
		_, _ = fmt.Fprintf(w, "%sto fix %s, give each migration it adds a fresh %s, keeping their order: %s\n", prefix, c.Change, fresh, c.Rename)
	}
}

// migrationCount is n migrations, as a sentence counts them.
func migrationCount(n int) string {
	if n == 1 {
		return "1 migration"
	}
	return strconv.Itoa(n) + " migrations"
}

// Named is the forward migrations of a listing of a set's directory, each a file name as git
// ls-tree --name-only lists it, in version order, each with its Version, its Name and, where the
// listing holds its rollback script, its DownName: what CheckOrder reads, which a commit's tree
// gives without any file's text. It refuses, naming the files, a forward migration whose name
// carries no version and two that share one, as Load does, and passes over every other name.
func Named(names []string) ([]Migration, error) {
	present := make(map[string]bool, len(names))
	for _, name := range names {
		present[name] = true
	}
	var problems []error
	migrations := make([]Migration, 0, len(names))
	for _, name := range names {
		stem, ok := strings.CutSuffix(name, ".up.sql")
		if !ok {
			continue
		}
		version, err := parseVersion(stem)
		if err != nil {
			problems = append(problems, fmt.Errorf("migration %s: %w", name, err))
			continue
		}
		migration := Migration{Version: version, Name: name}
		if present[stem+".down.sql"] {
			migration.DownName = stem + ".down.sql"
		}
		migrations = append(migrations, migration)
	}
	slices.SortStableFunc(migrations, func(a, b Migration) int { return cmp.Compare(a.Version, b.Version) })
	for i := 1; i < len(migrations); i++ {
		if migrations[i].Version == migrations[i-1].Version {
			problems = append(problems, fmt.Errorf("migrations %s and %s share version %d", migrations[i-1].Name, migrations[i].Name, migrations[i].Version))
		}
	}
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	return migrations, nil
}

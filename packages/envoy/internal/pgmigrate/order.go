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

	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/migrationid"
)

// Listed is one forward migration as a listing of its set's directory names it: its version, its
// file's name and, where the listing holds one, its rollback script's name. It is what the order
// rule reads, which a commit's tree gives with no file's text (Named).
type Listed struct {
	Version        int
	Name, DownName string
}

// version and name are a listed migration's, for sharedVersions.
func (l *Listed) version() int { return l.Version }
func (l *Listed) name() string { return l.Name }

// OrderCheck is CheckOrder's answer for one change to one store's set.
type OrderCheck struct {
	Store string
	// Change names the change in Write's lines: "this change", a tree against its base, or
	// "entry <commit> (<subject>)", one entry of a merged range.
	Change string
	// Newest is the newest forward migration landed before the change; its Name is "" where the
	// set held none.
	Newest Listed
	// Added are the forward migrations the change adds, those of versions the landed set lacks, in
	// version order.
	Added []Listed
	// Refused are the migrations of Added whose version does not sort above Newest's.
	Refused []Listed
	// Rename, where Refused holds any, is the command, run from the repository's root, that gives
	// each migration of Added a fresh version in the order Added has them (freshVersions): a git mv
	// of its file, and of its rollback script where it has one, joined by &&.
	Rename string
	// Offered is the highest version Rename gives a migration, 0 where Rename is "". Later checks
	// of the same store in the run pass a floor of at least the highest Offered so far as above.
	Offered int
	// Unordered, where the change merges several members in one commit (HoldMembers) and more than
	// one of them holds migrations it adds, names each such member and those migrations.
	Unordered []string
	// numbered says Newest's version is a number, not a timestamp, so Rename offers numbers.
	numbered bool
	// renamed are the versions Rename moves files away from, which a file the rename does not move,
	// a rollback script's delete of its own row or a test, may still name.
	renamed []string
}

// Failed says whether the check refused the change: a migration below the newest landed one, or
// migrations of several members of one merge.
func (c *OrderCheck) Failed() bool {
	return len(c.Refused) > 0 || len(c.Unordered) > 0
}

// HoldMembers holds a change that merges several members in one commit, a train's octopus merge,
// whose parents do not record the order the train lands its members in: at most one member may
// hold the migrations the change adds, since a database that ran one member's migration would
// apply another's after it, which a fresh database can apply first. names are the members'
// commits and sets the sets their heads hold, in parent order.
func (c *OrderCheck) HoldMembers(names []string, sets [][]Listed) {
	added := make(map[int]bool, len(c.Added))
	for _, migration := range c.Added {
		added[migration.Version] = true
	}
	var holding []string
	for i, set := range sets {
		var holds []string
		for _, migration := range set {
			if added[migration.Version] {
				holds = append(holds, migration.Name)
			}
		}
		if len(holds) > 0 {
			holding = append(holding, names[i]+" ("+strings.Join(holds, ", ")+")")
		}
	}
	if len(holding) > 1 {
		c.Unordered = holding
	}
}

// CheckOrder holds the forward migrations a change adds to sort above every migration landed before
// it. landed is the store's set as it stood before the change, head the set with the change, each
// in version order as Named gives it; a migration of head is added when landed holds no migration
// of its version. The runner applies each version a database lacks in version order, so an added
// migration that sorts below one already landed runs after that one on every database that ran it
// and before it on a fresh database: the two apply the migrations in two orders. The rule is the
// one a non-linear migration lint holds a change to, and it reads versions alone, never a file's
// text, so a change whose migrations would commute in either order is refused all the same.
//
// The remedy renames every migration the change adds, not only those refused, so they keep the
// order their author gave them (freshVersions). dir is the set's directory below the repository's
// root, which the git mv commands name. above is a version the rename must also start above, 0
// for none: the caller's floor of the highest version an earlier refusal of the same run offered
// (OrderCheck.Offered) and of every version another entry of its range lands, so a refused change,
// which lands again after them, never takes a version one of them holds, which the loaders would
// refuse once both are on main.
func CheckOrder(store, change, dir string, landed, head []Listed, fresh time.Time, above int) *OrderCheck {
	check := &OrderCheck{Store: store, Change: change}
	versions := make(map[int]bool, len(landed))
	for _, migration := range landed {
		versions[migration.Version] = true
		if migration.Version > check.Newest.Version {
			check.Newest = migration
		}
	}
	check.numbered = check.Newest.Version < migrationid.NarrowerThanATimestamp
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
		to := freshVersions(check.Newest, check.numbered, fresh, above, len(check.Added))
		check.Rename = renameCommand(dir, check.Added, to)
		for i, migration := range check.Added {
			if digits, _, _ := strings.Cut(migration.Name, "_"); digits != to[i] {
				check.renamed = append(check.renamed, digits)
			}
		}
		check.Offered, _ = strconv.Atoi(to[len(to)-1])
	}
	return check
}

// freshVersions are the versions the renamed migrations take, count of them, each the version the
// migration of that place in Added gets, every one above both newest's and above, the caller's
// floor of the highest version an earlier refusal of the run offered and of every version another
// entry of the range lands:
//   - in a numbered set, which the broker's is and whose guard asks for the next free number, the
//     numbers above those, each written with as many digits as newest's file name gives it;
//   - in a timestamped set, which Dispatch's and the event store's are, the identifier of fresh,
//     the check's clock, or of the second after the higher of the two where the clock does not
//     read later, and the second after the one before it for each later one
//     (migrationid.Timestamp);
//   - after a version wider than a number that names no instant, which migrationid.Check refuses
//     in Dispatch's set, the numbers above it, so the rename is never refused again.
func freshVersions(newest Listed, numbered bool, fresh time.Time, above, count int) []string {
	versions := make([]string, count)
	digits, _, _ := strings.Cut(newest.Name, "_")
	floor := max(newest.Version, above)
	at, instant := migrationid.Instant(floor)
	switch {
	case numbered:
		for i := range versions {
			versions[i] = fmt.Sprintf("%0*d", len(digits), floor+1+i)
		}
	case instant:
		start := fresh.UTC().Truncate(time.Second)
		if !start.After(at) {
			start = at.Add(time.Second)
		}
		for i := range versions {
			versions[i] = migrationid.Timestamp(start.Add(time.Duration(i) * time.Second))
		}
	default:
		for i := range versions {
			versions[i] = strconv.Itoa(floor + 1 + i)
		}
	}
	return versions
}

// renameCommand gives each of added, in its order, its version of versions: git mv of its file and
// of its rollback script, each path below dir, joined by &&. A file that already has its version
// takes no move, since git refuses to move a file onto itself. A move whose destination is another
// added file's present name runs after that file's own move, since git refuses to move onto a file
// that is still there; the new versions rise with the old ones, so no two moves wait on each other.
func renameCommand(dir string, added []Listed, versions []string) string {
	type move struct{ from, to string }
	pending := make([]move, 0, 2*len(added))
	for i, migration := range added {
		for _, name := range []string{migration.Name, migration.DownName} {
			if name == "" {
				continue
			}
			_, rest, _ := strings.Cut(name, "_")
			if renamed := versions[i] + "_" + rest; renamed != name {
				pending = append(pending, move{name, renamed})
			}
		}
	}
	moves := make([]string, 0, len(pending))
	for len(pending) > 0 {
		unmoved := make(map[string]bool, len(pending))
		for _, m := range pending {
			unmoved[m.from] = true
		}
		waiting := pending[:0]
		for _, m := range pending {
			if unmoved[m.to] {
				waiting = append(waiting, m)
				continue
			}
			moves = append(moves, "git mv "+shellword.Word(path.Join(dir, m.from))+" "+shellword.Word(path.Join(dir, m.to)))
		}
		if len(waiting) == len(pending) {
			// Unreachable while the new versions rise with the old ones; stop rather than spin.
			for _, m := range waiting {
				moves = append(moves, "git mv "+shellword.Word(path.Join(dir, m.from))+" "+shellword.Word(path.Join(dir, m.to)))
			}
			break
		}
		pending = waiting
	}
	return strings.Join(moves, " && ")
}

// Write prints the check, one fact to a line, each naming the store: the count of migrations the
// change adds and the newest landed before it, then each refusal, then the rename that fixes them.
// A change that adds no migration says so.
func (c *OrderCheck) Write(w io.Writer) {
	prefix := "edited-migrations: " + c.Store + ": order: "
	switch {
	case len(c.Added) == 0:
		_, _ = fmt.Fprintf(w, "%s%s adds no migration\n", prefix, c.Change)
	case c.Newest.Name == "":
		_, _ = fmt.Fprintf(w, "%s%s adds %s, and no migration landed before it: 0 refused\n", prefix, c.Change, migrationCount(len(c.Added)))
	default:
		_, _ = fmt.Fprintf(w, "%s%s adds %s; the newest migration landed before it is %s: %d refused\n",
			prefix, c.Change, migrationCount(len(c.Added)), c.Newest.Name, len(c.Refused))
	}
	for _, migration := range c.Refused {
		_, _ = fmt.Fprintf(w, "%sREFUSED %s: its version %d does not sort above %d, the version of %s, the newest migration landed before %s: a database that ran %s applies %s after it, while a fresh database applies it before, so the two apply the migrations in two orders\n",
			prefix, migration.Name, migration.Version, c.Newest.Version, c.Newest.Name, c.Change, c.Newest.Name, migration.Name)
	}
	if c.Rename != "" {
		fresh := "timestamp"
		if c.numbered {
			fresh = "number"
		}
		_, _ = fmt.Fprintf(w, "%sto fix %s, give each migration it adds a fresh %s, keeping their order: %s\n", prefix, c.Change, fresh, c.Rename)
		_, _ = fmt.Fprintf(w, "%sthen change each other line that names an old version, such as a rollback script's delete of its own row; these list them: git grep -n -e %s\n",
			prefix, strings.Join(c.renamed, " -e "))
	}
	if len(c.Unordered) > 0 {
		_, _ = fmt.Fprintf(w, "%sREFUSED %s merges several members in one commit, and %d of them add migrations: %s; the train lands each member on its own, in an order the merge does not record, so a database can apply them in another order than a fresh one does: merge one member per merge, in the order they land\n",
			prefix, c.Change, len(c.Unordered), strings.Join(c.Unordered, "; "))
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
// ls-tree --name-only or a directory read lists it, in version order. It refuses, naming the files,
// a forward migration whose name carries no version and two that share one, in Load's words, and
// passes over every other name: a rollback script is read onto its migration, and the loaders
// refuse whatever else the set holds.
func Named(names []string) ([]Listed, error) {
	present := make(map[string]bool, len(names))
	for _, name := range names {
		present[name] = true
	}
	var problems []error
	set := make([]Listed, 0, len(names))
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
		migration := Listed{Version: version, Name: name}
		if present[stem+".down.sql"] {
			migration.DownName = stem + ".down.sql"
		}
		set = append(set, migration)
	}
	// Stable, so files that share a version stay in name order for the refusal that names them.
	slices.SortStableFunc(set, func(a, b Listed) int { return cmp.Compare(a.Version, b.Version) })
	problems = append(problems, sharedVersions(set, (*Listed).version, (*Listed).name)...)
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	return set, nil
}

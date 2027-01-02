package pgmigrate

import (
	"fmt"
	"io"
	"slices"
	"strings"
)

type EditCheck struct {
	Store     string
	Compared  int
	Unchanged int
	Declared  int
	Covered   int
	Withdrawn []Identity
	Refusals  []error
}

// Withdrawn is a merged migration that its store holds no longer. The version stays taken, because a
// database that ran the file records it and refuses another file of that version.
type Withdrawn struct {
	Version  int
	Identity Identity
}

// CheckEdits compares each migration of base with head's file of its version. Head may leave out a
// file whose identity and text its newest baseline covers, and an older baseline of which that one
// keeps every record.
func CheckEdits(store string, base, head []Migration, withdrawn ...Withdrawn) *EditCheck {
	byVersion := make(map[int]Migration, len(head))
	for _, migration := range head {
		byVersion[migration.Version] = migration
	}
	covered := map[int]Covered{}
	if newest, ok := NewestBaseline(head); ok {
		for _, c := range newest.Baseline.Covers {
			covered[c.Version] = c
		}
	}
	check := &EditCheck{Store: store, Compared: len(base)}
	taken := make(map[int]Identity, len(withdrawn))
	for _, gone := range withdrawn {
		taken[gone.Version] = gone.Identity
		if migration, ok := byVersion[gone.Version]; ok {
			check.Refusals = append(check.Refusals, fmt.Errorf(
				"%s is of version %d, which stays taken by %s, a migration this store withdrew: a database that ran it records that identity and refuses this head at its next migration run; give the file a number that no migration had",
				migration.Name, gone.Version, gone.Identity))
		}
	}
	for _, file := range base {
		first := file.RecordedIdentity()
		migration, ok := byVersion[file.Version]
		chain := brokenChain(file, migration)
		gone, isWithdrawn := taken[file.Version]
		switch {
		case isWithdrawn && ok:
		case isWithdrawn && file.Identity() == gone:
			check.Withdrawn = append(check.Withdrawn, gone)
		case !ok && covers(covered, file):
			check.Covered++
		case !ok:
			check.Refusals = append(check.Refusals, fmt.Errorf(
				"the base holds %s and this head has no migration of version %d: every database that ran it keeps a version no file of this head names; keep the file",
				file.Identity(), file.Version))
		case migration.Identity() == file.Identity():
			check.Unchanged++
		case migration.RecordedIdentity() != first:
			check.Refusals = append(check.Refusals, fmt.Errorf(
				"%s is %s, and a database the base migrated records version %d as %s, the first identity of the base's %s, which this head's file does not record: that database refuses this head at its next migration run; leave the file as the base has it, or make this line its first replaces line, before any other: -- replaces: %s",
				migration.Name, migration.Identity(), file.Version, first, file.Name, first))
		case chain >= 0:
			line, what := chainLine(file, chain), "the base's replaces line"
			if chain == len(file.Replaces) {
				what = "the base's own identity"
			}
			switch {
			case line == migration.Identity() || slices.Contains(migration.Replaces, line):
				check.Refusals = append(check.Refusals, fmt.Errorf(
					"%s is %s, and does not keep %s -- replaces: %s at its place in the base's order: every edit keeps the replaces lines before it, in their order, then the one naming the file it edits, and adds its own after them; leave the file as the base has it, or make its first replaces lines these, in this order: %s",
					migration.Name, migration.Identity(), what, line, keptLines(file)))
			case migration.acceptsText(line.Checksum):
				check.Refusals = append(check.Refusals, fmt.Errorf(
					"%s is %s, and names the text of %s -- replaces: %s only under another file name, so it does not accept that identity: a database the base accepts may record version %d as %s, and it refuses this head at its next migration run; leave the file as the base has it, or make its first replaces lines these, in this order: %s",
					migration.Name, migration.Identity(), what, line, file.Version, line, keptLines(file)))
			case chain == len(file.Replaces):
				add := "add this line after the base's replaces lines: -- replaces: " + line.String()
				if len(migration.Replaces) == 0 {
					add = "add these two lines, in this order: -- replaces: " + first.String() + " and -- replaces: " + line.String()
				}
				check.Refusals = append(check.Refusals, fmt.Errorf(
					"%s is %s, and a database the base migrated may have applied the base's text of version %d, %s, which this head's file does not accept: that database refuses this head at its next migration run; leave the file as the base has it, or %s",
					migration.Name, migration.Identity(), file.Version, line, add))
			default:
				check.Refusals = append(check.Refusals, fmt.Errorf(
					"%s is %s, and drops the base's replaces line -- replaces: %s: a database that a release of that text created from empty applied it under version %d, the base accepts that database, and it refuses this head at its next migration run; leave the file as the base has it, or make its first replaces lines these, in this order: %s",
					migration.Name, migration.Identity(), line, file.Version, keptLines(file)))
			}
		default:
			check.Declared++
		}
	}
	return check
}

func covers(covered map[int]Covered, file Migration) bool {
	if file.Baseline == nil {
		c, ok := covered[file.Version]
		return ok && c.Identity == file.RecordedIdentity() && file.acceptsText(c.Applied)
	}
	return !slices.ContainsFunc(file.Baseline.Covers, func(c Covered) bool { return covered[c.Version] != c })
}

func chainLine(base Migration, i int) Identity {
	if i < len(base.Replaces) {
		return base.Replaces[i]
	}
	return base.Identity()
}

func brokenChain(base, head Migration) int {
	for i := 1; i <= len(base.Replaces); i++ {
		if i >= len(head.Replaces) || head.Replaces[i] != chainLine(base, i) {
			return i
		}
	}
	return -1
}

func keptLines(base Migration) string {
	lines := make([]string, 0, len(base.Replaces))
	for _, replaced := range base.Replaces {
		lines = append(lines, "-- replaces: "+replaced.String())
	}
	return strings.Join(lines, ", ") + " and -- replaces: " + base.Identity().String()
}

func (c *EditCheck) Write(w io.Writer) {
	if c.Compared == 0 {
		_, _ = fmt.Fprintf(w, "edited-migrations: %s: NOTHING COMPARED: the base holds no forward migration of this store\n", c.Store)
		return
	}
	_, _ = fmt.Fprintf(w, "edited-migrations: %s: compared the %d migrations the base holds: %d unchanged, %d edited accepting what the base records, %d refused\n",
		c.Store, c.Compared, c.Unchanged, c.Declared, len(c.Refusals))
	if c.Covered > 0 {
		_, _ = fmt.Fprintf(w, "edited-migrations: %s: COVERED: this head holds %d of them no longer, and its baseline covers them\n", c.Store, c.Covered)
	}
	for _, gone := range c.Withdrawn {
		_, _ = fmt.Fprintf(w, "edited-migrations: %s: WITHDRAWN %s: this head does not hold it, and its number stays taken\n", c.Store, gone)
	}
	for _, refusal := range c.Refusals {
		_, _ = fmt.Fprintf(w, "edited-migrations: %s: REFUSED %v\n", c.Store, refusal)
	}
}

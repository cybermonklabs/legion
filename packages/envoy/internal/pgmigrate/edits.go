package pgmigrate

import (
	"fmt"
	"io"
	"slices"
	"strings"
)

type EditRule int

const (
	ReplacesRule EditRule = iota
	StatementRule
)

func (r EditRule) String() string {
	switch r {
	case ReplacesRule:
		return "replaces rule"
	case StatementRule:
		return "statement rule"
	}
	return fmt.Sprintf("EditRule(%d)", int(r))
}

type EditCheck struct {
	Store     string
	Rule      EditRule
	Compared  int
	Unchanged int
	Declared  int
	Refusals  []error
}

func CheckEdits(store string, rule EditRule, base, head []Migration, deferred ...func(int) bool) *EditCheck {
	byVersion := make(map[int]Migration, len(head))
	for _, migration := range head {
		byVersion[migration.Version] = migration
	}
	check := &EditCheck{Store: store, Rule: rule, Compared: len(base)}
	for _, file := range base {
		first := file.RecordedIdentity()
		migration, ok := byVersion[file.Version]
		chain := brokenChain(file, migration)
		var landed string
		changed := false
		if ok && migration.Checksum != file.Checksum {
			if rule == StatementRule {
				landed, changed = landedDifference(file, migration)
			} else {
				landed, changed = supersedesDifference(file, migration)
			}
		}
		switch {
		case !ok:
			check.Refusals = append(check.Refusals, fmt.Errorf(
				"the base holds %s and this head has no migration of version %d: every database that ran it keeps a version no file of this head names; keep the file",
				file.Identity(), file.Version))
		case migration.Identity() == file.Identity():
			check.Unchanged++
		case changed:
			check.Refusals = append(check.Refusals, fmt.Errorf(
				"%s; a database that applied the base's text keeps what that text made, while a fresh database applies this head's, and no replaces line makes the two agree: leave the file as the base has it, and %s",
				landed, supersedeAdvice(base, head, file, deferred)))
		case migration.RecordedIdentity() != first:
			check.Refusals = append(check.Refusals, fmt.Errorf(
				"%s is %s, and a database the base migrated records version %d as %s, the first identity of the base's %s, which this head's file does not record: that database refuses this head at its next boot; leave the file as the base has it, or make this line its first replaces line, before any other: -- replaces: %s",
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
					"%s is %s, and names the text of %s -- replaces: %s only under another file name, so it does not accept that identity: a database the base accepts may record version %d as %s, and it refuses this head at its next boot; leave the file as the base has it, or make its first replaces lines these, in this order: %s",
					migration.Name, migration.Identity(), what, line, file.Version, line, keptLines(file)))
			case chain == len(file.Replaces):
				add := "add this line after the base's replaces lines: -- replaces: " + line.String()
				if len(migration.Replaces) == 0 {
					add = "add these two lines, in this order: -- replaces: " + first.String() + " and -- replaces: " + line.String()
				}
				check.Refusals = append(check.Refusals, fmt.Errorf(
					"%s is %s, and a database the base migrated may have applied the base's text of version %d, %s, which this head's file does not accept: that database refuses this head at its next boot; leave the file as the base has it, or %s",
					migration.Name, migration.Identity(), file.Version, line, add))
			default:
				check.Refusals = append(check.Refusals, fmt.Errorf(
					"%s is %s, and drops the base's replaces line -- replaces: %s: a database that a release of that text created from empty applied it under version %d, the base accepts that database, and it refuses this head at its next boot; leave the file as the base has it, or make its first replaces lines these, in this order: %s",
					migration.Name, migration.Identity(), line, file.Version, keptLines(file)))
			}
		default:
			check.Declared++
		}
	}
	return check
}

func supersedesDifference(base, head Migration) (string, bool) {
	lines := func(sql string) []landedToken {
		return slices.DeleteFunc(directiveLines(sql), func(line landedToken) bool {
			return !strings.HasPrefix(strings.TrimSpace(line.text), directivePrefix+"supersedes ")
		})
	}
	baseLines, headLines := lines(base.SQL), lines(head.SQL)
	if i := firstDifference(baseLines, headLines, func(a, b landedToken) bool {
		return a.text == b.text && a.line == b.line
	}); i >= 0 {
		return head.Name + " changes a supersedes line of a landed migration: " + differenceAt(baseLines, headLines, i, "supersedes line"), true
	}
	return "", false
}

func supersedeAdvice(base, head []Migration, migration Migration, deferred []func(int) bool) string {
	ordinary := migration.Baseline != nil || migration.Supersedes != nil
	for _, isDeferred := range deferred {
		if isDeferred(migration.Version) {
			ordinary = true
		}
	}
	for _, set := range [][]Migration{base, head} {
		if _, ok := SupersededBy(set, migration); ok {
			ordinary = true
		}
		for _, file := range set {
			if file.Version == migration.Version && (file.Baseline != nil || file.Supersedes != nil) {
				ordinary = true
			}
			if file.Baseline != nil && slices.ContainsFunc(file.Baseline.Covers, func(covered Covered) bool {
				return covered.Version == migration.Version
			}) {
				ordinary = true
			}
		}
	}
	if ordinary {
		return "write the change as an ordinary new migration"
	}
	return "write the change as a new migration with this line above its first statement: -- pgmigrate:supersedes " + migration.Identity().String()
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
		_, _ = fmt.Fprintf(w, "edited-migrations: %s: %s: NOTHING COMPARED: the base holds no forward migration of this store\n", c.Store, c.Rule)
		return
	}
	_, _ = fmt.Fprintf(w, "edited-migrations: %s: %s: compared the %d migrations the base holds: %d unchanged, %d edited accepting what the base records, %d refused\n",
		c.Store, c.Rule, c.Compared, c.Unchanged, c.Declared, len(c.Refusals))
	for _, refusal := range c.Refusals {
		_, _ = fmt.Fprintf(w, "edited-migrations: %s: %s: REFUSED %v\n", c.Store, c.Rule, refusal)
	}
}

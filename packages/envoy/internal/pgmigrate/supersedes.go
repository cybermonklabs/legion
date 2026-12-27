package pgmigrate

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const supersedesMarker = "pgmigrate:supersedes"

var supersedesForm = regexp.MustCompile(`^-- pgmigrate:supersedes ([^\s/]+\.up\.sql) sha256:([0-9a-f]{64})$`)

func readSupersedes(name, sql string) (*Identity, error) {
	if !containsFold(sql, "pgmigrate:") && !containsFold(sql, "supersedes:") {
		return nil, nil
	}
	var identity *Identity
	var problems []error
	seen := map[int]bool{}
	statement := false
	check := func(text string, at int, comment bool) {
		if isMarkerComment(text, "supersedes:") {
			problems = append(problems, fmt.Errorf("migration %s line %d: -- supersedes: declares nothing; write -- pgmigrate:supersedes <name> sha256:<64 lower-case hex digits> before the first statement", name, lineOf(sql, at)))
			return
		}
		if !isMarkerComment(text, "pgmigrate:") {
			return
		}
		words := strings.Fields(strings.TrimLeft(text[2:], " \t\f\v"))
		if len(words) == 0 {
			return
		}
		directive := words[0]
		switch directive {
		case "pgmigrate:non-transactional":
			if text == nonTransactionalMarker {
				return
			}
		case "pgmigrate:baseline":
			if text == baselineMarker {
				return
			}
		case "pgmigrate:from":
			if baselineFromForm.MatchString(text) {
				return
			}
		case "pgmigrate:release":
			if baselineReleaseForm.MatchString(text) {
				return
			}
		case "pgmigrate:covers":
			if coversForm.MatchString(text) {
				return
			}
		case statementTimeoutMarker:
			if statementTimeoutForm.MatchString(text) {
				return
			}
		case supersedesMarker:
		}
		if directive != supersedesMarker {
			problems = append(problems, fmt.Errorf("migration %s line %d: unknown directive %q; each -- pgmigrate: directive must use the exact case, spacing and arguments its reader accepts", name, lineOf(sql, at), text))
			return
		}
		match := supersedesForm.FindStringSubmatch(text)
		if !comment || statement || match == nil || at > 0 && sql[at-1] != '\n' {
			problems = append(problems, fmt.Errorf("migration %s line %d: a supersedes line must stand alone on its line, outside every literal and comment body, before the first statement: -- pgmigrate:supersedes <name> sha256:<64 lower-case hex digits>", name, lineOf(sql, at)))
			return
		}
		if identity != nil {
			problems = append(problems, fmt.Errorf("migration %s line %d: a migration may declare only one supersedes line", name, lineOf(sql, at)))
			return
		}
		identity = &Identity{Name: match[1], Checksum: match[2]}
	}
	_ = scanSQL(sql, func(token sqlToken) error {
		switch token.kind {
		case sqlSpace:
		case sqlComment:
			text := strings.TrimSuffix(sql[token.start:token.end], "\r")
			if isMarkerComment(text, "pgmigrate:") || isMarkerComment(text, "supersedes:") {
				seen[token.start] = true
				check(text, token.start, true)
			}
		default:
			statement = true
		}
		return nil
	})
	for start := 0; start < len(sql); {
		end := len(sql)
		if newline := strings.IndexByte(sql[start:], '\n'); newline >= 0 {
			end = start + newline
		}
		text := strings.TrimLeft(strings.TrimSuffix(sql[start:end], "\r"), " \t\f\v")
		at := start + len(strings.TrimSuffix(sql[start:end], "\r")) - len(text)
		if !seen[at] {
			check(text, at, false)
		}
		start = end + 1
	}
	return identity, errors.Join(problems...)
}

func supersedesLine(m Migration) int {
	for i, line := range strings.Split(m.SQL, "\n") {
		if isMarkerComment(line, supersedesMarker) {
			return i + 1
		}
	}
	return 1
}

func supersededMigration(set []Migration, identity Identity) (Migration, bool) {
	for _, m := range set {
		if m.Identity() == identity || slices.Contains(m.Replaces, identity) {
			return m, true
		}
	}
	return Migration{}, false
}

// SupersededBy returns the migration that supersedes migration in set.
func SupersededBy(set []Migration, migration Migration) (Migration, bool) {
	for _, m := range set {
		if m.Supersedes != nil && (migration.Identity() == *m.Supersedes || slices.Contains(migration.Replaces, *m.Supersedes)) {
			return m, true
		}
	}
	return Migration{}, false
}

func checkSupersedes(set []Migration) []error {
	var problems []error
	seen := map[int]string{}
	for _, m := range set {
		if m.Supersedes == nil {
			continue
		}
		refuse := func(reason string, args ...any) {
			problems = append(problems, fmt.Errorf("migration %s line %d: %s", m.Name, supersedesLine(m), fmt.Sprintf(reason, args...)))
		}
		old, ok := supersededMigration(set, *m.Supersedes)
		switch {
		case !ok:
			refuse("supersedes %s, which the set neither holds nor names in a replaces line", *m.Supersedes)
		case old.Version >= m.Version:
			refuse("supersedes %s of version %d, which is not below its own version %d", old.Name, old.Version, m.Version)
		case m.Baseline != nil || old.Baseline != nil:
			refuse("a baseline can neither supersede a migration nor be superseded; add an ordinary migration")
		case old.acceptsText(m.Checksum) || slices.ContainsFunc(m.Replaces, func(id Identity) bool { return old.acceptsText(id.Checksum) }):
			refuse("supersedes %s, but both files accept the same applied text; their current checksums and replaces lines must be disjoint so a release holding only %s refuses its skip", old.Name, old.Name)
		case old.Supersedes != nil:
			refuse("supersedes %s, which itself supersedes another migration; supersedes chains are refused", old.Name)
		case seen[old.Version] != "":
			refuse("supersedes %s, which %s already supersedes; two migrations cannot supersede one file", old.Name, seen[old.Version])
		default:
			seen[old.Version] = m.Name
		}
	}
	return problems
}

// CheckDeferredSupersedes refuses pairs whose build is deferred by the store.
func CheckDeferredSupersedes(set []Migration, deferred func(int) bool) error {
	for _, m := range set {
		if m.Supersedes == nil {
			continue
		}
		old, ok := supersededMigration(set, *m.Supersedes)
		if ok && (deferred(m.Version) || deferred(old.Version)) {
			return fmt.Errorf("migration %s line %d supersedes %s: a deferred index migration can neither supersede another nor be superseded; add an ordinary new migration", m.Name, supersedesLine(m), old.Name)
		}
	}
	return nil
}

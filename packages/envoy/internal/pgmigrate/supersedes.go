package pgmigrate

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// supersedesDirective is the directive a supersedes line declares after directivePrefix. Load reads
// every -- comment whose text, after its two dashes and any space, begins with directiveWord and
// then, after any space, with this, in any case, as a supersedes line, so a misspelt one is refused
// and not read as prose that a landed file may change.
const supersedesDirective = "supersedes"

// directiveWord is directivePrefix without its dashes and the space after them: what the text of a
// -- comment that reads as a directive begins with, in any case, after them and any space.
var directiveWord = strings.TrimPrefix(directivePrefix, "-- ")

// unprefixedSupersedesMarker opens a supersedes line written without directivePrefix, as a replaces
// line is written (replacesMarker). No runner reads such a comment, and the statement rule lets a
// landed file change it as prose, so a fresh database would run the text its author meant it to
// skip: Load refuses every -- comment whose text, after its two dashes and any space, begins with
// it in any case.
const unprefixedSupersedesMarker = supersedesDirective + ":"

// supersedesForm is the one form a supersedes line takes: the comment alone on its line, from the
// line's first byte, naming a forward migration's file and its sha256 in lower-case hex, as a
// replaces line names one (replacesForm). A line ending is not part of it: readSupersedes reads the
// comment without a trailing carriage return.
var supersedesForm = regexp.MustCompile(`^` + regexp.QuoteMeta(directivePrefix+supersedesDirective) + ` ([^\s/]+\.up\.sql) sha256:([0-9a-f]{64})$`)

// isSupersedesComment says whether text, from a -- on, reads as a supersedes line, well formed or
// not: in any case, with or without space after the dashes and after the directive's colon.
func isSupersedesComment(text string) bool {
	if !strings.HasPrefix(text, "--") {
		return false
	}
	rest := strings.TrimLeft(text[2:], " \t\f\v")
	return hasPrefixFold(rest, directiveWord) && hasPrefixFold(strings.TrimLeft(rest[len(directiveWord):], " \t\f\v"), supersedesDirective)
}

// isUnprefixedSupersedesComment says whether text, from a -- on, reads as a supersedes line written
// without directivePrefix (unprefixedSupersedesMarker).
func isUnprefixedSupersedesComment(text string) bool {
	return strings.HasPrefix(text, "--") && hasPrefixFold(strings.TrimLeft(text[2:], " \t\f\v"), unprefixedSupersedesMarker)
}

// readSupersedes reads the supersedes line of the forward migration name, of text sql: the --
// comment that names the identity of the landed migration it supersedes (Migration.Supersedes),
// with the line it stands on, or nil and 0 where the file holds none. It reads the text as Postgres
// reads it (scanSQL), and a line that ends in a carriage return without it, as readReplaces reads
// a replaces line. It refuses, naming the file and the line: a comment that reads as a supersedes
// line (isSupersedesComment) and is not of supersedesForm; a second supersedes line, since a runner
// skips a superseded migration for the one migration that moves its data; a -- supersedes: comment
// without directivePrefix (unprefixedSupersedesMarker); and a line that reads as a supersedes line
// where Postgres reads no comment of its own (linesInsideLiterals). Read as declaring nothing, the
// last two would let a database run the text their author meant it to skip.
func readSupersedes(name, sql string) (*Identity, int, error) {
	if !containsFold(sql, supersedesDirective) {
		return nil, 0, nil
	}
	var supersedes *Identity
	var supersedesLine int
	var problems []error
	supersedesCommentStarts := map[int]bool{}
	lineOf := lineCounter(sql)
	_ = scanSQL(sql, func(token sqlToken) error {
		if token.kind != sqlComment {
			return nil
		}
		text := strings.TrimSuffix(sql[token.start:token.end], "\r")
		switch {
		case isUnprefixedSupersedesComment(text):
			problems = append(problems, fmt.Errorf(
				"migration %s line %d: %q reads as a supersedes line without the %s prefix, so no runner reads it and a landed file may change it as prose: write it as -- pgmigrate:supersedes <version>_<name>.up.sql sha256:<64 lower-case hex digits>, or reword the comment so that it does not begin with %s",
				name, lineOf(token.start), text, directivePrefix, unprefixedSupersedesMarker))
		case isSupersedesComment(text):
			supersedesCommentStarts[token.start] = true
			line := lineOf(token.start)
			match := supersedesForm.FindStringSubmatch(text)
			switch {
			case match == nil || token.start > 0 && sql[token.start-1] != '\n':
				problems = append(problems, fmt.Errorf(
					"migration %s line %d: %q is not a supersedes line: write it alone on its line, as -- pgmigrate:supersedes <version>_<name>.up.sql sha256:<64 lower-case hex digits>, naming the file and checksum of the landed migration this one supersedes",
					name, line, text))
			case supersedes != nil:
				problems = append(problems, fmt.Errorf(
					"migration %s line %d is a second supersedes line, after line %d's: a runner skips a superseded migration for the one migration that moves its data, so a file supersedes one migration; keep one line, and supersede each other migration from a new file of its own",
					name, line, supersedesLine))
			default:
				supersedes, supersedesLine = &Identity{Name: match[1], Checksum: match[2]}, line
			}
		}
		return nil
	})
	for _, line := range linesInsideLiterals(sql, supersedesCommentStarts, isSupersedesComment) {
		problems = append(problems, fmt.Errorf(
			"migration %s line %d reads as a supersedes line, but Postgres reads it as part of a string literal, a dollar-quoted body, a continued string or a /* */ comment, where it declares nothing, so a runner would apply the migration it names: put it on a line of its own outside every literal",
			name, line))
	}
	if len(problems) > 0 {
		return nil, 0, errors.Join(problems...)
	}
	return supersedes, supersedesLine, nil
}

// checkSupersedes refuses each supersedes line of migrations, the set Load read in version order,
// that names anything but one landed migration a runner can skip, naming the superseding file and
// its line: a name no file of the set has; a file whose version is not below the superseding
// file's, since the superseding migration moves the data of the one it supersedes and so runs
// after it wherever a database applied both; a file whose text is not the one the line names, since
// the line names the landed text a database must not run; a file that supersedes another itself,
// since a database that skipped it would keep data that only its text moves; and a file that two
// or more files supersede, naming each, since a runner skips a migration for one migration that
// moves its data. present holds every entry of the set's directory: a name it holds that no
// migration has is a file Load refused on its own, whose refusal says why, so it is not refused
// again here.
func checkSupersedes(migrations []Migration, present map[string]bool) []error {
	var problems []error
	// The lookups are built at the first supersedes line, so a set that holds none allocates nothing
	// here.
	var byName map[string]*Migration
	var supersededBy map[string][]*Migration
	var superseded []string
	for i := range migrations {
		migration := &migrations[i]
		named := migration.Supersedes
		if named == nil {
			continue
		}
		if byName == nil {
			byName = make(map[string]*Migration, len(migrations))
			for j := range migrations {
				byName[migrations[j].Name] = &migrations[j]
			}
			supersededBy = map[string][]*Migration{}
		}
		target, ok := byName[named.Name]
		if !ok {
			if !present[named.Name] {
				problems = append(problems, fmt.Errorf(
					"migration %s line %d supersedes %s, which is no file of this set: name the landed migration this one supersedes by its file name and the sha256 of its text",
					migration.Name, migration.supersedesLine, named.Name))
			}
			continue
		}
		if len(supersededBy[named.Name]) == 0 {
			superseded = append(superseded, named.Name)
		}
		supersededBy[named.Name] = append(supersededBy[named.Name], migration)
		if target.Version >= migration.Version {
			problems = append(problems, fmt.Errorf(
				"migration %s line %d supersedes %s, of version %d, which is not below its own version %d: a migration moves the data of the one it supersedes, so it runs after it wherever a database applied both; supersede a migration of a lower version",
				migration.Name, migration.supersedesLine, named.Name, target.Version, migration.Version))
			continue
		}
		if target.Checksum != named.Checksum {
			problems = append(problems, fmt.Errorf(
				"migration %s line %d supersedes %s, but that file's text is sha256:%s: a runner skips the file only for the text the line names, and a landed file never changes, so write the checksum of the file as it landed",
				migration.Name, migration.supersedesLine, named, target.Checksum))
		}
		if target.Supersedes != nil {
			problems = append(problems, fmt.Errorf(
				"migration %s line %d supersedes %s, which supersedes %s on its line %d: a database that applied %s and skips %s would keep data that only the skipped text moves; supersede only a migration that supersedes none",
				migration.Name, migration.supersedesLine, target.Name, target.Supersedes.Name, target.supersedesLine, target.Supersedes.Name, target.Name))
		}
	}
	for _, name := range superseded {
		superseding := supersededBy[name]
		if len(superseding) < 2 {
			continue
		}
		lines := make([]string, len(superseding))
		for i, migration := range superseding {
			lines[i] = fmt.Sprintf("%s line %d", migration.Name, migration.supersedesLine)
		}
		problems = append(problems, fmt.Errorf(
			"migrations %s supersede the same migration %s: a runner skips a superseded migration for the one migration that moves its data; keep the supersedes line in one of them",
			joinList(lines), name))
	}
	return problems
}

// SupersededBy is the migration of migrations whose supersedes line names migration's identity
// (Migration.Supersedes), and whether one does. A runner asks it before it applies migration: a
// database whose version table does not record migration's version runs none of its text, and the
// migration this answers makes the schema on it. A set that Load or LoadBuilt gave holds at most
// one such migration for each migration, of a higher version, since Load refuses two files that
// supersede one migration and every line that names no file of the set, another text, or a file
// of the same or a higher version.
func SupersededBy(migrations []Migration, migration Migration) (Migration, bool) {
	identity := migration.Identity()
	for i := range migrations {
		if named := migrations[i].Supersedes; named != nil && *named == identity {
			return migrations[i], true
		}
	}
	return Migration{}, false
}

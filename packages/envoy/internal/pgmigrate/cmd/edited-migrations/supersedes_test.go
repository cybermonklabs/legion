package main

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// TestEditedMigrationsHoldTheSupersedesLinesOfALandedFile runs the command over a repository of
// the test's own, whose base commit holds four migrations in each store's directory (stores), the
// third superseding the first, under each store's rule, Dispatch's statement rule and the broker's
// replaces rule, against a tree that edits that store's files alone. Each edit of a landed file
// keeps a valid chain of replaces lines: the head file declares the base file's identity. Under
// both rules the third file's supersedes line removed, or changed to name the second file, and a
// supersedes line added to the fourth file, which had none, are each refused, exit 1, naming the
// file, the line and the supersedes line, with the base's where it has one; a second supersedes
// line in the third file is refused by Load before any comparison, exit 2, naming the file and
// both lines. A new fifth file that supersedes the fourth passes under both rules, exit 0: a file
// of a version the base does not hold is not compared. A changed statement of the second file is
// refused under the statement rule, naming the supersedes line as the way to replace a landed
// migration a database must not run, and passes under the replaces rule, which holds a landed
// file's supersedes lines and not its statements. The statement rule names no supersedes line
// where Load would refuse it: a changed statement of the third file says that no line can name
// it, since it supersedes the first; and a changed statement of the first file, with the third's
// supersedes line renamed to the first's new text so that Load accepts the head, says that no
// line can name the first, since the third supersedes it already, beside the refusal of the
// third's changed line. Under the replaces rule both statement changes pass, and the third's
// changed supersedes line is refused. The third file's supersedes line moved to its second line
// is refused under the statement rule, which holds a directive line's place, and passes under the
// replaces rule, which compares the lines' text alone. The control is the base's own files, which
// pass under both rules.
func TestEditedMigrationsHoldTheSupersedesLinesOfALandedFile(t *testing.T) {
	// Not parallel: run finds the repository from the process's working directory, which t.Chdir
	// sets, and the test takes every GIT_ variable out of the process's environment and names no
	// configuration file (isolateGit), so that neither its own git nor run's reads the repository
	// or the settings of the machine it runs on.
	isolateGit(t)
	repository := t.TempDir()
	const (
		first, second, third, fourth, fifth = "0001_first.up.sql", "0002_second.up.sql", "0003_third.up.sql", "0004_fourth.up.sql", "0005_fifth.up.sql"
		firstText, secondText, fourthText   = "create table first (id integer);\n", "create table second (id integer);\n", "create table fourth (id integer);\n"
		thirdStatement                      = "create table third (id integer);\n"
	)
	identity := func(name, text string) pgmigrate.Identity {
		return pgmigrate.Identity{Name: name, Checksum: pgmigrate.Checksum([]byte(text))}
	}
	supersedes := func(landed pgmigrate.Identity) string { return "-- pgmigrate:supersedes " + landed.String() }
	replaces := func(landed pgmigrate.Identity) string { return "-- replaces: " + landed.String() + "\n" }
	firstIdentity, secondIdentity, fourthIdentity := identity(first, firstText), identity(second, secondText), identity(fourth, fourthText)
	thirdText := supersedes(firstIdentity) + "\n" + thirdStatement
	thirdIdentity := identity(third, thirdText)

	runGit(t, repository, "init", "-q")
	for _, store := range stores {
		for name, text := range map[string]string{first: firstText, second: secondText, third: thirdText, fourth: fourthText} {
			writeMigration(t, repository, store.name, name, text)
		}
	}
	runGit(t, repository, "add", "-A")
	runGit(t, repository, "commit", "-q", "-m", "base")
	base := runGit(t, repository, "rev-parse", "HEAD")
	t.Chdir(repository)

	// statementRefusal is the statement rule's refusal of a head file for difference, which asks for
	// a new migration and ends with remedy, what it says of superseding the base's file.
	statementRefusal := func(difference, remedy string) string {
		return difference + "; a database that applied the base's text keeps what that text made, while a fresh database applies this head's, and no replaces line makes the two agree: leave the file as the base has it, and write the change as a new migration; " + remedy
	}
	// supersedeWith is the remedy of a base file that a new migration's supersedes line can name.
	supersedeWith := func(landed pgmigrate.Identity) string {
		return "where a database must not run the base's text, give the new migration the line " + supersedes(landed) + ": a database that has not applied the base's text then skips it, while one that applied it keeps what it made, so the new migration's text must hold on both"
	}
	// supersedesTheFirst is the remedy of the third file, which supersedes the first, and
	// supersededByTheThird that of the first: Load refuses a line that names either.
	const supersedesTheFirst = "no -- pgmigrate:supersedes line can name the base's file, since it supersedes 0001_first.up.sql: a database that applied 0001_first.up.sql and skipped the base's file would keep data that only the base's text moves"
	const supersededByTheThird = "no -- pgmigrate:supersedes line can name the base's file, since 0003_third.up.sql supersedes it already: a runner skips a superseded migration for the one migration that moves its data"
	const supersedesRefusal = "; a database the base migrated skipped or applied each migration as the base's supersedes lines say, and records which, while a fresh database would skip or apply each as this head's say, and no replaces line makes the two agree: leave the file as the base has it; a supersedes line goes only in a new migration"
	const (
		unchanged  = "4 unchanged, 0 edited accepting what the base records, 0 refused"
		oneEdited  = "3 unchanged, 1 edited accepting what the base records, 0 refused"
		oneRefused = "3 unchanged, 0 edited accepting what the base records, 1 refused"
	)
	// outcome is what the command prints of the store whose files a case edits: its check's counts
	// and its refusals' reasons, in the base's order, or, for a head Load refuses, Load's reason
	// alone.
	type outcome struct {
		counts, unloaded string
		refused          []string
	}
	firstEdited := "create table first (id bigint);\n" + replaces(firstIdentity)
	firstEditedIdentity := identity(first, firstEdited)
	cases := []struct {
		name  string
		files map[string]string
		// outcomes holds each store's outcome, by its name in stores.
		outcomes map[string]outcome
	}{
		{
			name:     "the base's own files",
			outcomes: map[string]outcome{"dispatch": {counts: unchanged}, "broker": {counts: unchanged}},
		},
		{
			name:     "a new file that supersedes a landed one",
			files:    map[string]string{fifth: supersedes(fourthIdentity) + "\ncreate table fifth (id integer);\n"},
			outcomes: map[string]outcome{"dispatch": {counts: unchanged}, "broker": {counts: unchanged}},
		},
		{
			name:  "a changed statement with its replaces line",
			files: map[string]string{second: "create table second (id bigint);\n" + replaces(secondIdentity)},
			outcomes: map[string]outcome{
				"dispatch": {counts: oneRefused, refused: []string{statementRefusal(`0002_second.up.sql changes a statement of a landed migration: its line 1 has the token "bigint" where the base's line 1 has "integer"`, supersedeWith(secondIdentity))}},
				"broker":   {counts: oneEdited},
			},
		},
		{
			name:  "a changed statement of a file that supersedes another",
			files: map[string]string{third: supersedes(firstIdentity) + "\ncreate table third (id bigint);\n" + replaces(thirdIdentity)},
			outcomes: map[string]outcome{
				"dispatch": {counts: oneRefused, refused: []string{statementRefusal(`0003_third.up.sql changes a statement of a landed migration: its line 2 has the token "bigint" where the base's line 2 has "integer"`, supersedesTheFirst)}},
				"broker":   {counts: oneEdited},
			},
		},
		{
			name:  "a changed statement of a superseded file, with the superseding line renamed to its text",
			files: map[string]string{first: firstEdited, third: supersedes(firstEditedIdentity) + "\n" + thirdStatement + replaces(thirdIdentity)},
			outcomes: map[string]outcome{
				"dispatch": {counts: "2 unchanged, 0 edited accepting what the base records, 2 refused", refused: []string{
					statementRefusal(`0001_first.up.sql changes a statement of a landed migration: its line 1 has the token "bigint" where the base's line 1 has "integer"`, supersededByTheThird),
					statementRefusal(fmt.Sprintf("0003_third.up.sql changes a directive line of a landed migration: its line 1 has the directive line %q where the base's line 1 has %q", supersedes(firstEditedIdentity), supersedes(firstIdentity)), supersedesTheFirst),
				}},
				"broker": {counts: "2 unchanged, 1 edited accepting what the base records, 1 refused", refused: []string{
					fmt.Sprintf("0003_third.up.sql changes a supersedes line of a landed migration: its line 1 has the supersedes line %q where the base's line 1 has %q", supersedes(firstEditedIdentity), supersedes(firstIdentity)) + supersedesRefusal,
				}},
			},
		},
		{
			name:  "a landed file's supersedes line removed",
			files: map[string]string{third: thirdStatement + replaces(thirdIdentity)},
			outcomes: map[string]outcome{
				"dispatch": {counts: oneRefused, refused: []string{statementRefusal(fmt.Sprintf("0003_third.up.sql changes a directive line of a landed migration: it lacks the directive line %q of the base's line 1", supersedes(firstIdentity)), supersedesTheFirst)}},
				"broker":   {counts: oneRefused, refused: []string{fmt.Sprintf("0003_third.up.sql changes a supersedes line of a landed migration: it lacks the supersedes line %q of the base's line 1", supersedes(firstIdentity)) + supersedesRefusal}},
			},
		},
		{
			name:  "a landed file's supersedes line changed to name another file",
			files: map[string]string{third: supersedes(secondIdentity) + "\n" + thirdStatement + replaces(thirdIdentity)},
			outcomes: map[string]outcome{
				"dispatch": {counts: oneRefused, refused: []string{statementRefusal(fmt.Sprintf("0003_third.up.sql changes a directive line of a landed migration: its line 1 has the directive line %q where the base's line 1 has %q", supersedes(secondIdentity), supersedes(firstIdentity)), supersedesTheFirst)}},
				"broker":   {counts: oneRefused, refused: []string{fmt.Sprintf("0003_third.up.sql changes a supersedes line of a landed migration: its line 1 has the supersedes line %q where the base's line 1 has %q", supersedes(secondIdentity), supersedes(firstIdentity)) + supersedesRefusal}},
			},
		},
		{
			name:  "a second supersedes line added to a landed file",
			files: map[string]string{third: thirdText + supersedes(secondIdentity) + "\n" + replaces(thirdIdentity)},
			outcomes: map[string]outcome{
				"dispatch": {unloaded: "migration 0003_third.up.sql line 3 is a second supersedes line, after line 1's: a runner skips a superseded migration for the one migration that moves its data, so a file supersedes one migration; keep one line, and supersede each other migration from a new file of its own"},
				"broker":   {unloaded: "migration 0003_third.up.sql line 3 is a second supersedes line, after line 1's: a runner skips a superseded migration for the one migration that moves its data, so a file supersedes one migration; keep one line, and supersede each other migration from a new file of its own"},
			},
		},
		{
			name:  "a supersedes line added to a landed file that had none",
			files: map[string]string{fourth: supersedes(secondIdentity) + "\n" + fourthText + replaces(fourthIdentity)},
			outcomes: map[string]outcome{
				"dispatch": {counts: oneRefused, refused: []string{statementRefusal(fmt.Sprintf("0004_fourth.up.sql changes a directive line of a landed migration: its line 1 has the directive line %q, after the base's last directive line", supersedes(secondIdentity)), supersedeWith(fourthIdentity))}},
				"broker":   {counts: oneRefused, refused: []string{fmt.Sprintf("0004_fourth.up.sql changes a supersedes line of a landed migration: its line 1 has the supersedes line %q, after the base's last supersedes line", supersedes(secondIdentity)) + supersedesRefusal}},
			},
		},
		{
			name:  "a landed file's supersedes line moved to another line",
			files: map[string]string{third: thirdStatement + supersedes(firstIdentity) + "\n" + replaces(thirdIdentity)},
			outcomes: map[string]outcome{
				"dispatch": {counts: oneRefused, refused: []string{statementRefusal(fmt.Sprintf("0003_third.up.sql changes a directive line of a landed migration: its line 2 has the directive line %q where the base's line 1 has %q", supersedes(firstIdentity), supersedes(firstIdentity)), supersedesTheFirst)}},
				"broker":   {counts: oneEdited},
			},
		},
	}
	for _, store := range stores {
		t.Run(store.name, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					want, ok := tc.outcomes[store.name]
					if !ok {
						t.Fatalf("the case holds no outcome of the store %s", store.name)
					}
					runGit(t, repository, "checkout", "-q", "--", ".")
					runGit(t, repository, "clean", "-q", "-f", "-d")
					for name, text := range tc.files {
						writeMigration(t, repository, store.name, name, text)
					}
					// The command checks the stores in their order and stops at a set Load refuses, so
					// it prints every store's check before the edited one, each unchanged.
					var stdout []string
					for _, each := range stores {
						if each.name != store.name {
							stdout = append(stdout, fmt.Sprintf("edited-migrations: %s: %s: compared the 4 migrations the base holds: %s", each.name, each.rule, unchanged))
							continue
						}
						if want.unloaded != "" {
							checkRun(t, base, 2, stdout, fmt.Sprintf("edited-migrations: %s: load this tree's %s: %s\n", each.name, each.dir, want.unloaded))
							return
						}
						stdout = append(stdout, fmt.Sprintf("edited-migrations: %s: %s: compared the 4 migrations the base holds: %s", each.name, each.rule, want.counts))
						for _, refused := range want.refused {
							stdout = append(stdout, fmt.Sprintf("edited-migrations: %s: %s: REFUSED %s", each.name, each.rule, refused))
						}
					}
					if len(want.refused) > 0 {
						checkRun(t, base, 1, append(stdout, "edited-migrations: NOT OK"), "")
						return
					}
					checkRun(t, base, 0, append(stdout, "edited-migrations: ok"), "")
				})
			}
		})
	}
}

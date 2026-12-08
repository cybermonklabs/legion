package main

import (
	"strconv"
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

	firstEdited := "create table first (id bigint);\n" + replaces(firstIdentity)
	firstEditedIdentity := identity(first, firstEdited)
	cases := []struct {
		name     string
		files    map[string]string
		outcomes map[string]editOutcome
	}{
		{
			name:     "the base's own files",
			outcomes: map[string]editOutcome{"dispatch": {unchanged: 4}, "broker": {unchanged: 4}},
		},
		{
			name:     "a new file that supersedes a landed one",
			files:    map[string]string{fifth: supersedes(fourthIdentity) + "\ncreate table fifth (id integer);\n"},
			outcomes: map[string]editOutcome{"dispatch": {unchanged: 4}, "broker": {unchanged: 4}},
		},
		{
			name:  "a changed statement with its replaces line",
			files: map[string]string{second: "create table second (id bigint);\n" + replaces(secondIdentity)},
			outcomes: map[string]editOutcome{
				"dispatch": {unchanged: 3, refused: []editRefusal{{file: second, facts: []string{"line 1", `"bigint"`, `"integer"`, supersedes(secondIdentity)}}}},
				"broker":   {unchanged: 3, declared: 1},
			},
		},
		{
			name:  "a changed statement of a file that supersedes another",
			files: map[string]string{third: supersedes(firstIdentity) + "\ncreate table third (id bigint);\n" + replaces(thirdIdentity)},
			outcomes: map[string]editOutcome{
				"dispatch": {unchanged: 3, refused: []editRefusal{{file: third, facts: []string{"line 2", `"bigint"`, `"integer"`, first}, noAdvice: supersedes(thirdIdentity)}}},
				"broker":   {unchanged: 3, declared: 1},
			},
		},
		{
			name:  "a changed statement of a superseded file, with the superseding line renamed to its text",
			files: map[string]string{first: firstEdited, third: supersedes(firstEditedIdentity) + "\n" + thirdStatement + replaces(thirdIdentity)},
			outcomes: map[string]editOutcome{
				"dispatch": {unchanged: 2, refused: []editRefusal{
					{file: first, facts: []string{"line 1", `"bigint"`, `"integer"`, third}, noAdvice: supersedes(firstIdentity)},
					{file: third, facts: []string{"line 1", strconv.Quote(supersedes(firstEditedIdentity)), strconv.Quote(supersedes(firstIdentity)), first}, noAdvice: supersedes(thirdIdentity)},
				}},
				"broker": {unchanged: 2, declared: 1, refused: []editRefusal{
					{file: third, facts: []string{"line 1", strconv.Quote(supersedes(firstEditedIdentity)), strconv.Quote(supersedes(firstIdentity))}},
				}},
			},
		},
		{
			name:  "a landed file's supersedes line removed",
			files: map[string]string{third: thirdStatement + replaces(thirdIdentity)},
			outcomes: map[string]editOutcome{
				"dispatch": {unchanged: 3, refused: []editRefusal{{file: third, facts: []string{"line 1", strconv.Quote(supersedes(firstIdentity))}, noAdvice: supersedes(thirdIdentity)}}},
				"broker":   {unchanged: 3, refused: []editRefusal{{file: third, facts: []string{"line 1", strconv.Quote(supersedes(firstIdentity))}}}},
			},
		},
		{
			name:  "a landed file's supersedes line changed to name another file",
			files: map[string]string{third: supersedes(secondIdentity) + "\n" + thirdStatement + replaces(thirdIdentity)},
			outcomes: map[string]editOutcome{
				"dispatch": {unchanged: 3, refused: []editRefusal{{file: third, facts: []string{"line 1", strconv.Quote(supersedes(secondIdentity)), strconv.Quote(supersedes(firstIdentity))}, noAdvice: supersedes(thirdIdentity)}}},
				"broker":   {unchanged: 3, refused: []editRefusal{{file: third, facts: []string{"line 1", strconv.Quote(supersedes(secondIdentity)), strconv.Quote(supersedes(firstIdentity))}}}},
			},
		},
		{
			name:  "a second supersedes line added to a landed file",
			files: map[string]string{third: thirdText + supersedes(secondIdentity) + "\n" + replaces(thirdIdentity)},
			outcomes: map[string]editOutcome{
				"dispatch": {unloaded: []string{third, "line 3", "line 1"}},
				"broker":   {unloaded: []string{third, "line 3", "line 1"}},
			},
		},
		{
			name:  "a supersedes line added to a landed file that had none",
			files: map[string]string{fourth: supersedes(secondIdentity) + "\n" + fourthText + replaces(fourthIdentity)},
			outcomes: map[string]editOutcome{
				"dispatch": {unchanged: 3, refused: []editRefusal{{file: fourth, facts: []string{"line 1", strconv.Quote(supersedes(secondIdentity)), supersedes(fourthIdentity)}}}},
				"broker":   {unchanged: 3, refused: []editRefusal{{file: fourth, facts: []string{"line 1", strconv.Quote(supersedes(secondIdentity))}}}},
			},
		},
		{
			name:  "a landed file's supersedes line moved to another line",
			files: map[string]string{third: thirdStatement + supersedes(firstIdentity) + "\n" + replaces(thirdIdentity)},
			outcomes: map[string]editOutcome{
				"dispatch": {unchanged: 3, refused: []editRefusal{{file: third, facts: []string{"line 2", "line 1", strconv.Quote(supersedes(firstIdentity))}, noAdvice: supersedes(thirdIdentity)}}},
				"broker":   {unchanged: 3, declared: 1},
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
					outcomes := map[string]editOutcome{}
					for _, each := range stores {
						outcomes[each.name] = editOutcome{unchanged: 4}
					}
					outcomes[store.name] = want
					code := 0
					if len(want.unloaded) > 0 {
						code = 2
					} else if len(want.refused) > 0 {
						code = 1
					}
					checkRun(t, repository, base, code, outcomes)
				})
			}
		})
	}
}

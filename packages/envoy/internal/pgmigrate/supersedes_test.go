package pgmigrate

import (
	"fmt"
	"io/fs"
	"maps"
	"strings"
	"testing"
	"testing/fstest"
)

// A migration names, in one -- pgmigrate:supersedes line, the identity of a landed migration of its
// set with a lower version, and Load and LoadBuilt each read it as Migration.Supersedes, which
// SupersededBy answers for the superseded file and for no other; a file with CRLF line endings and
// a non-transactional file, below its marker, hold one as any other file does, and a
// non-transactional file may be superseded. Each other row breaks one rule of the line and is
// refused whole, by both loaders, with one refusal that names the file and the line: a line that
// names no file of the set, another text of the file, a file of the same or of a higher version;
// two files that supersede one migration; a superseded migration that supersedes another; a second
// supersedes line in one file; a line inside a string literal or a dollar-quoted body; a
// -- supersedes: comment without the directive prefix; and each malformed shape of the line. The
// control of every refusal is the first row: the same set with one well-formed line naming the
// landed file, which loads.
func TestASupersedesLineNamesALandedMigrationUnderTheLoadersRules(t *testing.T) {
	t.Parallel()
	const first, second = "create table first (id integer);\n", "create table second (id integer);\n"
	const index = "create index concurrently if not exists second_id on second (id);\n"
	const marked = "-- pgmigrate:non-transactional\n" + index
	secondIdentity := Identity{Name: "0002_second.up.sql", Checksum: sha256Hex(second)}
	// line names the file name and the sha256 of text.
	line := func(name, text string) string {
		return "-- pgmigrate:supersedes " + name + " sha256:" + sha256Hex(text)
	}
	supersedesSecond := line("0002_second.up.sql", second)
	// third is the superseding file's text, which holds lines from its line 2 on.
	third := func(lines ...string) string {
		return "-- The third table takes the second's rows.\n" + strings.Join(lines, "\n") + "\ncreate table third (id integer);\n"
	}
	// landedWith is the two landed files, first and second, with files added or put in their place.
	landedWith := func(files map[string]string) map[string]string {
		set := map[string]string{"0001_first.up.sql": first, "0002_second.up.sql": second}
		maps.Copy(set, files)
		return set
	}
	// requireSupersedes requires that the file superseding alone holds a supersedes line, naming
	// want, and that SupersededBy answers that file for the file want names and nothing for any other.
	requireSupersedes := func(t *testing.T, got []Migration, superseding string, want Identity) {
		t.Helper()
		for _, migration := range got {
			switch {
			case migration.Name == superseding && (migration.Supersedes == nil || *migration.Supersedes != want):
				t.Errorf("%s supersedes %v, want %v", migration.Name, migration.Supersedes, want)
			case migration.Name != superseding && migration.Supersedes != nil:
				t.Errorf("%s supersedes %v, want none", migration.Name, migration.Supersedes)
			}
			if migration.Supersedes != nil {
				t.Logf("%s supersedes %v", migration.Name, migration.Supersedes)
			}
			by, ok := SupersededBy(got, migration)
			switch {
			case migration.Name == want.Name && (!ok || by.Name != superseding):
				t.Errorf("SupersededBy(%s) = %s, %t; want %s", migration.Name, by.Name, ok, superseding)
			case migration.Name != want.Name && ok:
				t.Errorf("SupersededBy(%s) = %s; want none", migration.Name, by.Name)
			}
		}
	}
	// notALine is the refusal of the malformed comment text on line 2 of 0003_third.up.sql.
	notALine := func(text string) string {
		return fmt.Sprintf("migration 0003_third.up.sql line 2: %q is not a supersedes line: ", text)
	}
	for _, row := range []struct {
		name  string
		files map[string]string
		// refused is how the one refusal begins; empty where the set loads.
		refused string
		// loaded holds the set where it loads.
		loaded func(t *testing.T, got []Migration)
	}{
		{
			name:  "a line naming a lower file's identity loads",
			files: landedWith(map[string]string{"0003_third.up.sql": third(supersedesSecond)}),
			loaded: func(t *testing.T, got []Migration) {
				requireSupersedes(t, got, "0003_third.up.sql", secondIdentity)
			},
		},
		{
			name:  "a line of a file with CRLF line endings loads",
			files: landedWith(map[string]string{"0003_third.up.sql": strings.ReplaceAll(third(supersedesSecond), "\n", "\r\n")}),
			loaded: func(t *testing.T, got []Migration) {
				requireSupersedes(t, got, "0003_third.up.sql", secondIdentity)
			},
		},
		{
			name:  "a non-transactional file holds a line below its marker",
			files: landedWith(map[string]string{"0003_second_id.up.sql": "-- pgmigrate:non-transactional\n" + supersedesSecond + "\n" + index}),
			loaded: func(t *testing.T, got []Migration) {
				requireSupersedes(t, got, "0003_second_id.up.sql", secondIdentity)
				if !got[2].NonTransactional {
					t.Errorf("%s is not read as non-transactional", got[2].Name)
				}
			},
		},
		{
			name: "a non-transactional file is superseded",
			files: map[string]string{
				"0001_first.up.sql":     first,
				"0002_second_id.up.sql": marked,
				"0003_third.up.sql":     third(line("0002_second_id.up.sql", marked)),
			},
			loaded: func(t *testing.T, got []Migration) {
				requireSupersedes(t, got, "0003_third.up.sql", Identity{Name: "0002_second_id.up.sql", Checksum: sha256Hex(marked)})
				if !got[1].NonTransactional {
					t.Errorf("%s is not read as non-transactional", got[1].Name)
				}
			},
		},
		{
			name:    "a line naming no file of the set",
			files:   landedWith(map[string]string{"0003_third.up.sql": third(line("0002_gone.up.sql", second))}),
			refused: "migration 0003_third.up.sql line 2 supersedes 0002_gone.up.sql, which is no file of this set: ",
		},
		{
			name:    "a line whose checksum differs from the named file's",
			files:   landedWith(map[string]string{"0003_third.up.sql": third(line("0002_second.up.sql", "create table second (id bigint);\n"))}),
			refused: "migration 0003_third.up.sql line 2 supersedes 0002_second.up.sql sha256:" + sha256Hex("create table second (id bigint);\n") + ", but that file's text is sha256:" + sha256Hex(second) + ": ",
		},
		{
			name:    "a line naming a file of the same version, its own",
			files:   landedWith(map[string]string{"0003_third.up.sql": third(line("0003_third.up.sql", ""))}),
			refused: "migration 0003_third.up.sql line 2 supersedes 0003_third.up.sql, of version 3, which is not below its own version 3: ",
		},
		{
			name:    "a line naming a file of a higher version",
			files:   landedWith(map[string]string{"0001_first.up.sql": supersedesSecond + "\n" + first}),
			refused: "migration 0001_first.up.sql line 1 supersedes 0002_second.up.sql, of version 2, which is not below its own version 1: ",
		},
		{
			name: "two files superseding one migration",
			files: landedWith(map[string]string{
				"0003_third.up.sql":  third(supersedesSecond),
				"0004_fourth.up.sql": supersedesSecond + "\ncreate table fourth (id integer);\n",
			}),
			refused: "migrations 0003_third.up.sql line 2 and 0004_fourth.up.sql line 1 supersede the same migration 0002_second.up.sql: ",
		},
		{
			name: "a superseded migration that supersedes another",
			files: landedWith(map[string]string{
				"0002_second.up.sql": line("0001_first.up.sql", first) + "\n" + second,
				"0003_third.up.sql":  third(line("0002_second.up.sql", line("0001_first.up.sql", first)+"\n"+second)),
			}),
			refused: "migration 0003_third.up.sql line 2 supersedes 0002_second.up.sql, which supersedes 0001_first.up.sql on its line 1: ",
		},
		{
			name:    "two supersedes lines in one file",
			files:   landedWith(map[string]string{"0003_third.up.sql": third(supersedesSecond, line("0001_first.up.sql", first))}),
			refused: "migration 0003_third.up.sql line 3 is a second supersedes line, after line 2's: ",
		},
		{
			name:    "a line inside a string literal",
			files:   landedWith(map[string]string{"0003_third.up.sql": "select '\n" + supersedesSecond + "\n';\n"}),
			refused: "migration 0003_third.up.sql line 2 reads as a supersedes line, but Postgres reads it as part of a string literal, ",
		},
		{
			name:    "a line inside a dollar-quoted body",
			files:   landedWith(map[string]string{"0003_third.up.sql": "create function third() returns int language sql as $$\n" + supersedesSecond + "\nselect 1 $$;\n"}),
			refused: "migration 0003_third.up.sql line 2 reads as a supersedes line, but Postgres reads it as part of a string literal, ",
		},
		{
			name:    "a -- supersedes: comment without the directive prefix",
			files:   landedWith(map[string]string{"0003_third.up.sql": third("-- Supersedes: 0002_second.up.sql sha256:" + sha256Hex(second))}),
			refused: fmt.Sprintf("migration 0003_third.up.sql line 2: %q reads as a supersedes line without the -- pgmigrate: prefix", "-- Supersedes: 0002_second.up.sql sha256:"+sha256Hex(second)),
		},
		{
			name:    "a --supersedes: comment without the directive prefix or a space",
			files:   landedWith(map[string]string{"0003_third.up.sql": third("--SUPERSEDES: 0002_second.up.sql")}),
			refused: fmt.Sprintf("migration 0003_third.up.sql line 2: %q reads as a supersedes line without the -- pgmigrate: prefix", "--SUPERSEDES: 0002_second.up.sql"),
		},
		{
			name:    "a malformed line: no space after the dashes",
			files:   landedWith(map[string]string{"0003_third.up.sql": third(strings.Replace(supersedesSecond, "-- ", "--", 1))}),
			refused: notALine(strings.Replace(supersedesSecond, "-- ", "--", 1)),
		},
		{
			name:    "a malformed line: a capital directive",
			files:   landedWith(map[string]string{"0003_third.up.sql": third(strings.Replace(supersedesSecond, "pgmigrate:supersedes", "PGMIGRATE:SUPERSEDES", 1))}),
			refused: notALine(strings.Replace(supersedesSecond, "pgmigrate:supersedes", "PGMIGRATE:SUPERSEDES", 1)),
		},
		{
			name:    "a malformed line: a space after the directive's colon",
			files:   landedWith(map[string]string{"0003_third.up.sql": third(strings.Replace(supersedesSecond, ":supersedes", ": supersedes", 1))}),
			refused: notALine(strings.Replace(supersedesSecond, ":supersedes", ": supersedes", 1)),
		},
		{
			name:    "a malformed line: upper-case hex",
			files:   landedWith(map[string]string{"0003_third.up.sql": third("-- pgmigrate:supersedes 0002_second.up.sql sha256:" + strings.ToUpper(sha256Hex(second)))}),
			refused: notALine("-- pgmigrate:supersedes 0002_second.up.sql sha256:" + strings.ToUpper(sha256Hex(second))),
		},
		{
			name:    "a malformed line: a short checksum",
			files:   landedWith(map[string]string{"0003_third.up.sql": third(supersedesSecond[:len(supersedesSecond)-1])}),
			refused: notALine(supersedesSecond[:len(supersedesSecond)-1]),
		},
		{
			name:    "a malformed line: no name",
			files:   landedWith(map[string]string{"0003_third.up.sql": third("-- pgmigrate:supersedes sha256:" + sha256Hex(second))}),
			refused: notALine("-- pgmigrate:supersedes sha256:" + sha256Hex(second)),
		},
		{
			name:    "a malformed line: a name that is not a .up.sql",
			files:   landedWith(map[string]string{"0003_third.up.sql": third(line("0002_second.down.sql", second))}),
			refused: notALine(line("0002_second.down.sql", second)),
		},
		{
			name:    "a malformed line: trailing words",
			files:   landedWith(map[string]string{"0003_third.up.sql": third(supersedesSecond + " because")}),
			refused: notALine(supersedesSecond + " because"),
		},
		{
			name:    "a malformed line: indented",
			files:   landedWith(map[string]string{"0003_third.up.sql": third("  " + supersedesSecond)}),
			refused: notALine(supersedesSecond),
		},
		{
			name:    "a malformed line: after a statement",
			files:   landedWith(map[string]string{"0003_third.up.sql": third("select 1; " + supersedesSecond)}),
			refused: notALine(supersedesSecond),
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			set := fstest.MapFS{}
			for name, text := range row.files {
				set["migrations/"+name] = file(text)
			}
			for _, loader := range []struct {
				name string
				load func(fs.FS, string) ([]Migration, error)
			}{{"Load", Load}, {"LoadBuilt", LoadBuilt}} {
				t.Run(loader.name, func(t *testing.T) {
					got, err := loader.load(set, "migrations")
					if row.refused == "" {
						if err != nil {
							t.Fatalf("%s refused the set: %v", loader.name, err)
						}
						row.loaded(t, got)
						return
					}
					if err == nil || got != nil {
						t.Fatalf("%s = %+v, %v; want the set refused and no migration", loader.name, got, err)
					}
					t.Logf("%s refused: %v", loader.name, err)
					if !strings.HasPrefix(err.Error(), row.refused) || strings.Contains(err.Error(), "\n") {
						t.Errorf("%s refused %q; want one refusal beginning %q", loader.name, err, row.refused)
					}
				})
			}
		})
	}
}

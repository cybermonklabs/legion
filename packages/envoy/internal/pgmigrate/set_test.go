package pgmigrate

import (
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func file(sql string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(sql)} }

// The runners apply what Load returns in the order it returns it, so the order is the versions'
// even where the file names sort otherwise, and a rollback script is never among them: it is read
// onto its forward migration (TestLoadGivesEachDownFileWithItsForwardMigration).
func TestLoadReturnsForwardMigrationsInVersionOrder(t *testing.T) {
	t.Parallel()
	set := fstest.MapFS{
		"migrations/0002_second.up.sql":   file("select 2"),
		"migrations/0002_second.down.sql": file("select -2"),
		"migrations/0010_tenth.up.sql":    file("select 10"),
		"migrations/9_ninth.up.sql":       file("select 9"),
	}
	got, err := Load(set, "migrations")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []Migration{
		{Version: 2, Name: "0002_second.up.sql", SQL: "select 2", Checksum: sha256Hex("select 2"), Down: "select -2", DownName: "0002_second.down.sql"},
		{Version: 9, Name: "9_ninth.up.sql", SQL: "select 9", Checksum: sha256Hex("select 9")},
		{Version: 10, Name: "0010_tenth.up.sql", SQL: "select 10", Checksum: sha256Hex("select 10")},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Load = %+v, want %+v", got, want)
	}
}

// A version past int4 is no longer refused: a migration added since the sets stopped being
// numbered is named for the UTC moment it was created, 14 digits, which the runners' bigint
// version column holds and which sorts after every number.
func TestLoadAcceptsAVersionPastTheIntegerColumn(t *testing.T) {
	t.Parallel()
	set := fstest.MapFS{
		"migrations/0140_last_numbered.up.sql":     file("select 140"),
		"migrations/20261030120000_stamped.up.sql": file("select 1030"),
		"migrations/2147483648_big.up.sql":         file("select 2147483648"),
	}
	got, err := Load(set, "migrations")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []Migration{
		{Version: 140, Name: "0140_last_numbered.up.sql", SQL: "select 140", Checksum: sha256Hex("select 140")},
		{Version: 2147483648, Name: "2147483648_big.up.sql", SQL: "select 2147483648", Checksum: sha256Hex("select 2147483648")},
		{Version: 20261030120000, Name: "20261030120000_stamped.up.sql", SQL: "select 1030", Checksum: sha256Hex("select 1030")},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Load = %+v, want %+v", got, want)
	}
}

// unreadable is a set in which one file is listed but cannot be read.
type unreadable struct {
	fstest.MapFS
	name string
}

var errUnreadable = errors.New("input/output error")

func (u unreadable) Open(name string) (fs.File, error) {
	if name == u.name {
		return nil, errUnreadable
	}
	return u.MapFS.Open(name)
}

func (u unreadable) ReadFile(name string) ([]byte, error) {
	if name == u.name {
		return nil, errUnreadable
	}
	return u.MapFS.ReadFile(name)
}

// Each shape Load refuses is refused whole, naming what it found, and returns no migration: a
// runner that applied the rest would apply a set other than the one written.
func TestLoadRefusesASetARunnerWouldApplyOtherThanAsWritten(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		set  fs.FS
		want []string
	}{
		{
			name: "two migrations share a version",
			set: fstest.MapFS{
				"migrations/0001_first.up.sql":            file("select 1"),
				"migrations/0053_asks_approval.up.sql":    file("select 53"),
				"migrations/0053_message_delivery.up.sql": file("select 53"),
			},
			want: []string{"migrations 0053_asks_approval.up.sql and 0053_message_delivery.up.sql share version 53"},
		},
		{
			name: "three migrations share a version written two ways",
			set: fstest.MapFS{
				"migrations/0007_a.up.sql": file("select 7"),
				"migrations/007_b.up.sql":  file("select 7"),
				"migrations/7_c.up.sql":    file("select 7"),
			},
			want: []string{"migrations 0007_a.up.sql, 007_b.up.sql and 7_c.up.sql share version 7"},
		},
		{
			name: "a name that does not begin with a version",
			set:  fstest.MapFS{"migrations/00x3_typo.up.sql": file("select 3")},
			want: []string{"migration 00x3_typo.up.sql: its name does not begin with a version"},
		},
		{
			name: "a signed version",
			set:  fstest.MapFS{"migrations/+3_signed.up.sql": file("select 3")},
			want: []string{"migration +3_signed.up.sql: its name does not begin with a version"},
		},
		{
			// pgmigratetest.CheckEmbedsEveryFile says why the stores' runners are given such a name;
			// it is refused here rather than skipped.
			name: "a name beginning with an underscore",
			set:  fstest.MapFS{"migrations/_0053_hidden.up.sql": file("select 53")},
			want: []string{"migration _0053_hidden.up.sql: its name does not begin with a version"},
		},
		{
			name: "no separator after the version",
			set:  fstest.MapFS{"migrations/0003.up.sql": file("select 3")},
			want: []string{"migration 0003.up.sql: its name does not begin with a version"},
		},
		{
			name: "version zero",
			set:  fstest.MapFS{"migrations/0000_zero.up.sql": file("select 0")},
			want: []string{"migration 0000_zero.up.sql: version 0000 is not a number from 1 that the runners' bigint version column holds"},
		},
		{
			// A timestamp is 14 digits; 20 digits is past every version column there is, and
			// past the number Go reads the digits into.
			name: "a version past the bigint column",
			set:  fstest.MapFS{"migrations/99999999999999999999_huge.up.sql": file("select 1")},
			want: []string{"migration 99999999999999999999_huge.up.sql: version 99999999999999999999 is not a number from 1 that the runners' bigint version column holds"},
		},
		{
			name: "a forward migration missing .up",
			set:  fstest.MapFS{"migrations/0054_forgot_up.sql": file("select 54")},
			want: []string{"0054_forgot_up.sql is not named <version>_<name>.up.sql or <version>_<name>.down.sql, so no runner would apply it"},
		},
		{
			name: "a file that is not SQL",
			set:  fstest.MapFS{"migrations/README.md": file("notes")},
			want: []string{"README.md is not named <version>_<name>.up.sql"},
		},
		{
			name: "a rollback script without its forward migration",
			set:  fstest.MapFS{"migrations/0054_orphan.down.sql": file("select -54")},
			want: []string{"rollback script 0054_orphan.down.sql has no forward migration 0054_orphan.up.sql"},
		},
		{
			name: "a directory",
			set:  fstest.MapFS{"migrations/0054_nested.up.sql/inner.sql": file("select 54")},
			want: []string{"0054_nested.up.sql is a directory"},
		},
		{
			name: "a file that cannot be read",
			set: unreadable{
				MapFS: fstest.MapFS{
					"migrations/0001_first.up.sql":  file("select 1"),
					"migrations/0002_broken.up.sql": file("select 2"),
				},
				name: "migrations/0002_broken.up.sql",
			},
			want: []string{"read migration 0002_broken.up.sql: input/output error"},
		},
		{
			name: "a rollback script that cannot be read",
			set: unreadable{
				MapFS: fstest.MapFS{
					"migrations/0001_first.up.sql":   file("select 1"),
					"migrations/0001_first.down.sql": file("select -1"),
				},
				name: "migrations/0001_first.down.sql",
			},
			want: []string{"read rollback script 0001_first.down.sql: input/output error"},
		},
		{
			name: "every problem at once",
			set: fstest.MapFS{
				"migrations/0001_first.up.sql":  file("select 1"),
				"migrations/0002_a.up.sql":      file("select 2"),
				"migrations/0002_b.up.sql":      file("select 2"),
				"migrations/0003_forgot_up.sql": file("select 3"),
			},
			want: []string{
				"0003_forgot_up.sql is not named",
				"migrations 0002_a.up.sql and 0002_b.up.sql share version 2",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Load(tc.set, "migrations")
			if err == nil {
				t.Fatalf("Load accepted the set and returned %+v", got)
			}
			if got != nil {
				t.Errorf("Load refused the set but returned %+v; want no migration", got)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Load error = %q, want it to contain %q", err, want)
				}
			}
		})
	}
}

// A collision must not send a numbered set to a timestamp its guard refuses. A recorded closing
// file still requires timestamps before the first timestamp exists, even when that file collides.
func TestLoadCollisionRemedyMatchesTheSet(t *testing.T) {
	t.Parallel()
	cutover := fstest.MapFS{}
	for version := 1; version < 161; version++ {
		cutover[fmt.Sprintf("migrations/%04d_numbered.up.sql", version)] = file("select 1")
	}
	cutover["migrations/0161_delivery_run_warnings.up.sql"] = file("select 1")
	cutover["migrations/0161_z_collision.up.sql"] = file("select 2")
	for _, tc := range []struct {
		name string
		set  fstest.MapFS
		want string
	}{
		{
			name: "broker numbered throughout",
			set: fstest.MapFS{
				"migrations/0001_first.up.sql":   file("select 1"),
				"migrations/0001_first.down.sql": file("select -1"),
				"migrations/0002_a.up.sql":       file("select 2"),
				"migrations/0002_b.up.sql":       file("select 2"),
				"migrations/0003_later.up.sql":   file("select 3"),
			},
			want: "the next number in this set, starting at 4, so the versions stay numbered 1 to N with no gap (pgmigratetest.CheckNumberedOneToN)",
		},
		{
			name: "Dispatch numbers then timestamps",
			set: fstest.MapFS{
				"migrations/0001_first.up.sql":                 file("select 1"),
				"migrations/0161_delivery_run_warnings.up.sql": file("select 161"),
				"migrations/20261104120000_a.up.sql":           file("select 2"),
				"migrations/20261104120000_b.up.sql":           file("select 2"),
			},
			want: "the UTC moment it was created, 14 digits YYYYMMDDHHMMSS (date -u +%Y%m%d%H%M%S)",
		},
		{
			name: "Dispatch closing file collides before its first timestamp",
			set:  cutover,
			want: "the UTC moment it was created, 14 digits YYYYMMDDHHMMSS (date -u +%Y%m%d%H%M%S)",
		},
		{
			name: "timestamp set without a recorded closing file",
			set: fstest.MapFS{
				"migrations/0001_first.up.sql":       file("select 1"),
				"migrations/20261104120000_a.up.sql": file("select 2"),
				"migrations/20261104120000_b.up.sql": file("select 2"),
			},
			want: "the UTC moment it was created, 14 digits YYYYMMDDHHMMSS (date -u +%Y%m%d%H%M%S)",
		},
		{
			name: "a gap leaves the naming rule uncertain",
			set: fstest.MapFS{
				"migrations/0001_first.up.sql": file("select 1"),
				"migrations/0003_a.up.sql":     file("select 3"),
				"migrations/0003_b.up.sql":     file("select 3"),
			},
			want: "a version under this set's naming guard: pgmigratetest.CheckNumberedOneToN requires the next free number on main, keeping 1 to N with no gap; migrationid.Check requires the UTC moment it was created, 14 digits YYYYMMDDHHMMSS (date -u +%Y%m%d%H%M%S)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Load(tc.set, "migrations")
			if err == nil {
				t.Fatalf("Load accepted the collision and returned %+v", got)
			}
			if got != nil {
				t.Errorf("Load refused the set but returned %+v; want no migration", got)
			}
			_, remedy, found := strings.Cut(err.Error(), "and give each of the rest ")
			if !found || remedy != tc.want {
				t.Errorf("Load error = %q, want the remedy %q", err, tc.want)
			}
		})
	}
}

// Each rollback script is read onto its forward migration, its text and its file name, and is
// never a migration of its own; a migration without one carries none; and a script with no
// forward migration of its stem is still refused. The store's down-file test applies each script
// Load gives, and is held to the directory's *.down.sql files, so a script Load did not give
// fails that test rather than going untested.
func TestLoadGivesEachDownFileWithItsForwardMigration(t *testing.T) {
	t.Parallel()
	set := fstest.MapFS{
		"migrations/0001_first.up.sql":   file("create table a (id integer)"),
		"migrations/0001_first.down.sql": file("drop table a"),
		"migrations/0002_second.up.sql":  file("create table b (id integer)"),
		"migrations/0003_third.down.sql": file("drop table c"),
		"migrations/0003_third.up.sql":   file("create table c (id integer)"),
	}
	migrations, err := Load(set, "migrations")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	var names []string
	for _, migration := range migrations {
		names = append(names, migration.Name)
	}
	if want := []string{"0001_first.up.sql", "0002_second.up.sql", "0003_third.up.sql"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("Load returned the migrations %q, want %q: a rollback script is no migration of its own", names, want)
	}
	for _, row := range []struct {
		at             int
		down, downName string
	}{
		{0, "drop table a", "0001_first.down.sql"},
		{1, "", ""},
		// Listed before its forward migration, as a directory can list them.
		{2, "drop table c", "0003_third.down.sql"},
	} {
		migration := migrations[row.at]
		if migration.Down != row.down || migration.DownName != row.downName {
			t.Errorf("%s carries the rollback script %q (%q), want %q (%q)", migration.Name, migration.DownName, migration.Down, row.downName, row.down)
		}
	}

	set["migrations/0004_orphan.down.sql"] = file("drop table d")
	got, err := Load(set, "migrations")
	if want := "rollback script 0004_orphan.down.sql has no forward migration 0004_orphan.up.sql"; err == nil || !strings.Contains(err.Error(), want) || got != nil {
		t.Errorf("Load of a set with a rollback script and no forward migration of its stem = %+v, %v; want no migration and an error containing %q", got, err, want)
	}
}

// Removed census companions are refused even when a matching forward migration exists.
func TestLoadRefusesRemovedCensusFiles(t *testing.T) {
	t.Parallel()
	for _, load := range []struct {
		name string
		run  func(fs.FS, string) ([]Migration, error)
	}{{"Load", Load}, {"LoadBuilt", LoadBuilt}} {
		t.Run(load.name, func(t *testing.T) {
			set := fstest.MapFS{
				"migrations/0001_first.up.sql":     file("select 1"),
				"migrations/0001_first.census.sql": file("select 0"),
			}
			got, err := load.run(set, "migrations")
			if got != nil || err == nil || !strings.Contains(err.Error(), "0001_first.census.sql") ||
				!strings.Contains(err.Error(), "pre-deploy migration census was removed") {
				t.Fatalf("%s = %v, %v; want no migrations and a removed-census error naming the file", load.name, got, err)
			}
		})
	}
}

// A migration declares the statement bound its statements need on a line of its own before its
// first statement, as a Go duration (Migration.StatementTimeout), and Load and LoadBuilt read it:
// after the header's other comments, after a non-transactional drop's marker (a build that
// declares one is refused: TestABuildThatDeclaresAStatementBoundIsRefused), and on a line that
// ends in a carriage return. A file that declares none, and one whose declaration stands after its first
// statement, declare nothing: Postgres has read a statement by then. A value that is not a
// positive Go duration Postgres takes whole as a statement_timeout, a comment that reads as a
// declaration but is not written as one, and a second declaration refuse the whole set, naming
// the file and the line: the runner would otherwise run the migration under a bound its author
// did not write, or under none (500us would be 0, which turns the bound off).
func TestAStatementTimeoutDeclarationIsReadAndAMalformedOneIsRefused(t *testing.T) {
	t.Parallel()
	const drop = "drop index concurrently if exists things_kind"
	for name, row := range map[string]struct {
		sql  string
		want time.Duration
	}{
		"two seconds":               {"-- pgmigrate:statement-timeout 2s\nselect pg_sleep(1)", 2 * time.Second},
		"five minutes":              {"-- pgmigrate:statement-timeout 5m\nselect 1", 5 * time.Minute},
		"after the header":          {"-- 0001_slow.up.sql\n--\n-- Why it is slow.\n-- pgmigrate:statement-timeout 1m30s\r\nselect 1", 90 * time.Second},
		"a drop after the marker":   {nonTransactionalMarker + "\n-- pgmigrate:statement-timeout 20m\n" + drop, 20 * time.Minute},
		"none":                      {"-- a header\nselect 1", 0},
		"after the first statement": {"select 1;\n-- pgmigrate:statement-timeout 2s\nselect 2", 0},
		"inside a literal":          {"select '\n-- pgmigrate:statement-timeout 2s\n'", 0},
	} {
		t.Run(name, func(t *testing.T) {
			set := fstest.MapFS{"migrations/0001_slow.up.sql": file(row.sql)}
			for load, read := range map[string]func(fs.FS, string) ([]Migration, error){"Load": Load, "LoadBuilt": LoadBuilt} {
				migrations, err := read(set, "migrations")
				if err != nil {
					t.Fatalf("%s: %v", load, err)
				}
				if got := migrations[0].StatementTimeout; got != row.want {
					t.Errorf("%s read the statement timeout %v, want %v", load, got, row.want)
				}
			}
		})
	}
	for name, row := range map[string]struct {
		sql  string
		want string
	}{
		"zero":                     {"-- pgmigrate:statement-timeout 0\nselect 1", `migration 0001_slow.up.sql line 1 declares the statement timeout "0"`},
		"negative":                 {"-- pgmigrate:statement-timeout -1s\nselect 1", `migration 0001_slow.up.sql line 1 declares the statement timeout "-1s"`},
		"not a duration":           {"-- header\n-- pgmigrate:statement-timeout soon\nselect 1", `migration 0001_slow.up.sql line 2 declares the statement timeout "soon"`},
		"under a millisecond":      {"-- pgmigrate:statement-timeout 500us\nselect 1", `migration 0001_slow.up.sql line 1 declares the statement timeout "500us"`},
		"past what Postgres takes": {"-- pgmigrate:statement-timeout 2147483648ms\nselect 1", `migration 0001_slow.up.sql line 1 declares the statement timeout "2147483648ms"`},
		"no value":                 {"-- pgmigrate:statement-timeout\nselect 1", `migration 0001_slow.up.sql line 1: "-- pgmigrate:statement-timeout" is not a statement timeout declaration`},
		"not alone on its line":    {"/* x */ -- pgmigrate:statement-timeout 2s\nselect 1", `migration 0001_slow.up.sql line 1: "-- pgmigrate:statement-timeout 2s" is not a statement timeout declaration`},
		"misspelt":                 {"--pgmigrate:Statement-Timeout 2s\nselect 1", `migration 0001_slow.up.sql line 1: "--pgmigrate:Statement-Timeout 2s" is not a statement timeout declaration`},
		"declared twice":           {"-- pgmigrate:statement-timeout 2s\n-- pgmigrate:statement-timeout 3s\nselect 1", "migration 0001_slow.up.sql declares its statement timeout on line 1 and again on line 2"},
	} {
		t.Run(name, func(t *testing.T) {
			set := fstest.MapFS{"migrations/0001_slow.up.sql": file(row.sql)}
			for load, read := range map[string]func(fs.FS, string) ([]Migration, error){"Load": Load, "LoadBuilt": LoadBuilt} {
				migrations, err := read(set, "migrations")
				if err == nil {
					t.Fatalf("%s accepted the set and returned %+v", load, migrations)
				}
				if migrations != nil {
					t.Errorf("%s refused the set but returned %+v; want no migration", load, migrations)
				}
				if !strings.Contains(err.Error(), row.want) {
					t.Errorf("%s error = %q, want it to contain %q", load, err, row.want)
				}
			}
		})
	}
}

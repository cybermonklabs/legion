//go:build testhooks

package store

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	lockFormList      = "lock_form_migrations.txt"
	lockFormDirectory = "lock_form_migrations.d"
	lockFormAtOnce    = "nowait"
)

func lockFormMigrations(testdata fs.FS, migrations []pgmigrate.Migration) (names, atOnce, faults []string, err error) {
	list, err := fs.ReadFile(testdata, lockFormList)
	if err != nil {
		return nil, nil, nil, err
	}
	files, err := fs.ReadDir(testdata, lockFormDirectory)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil, err
	}
	shipped := map[string]bool{}
	for _, migration := range migrations {
		shipped[migration.Name] = true
	}
	names = readBusyTables(string(list))
	for _, name := range names {
		if !shipped[name] {
			faults = append(faults, fmt.Sprintf("testdata/%s names %s, which is no migration", lockFormList, name))
		}
	}
	for line := range strings.Lines(string(list)) {
		if fields := strings.Fields(line); len(fields) == 2 && fields[1] == lockFormAtOnce {
			atOnce = append(atOnce, fields[0])
		}
	}
	for _, entry := range files {
		name := entry.Name()
		file := path.Join(lockFormDirectory, name)
		if !shipped[name] {
			faults = append(faults, fmt.Sprintf("testdata/%s is named like no migration", file))
		}
		if slices.Contains(names, name) {
			faults = append(faults, fmt.Sprintf("testdata/%s names %s, and testdata/%s does too: keep the file alone", lockFormList, name, file))
			continue
		}
		names = append(names, name)
		text, err := fs.ReadFile(testdata, file)
		if err != nil {
			return nil, nil, nil, err
		}
		switch mark := readBusyTables(string(text)); {
		case slices.Equal(mark, []string{lockFormAtOnce}):
			atOnce = append(atOnce, name)
		case len(mark) != 0:
			faults = append(faults, fmt.Sprintf("testdata/%s holds %q: leave it empty, or write the mark %s alone", file, mark, lockFormAtOnce))
		}
	}
	return names, atOnce, faults, nil
}

func TestALockFormMigrationIsListedInOnePlace(t *testing.T) {
	t.Parallel()
	migrations := []pgmigrate.Migration{{Name: "1_first.up.sql"}, {Name: "2_second.up.sql"}, {Name: "3_third.up.sql"}}
	for _, test := range []struct {
		name, list    string
		files         []string
		names, faults []string
	}{
		{"the list alone", "# why\n1_first.up.sql\n", nil, []string{"1_first.up.sql"}, nil},
		{"the list and the directory", "1_first.up.sql\n", []string{"3_third.up.sql", "2_second.up.sql"}, []string{"1_first.up.sql", "2_second.up.sql", "3_third.up.sql"}, nil},
		{
			"a migration in both", "1_first.up.sql\n", []string{"1_first.up.sql"},
			[]string{"1_first.up.sql"},
			[]string{"testdata/lock_form_migrations.txt names 1_first.up.sql, and testdata/lock_form_migrations.d/1_first.up.sql does too: keep the file alone"},
		},
		{
			"a line that names no migration", "4_fourth.up.sql\n", nil,
			[]string{"4_fourth.up.sql"},
			[]string{"testdata/lock_form_migrations.txt names 4_fourth.up.sql, which is no migration"},
		},
		{
			"a file that names no migration", "1_first.up.sql\n", []string{"2_second"},
			[]string{"1_first.up.sql", "2_second"},
			[]string{"testdata/lock_form_migrations.d/2_second is named like no migration"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			testdata := fstest.MapFS{lockFormList: {Data: []byte(test.list)}}
			for _, file := range test.files {
				testdata[path.Join(lockFormDirectory, file)] = &fstest.MapFile{}
			}
			names, _, faults, err := lockFormMigrations(testdata, migrations)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(names, test.names) || !slices.Equal(faults, test.faults) {
				t.Errorf("lockFormMigrations = %q with the faults %q, want %q with %q", names, faults, test.names, test.faults)
			}
		})
	}
	if names, _, _, err := lockFormMigrations(fstest.MapFS{lockFormList: {}, lockFormDirectory: {}}, migrations); err == nil {
		t.Errorf("lockFormMigrations = %q where the directory is a file, want an error", names)
	}
}

func TestALockFormMigrationAsksAtOnceByItsMarkInTheListOrInItsFile(t *testing.T) {
	t.Parallel()
	migrations := []pgmigrate.Migration{{Name: "1_first.up.sql"}, {Name: "2_second.up.sql"}, {Name: "3_third.up.sql"}, {Name: "4_fourth.up.sql"}}
	testdata := fstest.MapFS{
		lockFormList: {Data: []byte("# The mark nowait\n1_first.up.sql nowait\n2_second.up.sql\n")},
		path.Join(lockFormDirectory, "3_third.up.sql"):  {Data: []byte("# its table is often free\nnowait\n")},
		path.Join(lockFormDirectory, "4_fourth.up.sql"): {},
	}
	names, atOnce, faults, err := lockFormMigrations(testdata, migrations)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"1_first.up.sql", "2_second.up.sql", "3_third.up.sql", "4_fourth.up.sql"}; !slices.Equal(names, want) || len(faults) != 0 {
		t.Errorf("lockFormMigrations = %q with the faults %q, want %q with none", names, faults, want)
	}
	if want := []string{"1_first.up.sql", "3_third.up.sql"}; !slices.Equal(atOnce, want) {
		t.Errorf("%q ask at once, want %q", atOnce, want)
	}
	testdata[path.Join(lockFormDirectory, "4_fourth.up.sql")] = &fstest.MapFile{Data: []byte("no wait\n")}
	if _, atOnce, faults, err := lockFormMigrations(testdata, migrations); err != nil || len(faults) != 1 || len(atOnce) != 2 {
		t.Errorf("with another word in the file: %q ask at once, the faults are %q and the error is %v, want two and one fault", atOnce, faults, err)
	}
}

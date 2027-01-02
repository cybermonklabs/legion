//go:build testhooks

package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	lockFormList      = "lock_form_migrations.txt"
	lockFormDirectory = "lock_form_migrations.d"
)

func readLockFormMigrations(t *testing.T) []string {
	t.Helper()
	names, faults, err := lockFormMigrations(os.DirFS("testdata"), shippedMigrations(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, fault := range faults {
		t.Error(fault)
	}
	return names
}

func lockFormMigrations(testdata fs.FS, migrations []pgmigrate.Migration) (names, faults []string, err error) {
	list, err := fs.ReadFile(testdata, lockFormList)
	if err != nil {
		return nil, nil, err
	}
	files, err := fs.ReadDir(testdata, lockFormDirectory)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, err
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
	}
	return names, faults, nil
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
			names, faults, err := lockFormMigrations(testdata, migrations)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(names, test.names) || !slices.Equal(faults, test.faults) {
				t.Errorf("lockFormMigrations = %q with the faults %q, want %q with %q", names, faults, test.names, test.faults)
			}
		})
	}
	if names, _, err := lockFormMigrations(fstest.MapFS{lockFormList: {}, lockFormDirectory: {}}, migrations); err == nil {
		t.Errorf("lockFormMigrations = %q where the directory is a file, want an error", names)
	}
}

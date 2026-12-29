package storetest

import (
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var VersionFormMigrations = []int{20261222010748, 20261222010749, 20261222010750, 20261224144057}

const beforeVersionFormKey = "this tree's runner without the version form's migrations (storetest.OpenBeforeVersionForm)"

func OpenBeforeVersionForm(t testing.TB) *store.Store {
	t.Helper()
	return OpenFrom(t, beforeVersionFormKey, func(databaseURL string) error {
		set, err := beforeVersionFormSet(func(string) bool { return true })
		if err != nil {
			return err
		}
		return migrateWith(databaseURL, set)
	})
}

// OpenWithoutVersionForm is OpenBeforeVersionForm with this tree's later migrations too, but for
// those that grant the read role its columns, which name the version form's: a reader of the later
// tables runs there on a document version with no form.
func OpenWithoutVersionForm(t testing.TB) *store.Store {
	t.Helper()
	return OpenFrom(t, "every migration of this tree but the version form's (storetest.OpenWithoutVersionForm)", func(databaseURL string) error {
		set, err := beforeVersionFormSet(func(name string) bool { return strings.Contains(name, "_dispatch_reader_") })
		if err != nil {
			return err
		}
		return migrateWith(databaseURL, set)
	})
}

// beforeVersionFormSet is the embedded migrations but for the version form's and, from
// readRoleColumnsVersion on, those that leaveOut names.
func beforeVersionFormSet(leaveOut func(name string) bool) (fs.FS, error) {
	embedded := store.Migrations()
	entries, err := fs.ReadDir(embedded, "migrations")
	if err != nil {
		return nil, fmt.Errorf("list the embedded migrations: %w", err)
	}
	set := fstest.MapFS{}
	leftOut, readRoleLeftOut := map[int]bool{}, false
	for _, entry := range entries {
		name := entry.Name()
		digits, _, _ := strings.Cut(name, "_")
		version, err := strconv.Atoi(digits)
		if err != nil {
			return nil, fmt.Errorf("read the version of the embedded migration %s: %w", name, err)
		}
		if slices.Contains(VersionFormMigrations, version) {
			leftOut[version] = true
			continue
		}
		if digits >= readRoleColumnsVersion && leaveOut(name) {
			readRoleLeftOut = readRoleLeftOut || digits == readRoleColumnsVersion
			continue
		}
		data, err := fs.ReadFile(embedded, "migrations/"+name)
		if err != nil {
			return nil, fmt.Errorf("read the embedded migration %s: %w", name, err)
		}
		set["migrations/"+name] = &fstest.MapFile{Data: data}
	}
	for _, version := range VersionFormMigrations {
		if !leftOut[version] {
			return nil, fmt.Errorf("the embedded migrations hold no file of %d to leave out", version)
		}
	}
	if !readRoleLeftOut {
		return nil, fmt.Errorf("the embedded migrations hold no file of %s to leave out", readRoleColumnsVersion)
	}
	return set, nil
}

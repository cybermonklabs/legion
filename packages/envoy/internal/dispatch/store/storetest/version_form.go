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

var VersionFormMigrations = []int{20261222010748, 20261222010749, 20261222010750}

const beforeVersionFormKey = "this tree's runner without the version form's migrations (storetest.OpenBeforeVersionForm)"

func OpenBeforeVersionForm(t testing.TB) *store.Store {
	t.Helper()
	return OpenFrom(t, beforeVersionFormKey, func(databaseURL string) error {
		set, err := beforeVersionFormSet()
		if err != nil {
			return err
		}
		return migrateWith(databaseURL, set)
	})
}

func beforeVersionFormSet() (fs.FS, error) {
	embedded := store.Migrations()
	entries, err := fs.ReadDir(embedded, "migrations")
	if err != nil {
		return nil, fmt.Errorf("list the embedded migrations: %w", err)
	}
	set := fstest.MapFS{}
	leftOut, readRoleLeftOut, later := map[int]bool{}, false, map[string]bool{}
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
		if digits == readRoleColumnsVersion {
			readRoleLeftOut = true
			continue
		}
		if slices.Contains(pendingWithReadRoleColumns, digits) {
			later[digits] = true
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
	if err := leftOutWithReadRoleColumns(later); err != nil {
		return nil, err
	}
	return set, nil
}

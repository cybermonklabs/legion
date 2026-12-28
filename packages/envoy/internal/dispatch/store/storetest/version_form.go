package storetest

import (
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var VersionFormMigrations = []int{20261222010748, 20261222010749, 20261222010750, 20261224144057}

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
		if digits >= readRoleColumnsVersion {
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

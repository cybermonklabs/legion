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
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

var VersionFormMigrations = []int{20261222010748, 20261222010749, 20261222010750, 20261222142144, 20261224144057}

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
	migrations, err := store.EmbeddedMigrations()
	if err != nil {
		return nil, fmt.Errorf("read the embedded migrations: %w", err)
	}
	coversForm := map[int]bool{}
	for _, migration := range migrations {
		coversForm[migration.Version] = migration.Baseline != nil && slices.ContainsFunc(migration.Baseline.Covers, func(covered pgmigrate.Covered) bool {
			return slices.Contains(VersionFormMigrations, covered.Version)
		})
	}
	leftOut, readRoleLeftOut, forward := map[string]bool{}, false, 0
	for _, entry := range entries {
		name := entry.Name()
		digits, _, _ := strings.Cut(name, "_")
		version, err := strconv.Atoi(digits)
		if err != nil {
			return nil, fmt.Errorf("read the version of the embedded migration %s: %w", name, err)
		}
		if slices.Contains(VersionFormMigrations, version) {
			leftOut[name] = true
			if strings.HasSuffix(name, ".up.sql") {
				forward++
			}
		}
		if coversForm[version] {
			leftOut[name] = true
		}
		if digits >= readRoleColumnsVersion {
			leftOut[name] = true
			readRoleLeftOut = readRoleLeftOut || digits == readRoleColumnsVersion
		}
	}
	if forward != len(VersionFormMigrations) {
		return nil, fmt.Errorf("the embedded migrations hold %d of the %d forward files of %v to leave out", forward, len(VersionFormMigrations), VersionFormMigrations)
	}
	set := fstest.MapFS{}
	for _, entry := range entries {
		name := entry.Name()
		if leftOut[name] {
			continue
		}
		data, err := fs.ReadFile(embedded, "migrations/"+name)
		if err != nil {
			return nil, fmt.Errorf("read the embedded migration %s: %w", name, err)
		}
		set["migrations/"+name] = &fstest.MapFile{Data: data}
	}
	if !readRoleLeftOut {
		return nil, fmt.Errorf("the embedded migrations hold no file of %s to leave out", readRoleColumnsVersion)
	}
	return set, nil
}

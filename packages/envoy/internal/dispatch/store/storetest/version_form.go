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
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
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
	leftOut, readRoleLeftOut := map[string]bool{}, false
	var covers []string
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
				covers = append(covers, "-- pgmigrate:covers "+name+" ")
			}
		}
		if digits >= readRoleColumnsVersion {
			leftOut[name] = true
			readRoleLeftOut = readRoleLeftOut || digits == readRoleColumnsVersion
		}
	}
	if len(covers) != len(VersionFormMigrations) {
		return nil, fmt.Errorf("the embedded migrations hold %d of the %d forward files of %v to leave out", len(covers), len(VersionFormMigrations), VersionFormMigrations)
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
		if pgmigrate.IsBaselineText(string(data)) && coversOne(string(data), covers) {
			continue
		}
		set["migrations/"+name] = &fstest.MapFile{Data: data}
	}
	if !readRoleLeftOut {
		return nil, fmt.Errorf("the embedded migrations hold no file of %s to leave out", readRoleColumnsVersion)
	}
	return set, nil
}

func coversOne(sql string, covers []string) bool {
	for line := range strings.Lines(sql) {
		line = strings.TrimRight(line, "\r\n")
		if !strings.HasPrefix(line, "-- pgmigrate:") {
			return false
		}
		if slices.ContainsFunc(covers, func(prefix string) bool { return strings.HasPrefix(line, prefix) }) {
			return true
		}
	}
	return false
}

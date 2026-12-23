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

// VersionFormMigrations are the versions omitted by OpenBeforeVersionForm: the two form
// tables, the document version text functions, and the row security policies on
// artifact_version_forms. The process registry's form table has no policies.
var VersionFormMigrations = []int{20261222010748, 20261222010749, 20261222010750, 20261222210329}

// beforeVersionFormKey is the key of the template OpenBeforeVersionForm clones.
const beforeVersionFormKey = "this tree's runner without the version form's migrations (storetest.OpenBeforeVersionForm)"

// OpenBeforeVersionForm returns a store on a new database with every embedded migration
// except VersionFormMigrations. This includes later migrations that do not depend on the
// missing form tables. The census and dispatch-seed --no-migrate use this schema to test
// reading and filling a database before the version form is installed. Each call clones a
// template made once (OpenFrom), with autovacuum off for embeddings as in Open (migrateWith).
// It skips t when DISPATCH_TEST_DATABASE_URL is unset.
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

// beforeVersionFormSet copies the embedded migration set except for VersionFormMigrations.
// It requires a forward migration for each omitted version.
func beforeVersionFormSet() (fs.FS, error) {
	embedded := store.Migrations()
	entries, err := fs.ReadDir(embedded, "migrations")
	if err != nil {
		return nil, fmt.Errorf("list the embedded migrations: %w", err)
	}
	set := fstest.MapFS{}
	leftOut := map[int]bool{}
	for _, entry := range entries {
		name := entry.Name()
		digits, _, _ := strings.Cut(name, "_")
		version, err := strconv.Atoi(digits)
		if err != nil {
			return nil, fmt.Errorf("read the version of the embedded migration %s: %w", name, err)
		}
		if slices.Contains(VersionFormMigrations, version) {
			if !entry.IsDir() && strings.HasSuffix(name, ".up.sql") {
				leftOut[version] = true
			}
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
			return nil, fmt.Errorf("the embedded migrations hold no forward file of %d to leave out", version)
		}
	}
	return set, nil
}

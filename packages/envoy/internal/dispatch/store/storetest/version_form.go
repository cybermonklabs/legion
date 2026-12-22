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

// VersionFormMigrations are the versions of the migrations that make or replace the SQL of a
// document version's form: 20261222010748_artifact_versions_text_form,
// 20261222010749_artifact_version_text_functions, 20261222010750_server_processes_version_forms,
// and 20261222142144_artifact_version_text_runs, which replaces artifact_version_text with create
// or replace function and so would create it on a database without the others.
var VersionFormMigrations = []int{20261222010748, 20261222010749, 20261222010750, 20261222142144}

// beforeVersionFormKey is the key of the template OpenBeforeVersionForm clones.
const beforeVersionFormKey = "this tree's runner without the version form's migrations (storetest.OpenBeforeVersionForm)"

// OpenBeforeVersionForm returns a store on a new database carrying every embedded migration but
// those of the version form (VersionFormMigrations): the schema of the release before the
// version form, with every migration of main, those numbered after the version form's among them,
// and without the version form. A tool that reads or fills a database before this release's
// migrations run meets it (`envoy-dispatch census`, `dispatch-seed --no-migrate`). Each call
// clones a template made once (OpenFrom), with autovacuum off for embeddings as in Open
// (migrateWith). It skips t when DISPATCH_TEST_DATABASE_URL is unset.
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

// beforeVersionFormSet is the migration set of OpenBeforeVersionForm's template, laid out as the
// embedded one (store.Migrations): every embedded file but those of VersionFormMigrations. It
// refuses an embedded set that holds no file of one of them, since a set made from it would not be
// the schema before the version form.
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
			leftOut[version] = true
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
	return set, nil
}

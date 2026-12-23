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

// VersionFormMigrations are the versions of the three migrations that give a document version its
// form: 20261222010748_artifact_versions_text_form, 20261222010749_artifact_version_text_functions
// and 20261222010750_server_processes_version_forms.
var VersionFormMigrations = []int{20261222010748, 20261222010749, 20261222010750}

// beforeVersionFormKey is the key of the template OpenBeforeVersionForm clones.
const beforeVersionFormKey = "this tree's runner without the version form's migrations (storetest.OpenBeforeVersionForm)"

// OpenBeforeVersionForm returns a store on a new database carrying every embedded migration but
// the three of the version form (VersionFormMigrations) and each baseline that covers one of them,
// whose other files it applies one by one: the schema of the release before the version form,
// with every migration of main, those numbered after the version form's among them, and without
// the version form. A tool that reads or fills a database before this release's migrations run
// meets it (`envoy-dispatch census`, `dispatch-seed --no-migrate`). Each call clones a template
// made once (OpenFrom), with autovacuum off for embeddings as in Open (migrateWith). It skips t
// when DISPATCH_TEST_DATABASE_URL is unset.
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
// embedded one (store.Migrations): every embedded file but those of VersionFormMigrations and each
// baseline that covers one of them, which refuses a set without a file it covers. It refuses an
// embedded set that holds no file of one of them, since a set made from it would not be the
// schema before the version form. It reads only the leading directive lines of each baseline,
// since migrateWith loads and checks the set it returns.
func beforeVersionFormSet() (fs.FS, error) {
	embedded := store.Migrations()
	entries, err := fs.ReadDir(embedded, "migrations")
	if err != nil {
		return nil, fmt.Errorf("list the embedded migrations: %w", err)
	}
	leftOut := map[string]bool{}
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
	return set, nil
}

// coversOne says whether one of the leading `-- pgmigrate:` lines of the baseline text sql starts
// with one of covers.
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

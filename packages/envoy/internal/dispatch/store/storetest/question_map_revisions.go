package storetest

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// questionMapRevisionsVersion is the migration that keeps the question map's revisions, and
// questionMapRevisionTriggersLast the last of the nine right above it that create its triggers,
// one table each (20261203165019 to 20261203165027): the pending history leaves out every version
// from the one to the other.
const (
	questionMapRevisionsVersion     = "20261203165018"
	questionMapRevisionTriggersLast = "20261203165027"
	questionMapRevisionsPendingKey  = "this tree's runner without " + questionMapRevisionsVersion + " to " + questionMapRevisionTriggersLast + " (storetest.OpenAtQuestionMapRevisionsPending)"
)

// OpenAtQuestionMapRevisionsPending returns a store carrying every embedded migration except
// 20261203165018, the nine migrations above it that create its triggers, 20261203165019 to
// 20261203165027, and versions at or after readRoleColumnsVersion. Later column grants must run
// after that version replaces the former grants. Each call clones a template
// made once (OpenFrom), with autovacuum off for embeddings and search_items as in Open
// (migrateWith). A later Migrate applies the pending versions as the next release's boot does. It
// skips t when DISPATCH_TEST_DATABASE_URL is unset.
func OpenAtQuestionMapRevisionsPending(t testing.TB) *store.Store {
	t.Helper()
	return OpenFrom(t, questionMapRevisionsPendingKey, func(databaseURL string) error {
		set, err := questionMapRevisionsPendingSet()
		if err != nil {
			return err
		}
		return migrateWith(databaseURL, set)
	})
}

func questionMapRevisionsPendingSet() (fs.FS, error) {
	embedded := store.Migrations()
	entries, err := fs.ReadDir(embedded, "migrations")
	if err != nil {
		return nil, fmt.Errorf("list the embedded migrations: %w", err)
	}
	var covers []string
	for _, entry := range entries {
		name := entry.Name()
		version, _, _ := strings.Cut(name, "_")
		if version >= questionMapRevisionsVersion && version <= questionMapRevisionTriggersLast && strings.HasSuffix(name, ".up.sql") {
			covers = append(covers, "-- pgmigrate:covers "+name+" ")
		}
	}
	set := fstest.MapFS{}
	leftOut := map[string]bool{}
	for _, entry := range entries {
		name := entry.Name()
		version, _, _ := strings.Cut(name, "_")
		if version >= questionMapRevisionsVersion && version <= questionMapRevisionTriggersLast || version >= readRoleColumnsVersion {
			leftOut[version] = true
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
	if !leftOut[questionMapRevisionsVersion] || !leftOut[questionMapRevisionTriggersLast] || !leftOut[readRoleColumnsVersion] {
		return nil, fmt.Errorf("the embedded migrations hold no file of %s, of %s or of %s to leave out", questionMapRevisionsVersion, questionMapRevisionTriggersLast, readRoleColumnsVersion)
	}
	return set, nil
}

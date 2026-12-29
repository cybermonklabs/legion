package storetest

import (
	_ "embed"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	questionMapRevisionsVersion      = "20261203165018"
	questionMapRevisionTriggersLast  = "20261203165027"
	questionMapRevisionsFile         = questionMapRevisionsVersion + "_question_map_revisions.up.sql"
	questionMapRevisionsPendingKey   = "this tree's runner without " + questionMapRevisionsVersion + " to " + questionMapRevisionTriggersLast + " (storetest.OpenAtQuestionMapRevisionsPending)"
	questionMapRevisionsFirstTextKey = "this tree's runner with e46dcf5c's text through " + questionMapRevisionsVersion + " (storetest.OpenAtQuestionMapRevisionsFirstText)"
)

//go:embed testdata/20261203165018_question_map_revisions.e46dcf5c.up.sql
var questionMapRevisionsFirstText []byte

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
		set, err := questionMapRevisionsSet(false)
		if err != nil {
			return err
		}
		return migrateWith(databaseURL, set)
	})
}

// OpenAtQuestionMapRevisionsFirstText returns a store carrying the embedded migrations through
// 20261203165018, with that version's first text as main shipped it at e46dcf5c, which created the
// nine tables' triggers itself, and none of the nine trigger migrations above it. Each call clones
// a template made once (OpenFrom), with autovacuum off for embeddings and search_items as in Open
// (migrateWith). A later Migrate judges its recorded identity and applies later versions as the
// next release's boot does. It skips t when DISPATCH_TEST_DATABASE_URL is unset.
func OpenAtQuestionMapRevisionsFirstText(t testing.TB) *store.Store {
	t.Helper()
	return OpenFrom(t, questionMapRevisionsFirstTextKey, func(databaseURL string) error {
		set, err := questionMapRevisionsSet(true)
		if err != nil {
			return err
		}
		return migrateWith(databaseURL, set)
	})
}

func questionMapRevisionsSet(firstText bool) (fs.FS, error) {
	embedded := store.Migrations()
	if firstText {
		embedded = pgmigrate.WithoutBaselines(embedded, "migrations")
	}
	entries, err := fs.ReadDir(embedded, "migrations")
	if err != nil {
		return nil, fmt.Errorf("list the embedded migrations: %w", err)
	}
	set := fstest.MapFS{}
	leftOut := map[string]bool{}
	var covers []string
	if !firstText {
		for _, entry := range entries {
			name := entry.Name()
			version, _, _ := strings.Cut(name, "_")
			if version >= questionMapRevisionsVersion && version <= questionMapRevisionTriggersLast || version >= readRoleColumnsVersion {
				leftOut[version] = true
				if strings.HasSuffix(name, ".up.sql") {
					covers = append(covers, "-- pgmigrate:covers "+name+" ")
				}
			}
		}
	}
	replaced := false
	for _, entry := range entries {
		name := entry.Name()
		version, _, _ := strings.Cut(name, "_")
		if leftOut[version] {
			continue
		}
		if firstText && version > questionMapRevisionsVersion {
			continue
		}
		var data []byte
		if firstText && name == questionMapRevisionsFile {
			data = questionMapRevisionsFirstText
			replaced = true
		} else {
			data, err = fs.ReadFile(embedded, "migrations/"+name)
			if err != nil {
				return nil, fmt.Errorf("read the embedded migration %s: %w", name, err)
			}
		}
		if !firstText && pgmigrate.IsBaselineText(string(data)) && coversOne(string(data), covers) {
			continue
		}
		set["migrations/"+name] = &fstest.MapFile{Data: data}
	}
	if firstText && !replaced {
		return nil, fmt.Errorf("the embedded migrations hold no %s forward file to replace with its first text", questionMapRevisionsVersion)
	}
	if !firstText && (!leftOut[questionMapRevisionsVersion] || !leftOut[questionMapRevisionTriggersLast] || !leftOut[readRoleColumnsVersion]) {
		return nil, fmt.Errorf("the embedded migrations hold no file of %s, of %s or of %s to leave out", questionMapRevisionsVersion, questionMapRevisionTriggersLast, readRoleColumnsVersion)
	}
	return set, nil
}

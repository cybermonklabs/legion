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
	embedded := pgmigrate.WithoutBaselines(store.Migrations(), "migrations")
	entries, err := fs.ReadDir(embedded, "migrations")
	if err != nil {
		return nil, fmt.Errorf("list the embedded migrations: %w", err)
	}
	set := fstest.MapFS{}
	leftOut := map[string]bool{}
	replaced := false
	for _, entry := range entries {
		name := entry.Name()
		version, _, _ := strings.Cut(name, "_")
		if !firstText && version >= questionMapRevisionsVersion && version <= questionMapRevisionTriggersLast {
			leftOut[version] = true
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
		set["migrations/"+name] = &fstest.MapFile{Data: data}
	}
	if firstText && !replaced {
		return nil, fmt.Errorf("the embedded migrations hold no %s forward file to replace with its first text", questionMapRevisionsVersion)
	}
	if !firstText && (!leftOut[questionMapRevisionsVersion] || !leftOut[questionMapRevisionTriggersLast]) {
		return nil, fmt.Errorf("the embedded migrations hold no file of %s or of %s to leave out", questionMapRevisionsVersion, questionMapRevisionTriggersLast)
	}
	return set, nil
}

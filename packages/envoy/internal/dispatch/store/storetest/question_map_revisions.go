package storetest

import (
	_ "embed"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	questionMapRevisionsVersion      = "20261203165018"
	questionMapRevisionsFile         = questionMapRevisionsVersion + "_question_map_revisions.up.sql"
	questionMapRevisionsPendingKey   = "this tree's runner without 20261203165018 (storetest.OpenAtQuestionMapRevisionsPending)"
	questionMapRevisionsFirstTextKey = "this tree's runner with e46dcf5c's text through 20261203165018 (storetest.OpenAtQuestionMapRevisionsFirstText)"
)

// questionMapRevisionsFirstText is the exact forward migration main shipped at e46dcf5c. The
// runner accepts its recorded row only while the embedded migration names these bytes' checksum
// in its replaces line, so a test's later Migrate checks that identity as well as the schema.
//
//go:embed testdata/20261203165018_question_map_revisions.e46dcf5c.up.sql
var questionMapRevisionsFirstText []byte

// OpenAtQuestionMapRevisionsPending returns a store carrying every embedded migration except
// 20261203165018, as a database where that version is pending holds them. Each call clones a
// template made once (OpenFrom), with autovacuum off for embeddings as in Open (migrateWith). A
// later Migrate applies the pending version as the next release's boot does. It skips t when
// DISPATCH_TEST_DATABASE_URL is unset.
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
// 20261203165018, with that version's first text as main shipped it at e46dcf5c. Each call clones
// a template made once (OpenFrom), with autovacuum off for embeddings as in Open (migrateWith).
// A later Migrate judges its recorded identity and applies later versions as the next release's
// boot does. It skips t when DISPATCH_TEST_DATABASE_URL is unset.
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

// questionMapRevisionsSet is the embedded set without the question revision version, or, for
// firstText, the set through that version with its first text. It refuses an embedded set with
// no file of the version to leave out or no forward file to replace.
func questionMapRevisionsSet(firstText bool) (fs.FS, error) {
	embedded := store.Migrations()
	entries, err := fs.ReadDir(embedded, "migrations")
	if err != nil {
		return nil, fmt.Errorf("list the embedded migrations: %w", err)
	}
	set := fstest.MapFS{}
	found := false
	for _, entry := range entries {
		name := entry.Name()
		version, _, _ := strings.Cut(name, "_")
		if version == questionMapRevisionsVersion && !firstText {
			found = true
			continue
		}
		if firstText && version > questionMapRevisionsVersion {
			continue
		}
		var data []byte
		if firstText && name == questionMapRevisionsFile {
			data = questionMapRevisionsFirstText
			found = true
		} else {
			data, err = fs.ReadFile(embedded, "migrations/"+name)
			if err != nil {
				return nil, fmt.Errorf("read the embedded migration %s: %w", name, err)
			}
		}
		set["migrations/"+name] = &fstest.MapFile{Data: data}
	}
	if !found {
		return nil, fmt.Errorf("the embedded migrations hold no %s file to leave out or forward file to replace with its first text", questionMapRevisionsVersion)
	}
	return set, nil
}

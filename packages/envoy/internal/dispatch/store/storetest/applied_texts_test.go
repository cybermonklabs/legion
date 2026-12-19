package storetest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// releasedArtifacts is the checksum of 0009_project_artifacts.up.sql as legion-envoy-v40.30.0 holds
// it, the version's first text, which #7055's comment edit names in its replaces line.
const releasedArtifacts = "d518e82f7a8e38dec26be79b4f7b3785f207cfd2225f6d704ab0f9a104a1ba25"

// A database Open hands a test records, of each embedded migration, the text Dispatch's runner
// records as applied in production (store.EmbeddedMigrations, AppliedChecksum): of a file edited
// after it shipped, an earlier text of the version with its statements, so a test reads the rows a
// served database holds. Of 0009_project_artifacts, which #7055 edited in comments alone, that is
// the released text, not the edited file's own.
func TestOpenRecordsTheTextTheRunnerRecordsInProduction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := Open(t)
	set, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatalf("the embedded set: %v", err)
	}
	applied := map[int]string{}
	rows, err := database.Pool.Query(ctx, "select version, applied_checksum from schema_migrations")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var version int
		var checksum *string
		if err := rows.Scan(&version, &checksum); err != nil {
			t.Fatal(err)
		}
		if checksum != nil {
			applied[version] = *checksum
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if applied[9] != releasedArtifacts {
		t.Errorf("version 9 records the applied text %q, want the released %s, as a served database records it", applied[9], releasedArtifacts)
	}
	differ := 0
	for _, m := range set {
		if applied[m.Version] != m.AppliedChecksum() {
			differ++
			if differ <= 5 {
				t.Errorf("%s records the applied text %q, want %s, the one the runner records in production", m.Name, applied[m.Version], m.AppliedChecksum())
			}
		}
	}
	if differ > 5 {
		t.Errorf("%d versions in all record another text than the runner records in production", differ)
	}
}

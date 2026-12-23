package store

import (
	"context"
	"testing"
)

// releasedArtifacts is the checksum of 0009_project_artifacts.up.sql as legion-envoy-v40.30.0
// holds it, the version's first text, which #7055's comment edit names in its replaces line.
const releasedArtifacts = "d518e82f7a8e38dec26be79b4f7b3785f207cfd2225f6d704ab0f9a104a1ba25"

// A database Migrate creates from empty records, of each version, the text the embedded set says
// (AppliedChecksum): for 0009_project_artifacts, which #7055 edited in comments alone, the released
// text, so legion-envoy-v40.30.0, whose file that text is, boots on it.
func TestAFreshDatabaseRecordsTheEarlierTextOfEachEditedFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	set, err := EmbeddedMigrations()
	if err != nil {
		t.Fatalf("the embedded set: %v", err)
	}
	applied := map[int]string{}
	rows, err := store.Pool.Query(ctx, "select version, applied_checksum from schema_migrations")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var version int
		var checksum string
		if err := rows.Scan(&version, &checksum); err != nil {
			t.Fatal(err)
		}
		applied[version] = checksum
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	earlier := 0
	for _, m := range set {
		if applied[m.Version] != m.AppliedChecksum() {
			t.Errorf("version %d records the applied text %q, want %s", m.Version, applied[m.Version], m.AppliedChecksum())
		}
		if applied[m.Version] != m.Checksum {
			earlier++
		}
	}
	if applied[9] != releasedArtifacts {
		t.Errorf("version 9 records the applied text %q, want the released %s", applied[9], releasedArtifacts)
	}
	if earlier == 0 {
		t.Error("no version records a text other than its file's own")
	}
}

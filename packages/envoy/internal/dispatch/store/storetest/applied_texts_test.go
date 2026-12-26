package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const releasedArtifacts = "d518e82f7a8e38dec26be79b4f7b3785f207cfd2225f6d704ab0f9a104a1ba25"

func TestOpenRecordsTheTextTheRunnerRecordsInProduction(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := Open(t)
	set, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatalf("the embedded set: %v", err)
	}
	recorded := map[int]pgmigrate.Recorded{}
	rows, err := database.Pool.Query(ctx, "select version, name, checksum, applied_checksum from schema_migrations")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var row pgmigrate.Recorded
		if err := rows.Scan(&row.Version, &row.Identity.Name, &row.Identity.Checksum, &row.Applied); err != nil {
			t.Fatal(err)
		}
		recorded[row.Version] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if recorded[9].Applied != releasedArtifacts {
		t.Errorf("version 9 records the applied text %q, want the released %s, as a served database records it", recorded[9].Applied, releasedArtifacts)
	}
	differ := 0
	for _, m := range set {
		row := recorded[m.Version]
		want := m.AppliedChecksum()
		if superseder, ok := pgmigrate.SupersededBy(set, m); ok {
			want = superseder.AppliedChecksum()
		}
		identity := m.RecordedIdentity()
		if row.Identity == identity && row.Applied == want {
			continue
		}
		differ++
		if differ <= 5 {
			t.Errorf("%s records %s, applied %s; want %s, applied %s",
				m.Name, row.Identity, row.Applied, identity, want)
		}
	}
	if differ > 5 {
		t.Errorf("%d versions in all record another text than the runner records in production", differ)
	}
}

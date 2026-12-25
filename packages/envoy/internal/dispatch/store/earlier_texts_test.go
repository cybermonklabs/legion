package store

import (
	"context"
	"testing"
)

const releasedArtifacts = "d518e82f7a8e38dec26be79b4f7b3785f207cfd2225f6d704ab0f9a104a1ba25"

func TestTheEmbeddedSetRecordsTheEarliestTextWithItsStatements(t *testing.T) {
	t.Parallel()
	set, err := EmbeddedMigrations()
	if err != nil {
		t.Fatalf("the embedded set: %v", err)
	}
	firstTexts, own := 0, 0
	listed := map[int]bool{}
	for _, m := range set {
		listedText, isListed := earlierTexts.Versions[m.Version]
		switch {
		case isListed:
			listed[m.Version] = true
			if m.AppliedChecksum() != listedText {
				t.Errorf("%s records %s, want the listed %s", m.Name, m.AppliedChecksum(), listedText)
			}
		case len(m.Replaces) > 0:
			firstTexts++
			if m.AppliedChecksum() != m.Replaces[0].Checksum {
				t.Errorf("%s records %s, want its first text %s", m.Name, m.AppliedChecksum(), m.Replaces[0].Checksum)
			}
		default:
			own++
			if m.AppliedChecksum() != m.Checksum {
				t.Errorf("%s declares no replaces line and records %s, want its own text %s", m.Name, m.AppliedChecksum(), m.Checksum)
			}
		}
		if m.Name == "0009_project_artifacts.up.sql" && m.AppliedChecksum() != releasedArtifacts {
			t.Errorf("%s records %s, want the released text %s", m.Name, m.AppliedChecksum(), releasedArtifacts)
		}
	}
	if len(listed) != len(earlierTexts.Versions) {
		t.Errorf("the set holds %d of the %d listed versions", len(listed), len(earlierTexts.Versions))
	}
	for _, m := range set {
		switch m.Version {
		case 20261202072449, 20261203165018, 20261205112557:
			if m.AppliedChecksum() == m.Replaces[0].Checksum || m.AppliedChecksum() == m.Checksum {
				t.Errorf("%s records %s, want a later text of its chain than its first, and not its own", m.Name, m.AppliedChecksum())
			}
		case 20261201141645, 20261204090404:
			if m.AppliedChecksum() != m.Checksum {
				t.Errorf("%s records %s, want its own text %s, whose statements no earlier text has", m.Name, m.AppliedChecksum(), m.Checksum)
			}
		}
	}
	t.Logf("%d files record their first text, %d listed files their listed one, %d their own", firstTexts, len(listed), own)
	if firstTexts == 0 || own == 0 {
		t.Errorf("%d files record a first text and %d their own; want some of each", firstTexts, own)
	}
}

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

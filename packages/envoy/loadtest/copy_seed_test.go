package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A copy of a database the seed restore loaded reads the source it recorded and keeps it, the
// seed's dump SHA-256, manifest and issue named in copy.json, though its build starts weeks after the
// seed's snapshot: a seed's data is made, not copied from production, so no snapshot bounds its
// build. The same record as a dump's is refused by that bound.
func TestACopyOfARestoredSeedNamesTheSeedAndTakesNoBuildBoundFromItsSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	recorded := testRestoredSeedSource(t)
	read := func(src copySource) (copySource, error) {
		t.Helper()
		database := storetest.Open(t)
		conn, err := database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		err = writeRestoreSource(ctx, conn.Conn(), src)
		conn.Release()
		if err != nil {
			t.Fatal(err)
		}
		return readCopySource(ctx, database, newStoreTestCopyTarget(t, database), time.Time{}, time.Time{})
	}
	src, err := read(recorded)
	if err != nil {
		t.Fatalf("the copy of a restored seed answered %v; want its source taken", err)
	}
	b, err := json.Marshal(copyRecord{Schema: copySchema, Multiple: 1, Source: src})
	if err != nil {
		t.Fatal(err)
	}
	var written struct {
		Source map[string]any `json:"source"`
	}
	if err := json.Unmarshal(b, &written); err != nil {
		t.Fatal(err)
	}
	if written.Source["kind"] != copySourceSeed || written.Source["seed_dump_sha256"] != recorded.SeedDumpSHA256 ||
		written.Source["seed_manifest"] != "replay-2026-10-26.json" || written.Source["seed_issue"] != restoreTestSeedIssue ||
		written.Source["build_started_at"] != recorded.BuildStartedAt.Format(time.RFC3339Nano) {
		t.Errorf("copy.json's source is %v; want the seed by its dump's SHA-256 %s, its manifest's name and its issue, with the restore's start %s",
			written.Source, recorded.SeedDumpSHA256, recorded.BuildStartedAt.Format(time.RFC3339Nano))
	}
	asDump := recorded
	asDump.Kind = copySourceDump
	if _, err := read(asDump); err == nil || !strings.Contains(err.Error(), "more than 24h0m0s") {
		t.Errorf("a dump's record of the same times answered %v; want the build refused as more than 24 hours after its snapshot", err)
	}
}

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// testRestoredSeedSource is the source the seed restore records for a test manifest's seed, its
// build started now: a seed whose snapshot, its replay window's end, is weeks before that start.
func testRestoredSeedSource(t *testing.T) copySource {
	t.Helper()
	seed := writeRestoreTestSeedParts(t, []byte("a seed's dump"))
	m, raw, err := readSeedManifest(seed.manifest)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Truncate(time.Microsecond)
	return seedSource(m, raw, filepath.Base(seed.manifest), restoreTestSeedIssue, start, start.Add(time.Hour))
}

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

// The judge leaves both of its bounds, the copy's build from its source's snapshot and the run's
// start from the copy's ready time, unmeasured on the copy.json of a copy of a restored seed, as on
// any seed's. The same source recorded as a dump has both measured.
func TestTheJudgeLeavesBothBoundsUnmeasuredOnACopyOfARestoredSeed(t *testing.T) {
	t.Parallel()
	judged := func(src copySource) []measure {
		t.Helper()
		ready := src.BuildStartedAt.Add(3 * time.Hour)
		b, err := json.Marshal(copyRecord{Schema: copySchema, Multiple: 1, Source: src, ReadyAt: &ready})
		if err != nil {
			t.Fatal(err)
		}
		step := t.TempDir()
		if err := os.WriteFile(filepath.Join(step, copyRecordFile), b, 0o600); err != nil {
			t.Fatal(err)
		}
		facts, err := readStepCopyFacts(step)
		if err != nil {
			t.Fatal(err)
		}
		in := tenfoldLoad()
		in.Copy = facts
		return runJudgeMeasures(in)
	}
	src := testRestoredSeedSource(t)
	seed := judged(src)
	for _, id := range []string{measureCopySnapshotToBuild, measureRunReadyToStart} {
		if m := measureByID(t, seed, id); m.State != measureUnmeasured || m.Value != nil || m.Reason != seedHoldsNoDump {
			t.Errorf("a copy of a restored seed: %s is %+v, want unmeasured because a seed holds no dump", id, m)
		}
	}
	src.Kind = copySourceDump
	dump := judged(src)
	for _, id := range []string{measureCopySnapshotToBuild, measureRunReadyToStart} {
		if m := measureByID(t, dump, id); m.Value == nil {
			t.Errorf("the same source recorded as a dump: %s is %+v, want it measured", id, m)
		}
	}
}

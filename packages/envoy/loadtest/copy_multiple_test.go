package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// copyTestSourceCounts is a source of production's size on 2026-12-18 (26,499 issues), at which
// issues need the largest multiple: 163,710 / 26,499 is 6.18, so 7.
func copyTestSourceCounts() map[string]int64 {
	return map[string]int64{
		copyKindIssues: 26499, copyKindDocuments: 40000, copyKindDocumentVersions: 900000, copyKindComments: 500000,
		copyKindEvents: 3000000, copyKindAsks: 9000, copyKindResults: 600000, copyKindSearchWindows: 4000000,
	}
}

func TestTheCopyChoosesTheSmallestWholeMultipleAtWhichEveryKindReachesItsFloor(t *testing.T) {
	t.Parallel()
	floors := copyFloors(copyBaselines{Documents: 25000, Comments: 300000, Asks: 6000})
	if floors[copyKindIssues] != 163710 || floors[copyKindEvents] != 16714550 || floors[copyKindDocumentVersions] != 5992040 ||
		floors[copyKindResults] != 3250960 || floors[copyKindSearchWindows] != 25143600 || floors[copyKindDocuments] != 250000 ||
		floors[copyKindComments] != 3000000 || floors[copyKindAsks] != 60000 {
		t.Fatalf("floors %v, want ten times each count of 2026-12-01", floors)
	}
	source := copyTestSourceCounts()
	m, err := chooseCopyMultiple(floors, source)
	if err != nil || m != 7 {
		t.Fatalf("chose %d (%v), want 7: the issues' 163,710 over 26,499", m, err)
	}
	for kind, floor := range floors {
		if int64(m)*source[kind] < floor {
			t.Errorf("at multiple %d, %s holds %d, below its floor %d", m, kind, int64(m)*source[kind], floor)
		}
	}
	// A kind that reaches its floor only at a larger multiple decides it, and a kind exactly at
	// its floor needs no more.
	source[copyKindAsks] = 6000
	if m, err := chooseCopyMultiple(floors, source); err != nil || m != 10 {
		t.Errorf("with asks at their count of 2026-12-01 the copy chose %d (%v), want 10", m, err)
	}
	source[copyKindAsks] = 9000
	source[copyKindIssues] = 16371
	if m, err := chooseCopyMultiple(floors, source); err != nil || m != 10 {
		t.Errorf("with issues at their count of 2026-12-01 the copy chose %d (%v), want 10", m, err)
	}
}

func TestTheCopyRefusesAFloorItCannotReach(t *testing.T) {
	t.Parallel()
	floors := copyFloors(copyBaselines{Documents: 25000, Comments: 300000, Asks: 6000})
	source := copyTestSourceCounts()
	source[copyKindResults] = 0
	if _, err := chooseCopyMultiple(floors, source); err == nil || !strings.Contains(err.Error(), copyKindResults) {
		t.Errorf("a source with no results chose a multiple (%v); want a refusal naming %s", err, copyKindResults)
	}
	partial := copyFloors(copyBaselines{Documents: 25000, Asks: 6000})
	if _, err := chooseCopyMultiple(partial, copyTestSourceCounts()); err == nil || !strings.Contains(err.Error(), copyKindComments) {
		t.Errorf("floors with no count of comments chose a multiple (%v); want a refusal naming %s", err, copyKindComments)
	}
}

// TestTheCopyNeedsTheThreeBaselinesOnlyToChooseItsMultiple: -multiple 0 refuses, by name, each of
// -baseline-documents, -baseline-comments and -baseline-asks it lacks, and a given multiple needs
// none of them.
func TestTheCopyNeedsTheThreeBaselinesOnlyToChooseItsMultiple(t *testing.T) {
	t.Parallel()
	dsnFile := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(dsnFile, []byte("postgres://dispatch@postgres.ns.svc:5432/dispatch"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := []string{"-dsn-file", dsnFile, "-target", "incluster", "-namespace", "ns", "-private-projects", "none", "-out", t.TempDir()}
	all := []string{"-baseline-documents", "1", "-baseline-comments", "2", "-baseline-asks", "3"}
	for i, flag := range []string{"-baseline-documents", "-baseline-comments", "-baseline-asks"} {
		args := append(append([]string{}, base...), append(all[:2*i:2*i], all[2*i+2:]...)...)
		if _, _, err := parseCopyCLI(args); err == nil || !strings.Contains(err.Error(), flag+" is required") {
			t.Errorf("-multiple 0 without %s: %v, want a refusal naming it", flag, err)
		}
	}
	_, opts, err := parseCopyCLI(append(append([]string{}, base...), all...))
	if err != nil || opts.Multiple != 0 || opts.Baselines != (copyBaselines{Documents: 1, Comments: 2, Asks: 3}) {
		t.Errorf("-multiple 0 with the three baselines: %+v, %v", opts, err)
	}
	if _, opts, err := parseCopyCLI(append(append([]string{}, base...), "-multiple", "1")); err != nil || opts.Multiple != 1 {
		t.Errorf("-multiple 1 with no baseline: %v; want it taken", err)
	}
}

// TestTheCopyOfARestoredDumpRecordsItsSourceAndRefusesItPast24Hours copies a restored seed's dump
// at a given multiple: copy.json's source is the dump the restore recorded, and its multiple rule
// is the given one with each kind's count in the source and the copy. A run that starts 25 hours
// after the dump's snapshot is refused, naming both times, before the copy counts anything.
func TestTheCopyOfARestoredDumpRecordsItsSourceAndRefusesItPast24Hours(t *testing.T) {
	t.Parallel()
	snapshot := time.Now().Add(-time.Hour).UTC()
	dump := writeRestoreTestDump(t, snapshot)
	admin, _ := restoreTestServer(t)
	// The storetest copy target's guard takes a database named dispatch_test_*.
	target := testdb.DatabaseOn(t, admin, "", "dispatch_test_restore")
	ctx := context.Background()
	if _, err := restoreDump(ctx, target, restoreOptions{Dir: dump.dir, DumpPrefix: "dumps/test/", RunStart: time.Now().UTC(), Jobs: 2}, newLogger("restore")); err != nil {
		t.Fatalf("restoreDump: %v", err)
	}
	restored, err := store.Open(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Pool.Close()

	stale := snapshot.Add(25 * time.Hour)
	_, err = copyDatabase(ctx, newStoreTestCopyTarget(t, restored), copyOptions{
		CopyID: "stale", Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RunStart: stale,
	})
	if err == nil || !strings.Contains(err.Error(), snapshot.Format(time.RFC3339Nano)) || !strings.Contains(err.Error(), stale.Format(time.RFC3339)) {
		t.Fatalf("a copy 25 hours after the snapshot: %v; want a refusal naming both times", err)
	}
	var saved int
	if err := restored.Pool.QueryRow(ctx, `select count(*) from public.loadtest_copy_progress where copy_id = 'stale'`).Scan(&saved); err == nil && saved != 0 {
		t.Errorf("the refused copy saved %d progress rows", saved)
	}

	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, restored), copyOptions{
		CopyID: "fresh", Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, OutDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if rec.Source.Kind != copySourceDump || !rec.Source.SnapshotTime.Equal(snapshot) || rec.Source.DumpPrefix != "dumps/test/" {
		t.Errorf("copy.json's source is %+v, want the restored dump at %s", rec.Source, snapshot)
	}
	if !rec.Clone.RecoveryPoint.Equal(snapshot) {
		t.Errorf("the clone's recovery point is %s, want the dump's snapshot %s", rec.Clone.RecoveryPoint, snapshot)
	}
	r := rec.MultipleRule
	if rec.Multiple != 2 || r.Rule != copyRuleGivenMultiple || r.SourceCounts[copyKindIssues] != 3 || r.CopyCounts[copyKindIssues] != 6 ||
		r.CopyCounts[copyKindComments] != 2*r.SourceCounts[copyKindComments] || r.Floors[copyKindIssues] != 163710 {
		t.Errorf("multiple %d, rule %+v; want the given 2 with 3 issues in the source, 6 in the copy and the floors", rec.Multiple, r)
	}
}

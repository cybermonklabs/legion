package main

import (
	"context"
	"encoding/json"
	"slices"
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
		return readCopySource(ctx, database, newStoreTestCopyTarget(t, database), time.Time{}, time.Time{}, nil)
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

// The seed's events are days younger than its manifest's snapshot, and the copy's own servers write
// one more before the multiply. The copy counts its write targets in the day to the seed's newest
// event and moves that event to the copy's start, and the servers' event keeps its time.
func TestACopyOfARestoredSeedEndsAtItsNewestEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	src := testRestoredSeedSource(t)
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
	handler := newCopyTestServer(t, database)
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"SEED","name":"Seed"}`)
	copyTestPost(t, handler, "/api/v1/issues", `{"project":"SEED","title":"Harbor bridge telemetry","spec":"A seeded issue."}`)
	newest := src.SnapshotTime.Add(44 * time.Hour)
	if _, err := database.Pool.Exec(ctx, `update events e set created_at = $1::timestamptz - (select max(id) - e.id from events) * interval '1 minute'`, newest); err != nil {
		t.Fatal(err)
	}
	var seedNewest int64
	if err := database.Pool.QueryRow(ctx, `select max(id) from events`).Scan(&seedNewest); err != nil {
		t.Fatal(err)
	}
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"LATER","name":"Written by the copy's servers"}`)
	var own int64
	var written time.Time
	if err := database.Pool.QueryRow(ctx, `select id, created_at from events where id > $1`, seedNewest).Scan(&own, &written); err != nil {
		t.Fatal(err)
	}
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 1, PrivateProjects: []string{}, SkipMigrate: true})
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Source.SnapshotTime.Equal(src.SnapshotTime) {
		t.Errorf("the copy names the snapshot %s, want the manifest's %s", rec.Source.SnapshotTime, src.SnapshotTime)
	}
	w := rec.WriteTargets
	if !slices.ContainsFunc(w.Targets, func(t copyWriteTarget) bool {
		return t.EventType == "issue.created" && t.Project == "SEED" && t.Count == 1
	}) {
		t.Errorf("the copy's write targets from %s to %s are %+v, want the seed's issue among them", w.From, w.To, w.Targets)
	}
	var kept, last, seedLast time.Time
	if err := database.Pool.QueryRow(ctx, `select max(created_at) filter (where id = $1), max(created_at) filter (where id <> $1), max(created_at) filter (where id <= $2) from events`,
		own, seedNewest).Scan(&kept, &last, &seedLast); err != nil {
		t.Fatal(err)
	}
	if ahead := seedLast.Sub(rec.StartedAt); ahead > 0 || ahead < -time.Second {
		t.Errorf("the seed's newest event lies %s from the copy's start, want it at the start", ahead)
	}
	if !kept.Equal(written) {
		t.Errorf("the servers' own event is at %s after the copy, want its own time %s", kept, written)
	}
	if last.After(rec.StartedAt) {
		t.Errorf("an event beside the servers' own lies %s after the copy's start", last.Sub(rec.StartedAt))
	}
}

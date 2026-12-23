package main

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The probe stamps a marker's store wait at the commit of the row that holds it, not at the answer
// of the look that found it: here the look answers 320 ms after the send, as when its batch waits
// behind the database's load, and the store wait is still the 20 ms from the send to the row's
// commit. A marker the look did not find stays pending until durableGiveUp after its send, and an
// out-of-window marker that is found leaves pending with no store wait. Control: stamp the look's
// answer (now) in settle, and this fails with marker 1 at 320 ms.
func TestTheDurableProbeStampsEachMarkerAtItsRowsCommit(t *testing.T) {
	t.Parallel()
	sent := time.Date(2026, 12, 19, 5, 0, 0, 0, time.UTC)
	p := &durableProbe{floors: map[string]int64{}, foundByMarker: map[int64]float64{}}
	p.add("doc-a", editorMarker(1), 1, sent, true)
	p.add("doc-a", editorMarker(2), 2, sent, true)
	p.add("doc-b", editorMarker(3), 3, sent, false)
	p.settle([]probeAnswer{
		{version: 7, committed: sent.Add(20 * time.Millisecond)},
		{version: -1},
		{version: 4, committed: sent.Add(5 * time.Millisecond)},
	}, sent.Add(320*time.Millisecond))
	if got := p.foundByMarkerMs(); !reflect.DeepEqual(got, map[int64]float64{1: 20}) {
		t.Fatalf("store waits by marker = %v, want marker 1 at its row's commit, 20 ms after its send (the look answered at 320 ms)", got)
	}
	if got := p.foundMs(); !reflect.DeepEqual(got, []float64{20}) {
		t.Fatalf("store waits = %v, want [20]", got)
	}
	if len(p.pending) != 1 || p.pending[0].number != 2 {
		t.Fatalf("pending = %+v, want marker 2 alone", p.pending)
	}
	if p.floors["doc-a"] != 7 || p.floors["doc-b"] != 4 {
		t.Fatalf("floors = %v, want doc-a 7 and doc-b 4, the found rows' versions", p.floors)
	}
	p.settle(nil, sent.Add(durableGiveUp))
	if len(p.pending) != 1 {
		t.Fatalf("marker 2 left pending at durableGiveUp after its send: %+v", p.pending)
	}
	p.settle(nil, sent.Add(durableGiveUp+time.Millisecond))
	if len(p.pending) != 0 {
		t.Fatalf("pending past durableGiveUp = %+v, want none", p.pending)
	}
}

// The probe on a real doc_updates reads the commit time of the transaction that stored the row
// holding a marker: each store wait falls between the send-relative times just before and just
// after the insert that committed its row, though the probe's look waits 300 ms behind a lock taken
// after those commits. That holds for a row Dispatch rewrote before the probe read it, as a guarded
// landing (landedGuardRewrites) or a refusal (RefuseGuarded) rewrites one, which gives the
// doc_updates row the rewrite's xmin: here marker 2's row is rewritten 200 ms after its insert,
// and its store wait is still its insert's. The probe refuses to start, naming what is missing, on
// a Postgres that keeps no commit times (track_commit_timestamp off), and on one without
// commit-trigger.sql's doc_updates trigger, so the editors report the durable latency as not
// measured, with that reason. The fixture provisions its database from LEGION_TEST_PG_DSN. With the setting
// off only the refusal runs, and the test then skips, naming the setting, or fails where the target
// requires its Postgres tests (LOADTEST_PG_TESTS=required, loadtest_postgres_test). Control: read
// the doc_updates row's own xmin in durableProbeQuery, and marker 2's store wait reads about 200 ms.
func TestTheDurableProbeReadsTheRowsCommitFromPostgres(t *testing.T) {
	admin := os.Getenv("LEGION_TEST_PG_DSN")
	required := os.Getenv("LOADTEST_PG_TESTS") == "required"
	if admin == "" {
		if required {
			t.Fatal("LEGION_TEST_PG_DSN is empty in the required Postgres target")
		}
		t.Skip("LEGION_TEST_PG_DSN is not set")
	}
	dsn := testdb.DatabaseOn(t, admin, "", "loadtest_durable")
	pool, err := pgxpool.New(testwait.Context(t), dsn)
	if err != nil {
		t.Fatal("open the durable probe test database")
	}
	t.Cleanup(pool.Close)
	ctx := testwait.Context(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// The two tables commit-trigger.sql puts its triggers on, with the columns it and the probe read.
	exec(`create table doc_updates (artifact_id uuid not null, version bigint not null, update bytea not null, primary key (artifact_id, version))`)
	exec(`create table events (id bigserial primary key, type text not null, payload jsonb not null)`)
	const doc = "0b6a2c8e-7f4d-4c1a-9e7b-3d2f1a0c9b8e"
	exec(`insert into doc_updates (artifact_id, version, update) values ($1::uuid, 1, $2)`, doc, []byte("seed"))
	var commitTimes string
	if err := pool.QueryRow(ctx, `select current_setting('track_commit_timestamp')`).Scan(&commitTimes); err != nil {
		t.Fatal(err)
	}
	refused := func(name string) {
		t.Helper()
		p, err := newDurableProbe(ctx, dsn, []string{doc})
		if err == nil {
			p.conn.Close(context.Background())
			t.Errorf("the probe started on a Postgres without %s, so it would time markers by a commit a rewrite can move", name)
			return
		}
		if !strings.Contains(err.Error(), name) {
			t.Errorf("the probe's refusal %q does not name %s", err, name)
		}
	}
	if commitTimes != "on" {
		refused("track_commit_timestamp")
		if required {
			t.Fatalf("track_commit_timestamp is %s on this server, and LOADTEST_PG_TESTS=required: the store-wait cases need it on", commitTimes)
		}
		t.Skipf("track_commit_timestamp is %s on this server: only the probe's refusal ran, and the store-wait cases need it on", commitTimes)
	}
	refused("public.loadtest_doc_update_commits")
	// Twice, as stack.sh installs it on a seed that may hold it already: the file is idempotent.
	exec(commitTriggerSQL)
	exec(commitTriggerSQL)
	p, err := newDurableProbe(ctx, dsn, []string{doc})
	if err != nil {
		t.Fatalf("start the probe: %v", err)
	}
	sent := time.Now()
	p.add(doc, editorMarker(1), 1, sent, true)
	p.add(doc, editorMarker(2), 2, sent, true)
	insert := func(version int64, marker int64) (low, high float64) {
		t.Helper()
		before := time.Now()
		exec(`insert into doc_updates (artifact_id, version, update) values ($1::uuid, $2, $3)`, doc, version, []byte(" "+editorMarker(marker)))
		after := time.Now()
		// The commit time is Postgres's clock and the bounds loadgen's; on one box they agree to
		// well under the 2 ms of slack.
		return float64(before.Sub(sent))/1e6 - 2, float64(after.Sub(sent))/1e6 + 2
	}
	low1, high1 := insert(2, 1)
	low2, high2 := insert(3, 2)
	time.Sleep(200 * time.Millisecond)
	exec(`update doc_updates set update = $2 where artifact_id = $1::uuid and version = 3`, doc, []byte(" "+editorMarker(2)+" "))
	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	if _, err := lock.Exec(ctx, `lock table doc_updates in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	looking, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() { p.loop(looking); close(stopped) }()
	defer func() { stop(); <-stopped }()
	time.Sleep(300 * time.Millisecond)
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); len(p.foundByMarkerMs()) < 2 && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
	}
	found := p.foundByMarkerMs()
	for _, c := range []struct {
		marker    int64
		low, high float64
		what      string
	}{
		{1, low1, high1, "its row's commit"},
		{2, low2, high2, "its row's insert's commit, though the row was rewritten 200 ms later"},
	} {
		got, ok := found[c.marker]
		if !ok {
			t.Errorf("the probe did not find marker %d's row in 10 s", c.marker)
			continue
		}
		if got < c.low || got > c.high {
			t.Errorf("marker %d's store wait %.1f ms, want %s, between %.1f and %.1f ms after the send (the look answered about 500 ms later)", c.marker, got, c.what, c.low, c.high)
		}
	}
}

package main

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

// The probe must report each insert's PostgreSQL commit time even after its read was blocked
// and after a rewrite changed the second row's xmin. Reading the row's current xmin instead
// would report the rewrite's commit. The probe also refuses to start without commit tracking
// or the trigger that preserves the insert's transaction ID.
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
	exec(commitTriggerSQL)
	exec(commitTriggerSQL)
	p, err := newDurableProbe(ctx, dsn, []string{doc})
	if err != nil {
		t.Fatalf("start the probe: %v", err)
	}
	sent := time.Now()
	p.add(doc, editorMarker(1), 1, sent, true)
	p.add(doc, editorMarker(2), 2, sent, true)
	insert := func(version, marker int64) time.Time {
		t.Helper()
		var xid string
		if err := pool.QueryRow(ctx, `insert into doc_updates (artifact_id, version, update)
			values ($1::uuid, $2, $3) returning xmin::text`, doc, version, []byte(" "+editorMarker(marker))).Scan(&xid); err != nil {
			t.Fatalf("insert marker %d: %v", marker, err)
		}
		var committed time.Time
		if err := pool.QueryRow(ctx, `select pg_xact_commit_timestamp($1::text::xid)`, xid).Scan(&committed); err != nil {
			t.Fatalf("read insert commit for marker %d: %v", marker, err)
		}
		return committed
	}
	commit1 := insert(2, 1)
	commit2 := insert(3, 2)
	var rewriteStarted time.Time
	if err := pool.QueryRow(ctx, `update doc_updates set update = $2
		where artifact_id = $1::uuid and version = 3 returning statement_timestamp()`,
		doc, []byte(" "+editorMarker(2)+" ")).Scan(&rewriteStarted); err != nil {
		t.Fatalf("rewrite marker 2: %v", err)
	}
	if !commit2.Before(rewriteStarted) {
		t.Fatalf("marker 2's insert committed at %s, not before the rewrite started at %s", commit2, rewriteStarted)
	}
	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	if _, err := lock.Exec(ctx, `lock table doc_updates in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	probePID := p.conn.PgConn().PID()
	looking, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() { p.loop(looking); close(stopped) }()
	defer func() {
		stop()
		_ = lock.Rollback(context.Background())
		<-stopped
	}()
	testwait.Until(t, "the probe's read to wait for the doc_updates lock", func() (bool, bool) {
		var blocked bool
		if err := pool.QueryRow(ctx, `select exists (select 1 from pg_locks
			where pid = $1 and relation = 'public.doc_updates'::regclass
			and locktype = 'relation' and mode = 'AccessShareLock' and not granted)`, probePID).Scan(&blocked); err != nil && ctx.Err() == nil {
			t.Fatalf("read the probe's lock state: %v", err)
		}
		return blocked, blocked
	})
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	found := testwait.Until(t, "the probe to report both markers", func() (map[int64]float64, bool) {
		found := p.foundByMarkerMs()
		_, first := found[1]
		_, second := found[2]
		return found, first && second
	})
	for marker, committed := range map[int64]time.Time{1: commit1, 2: commit2} {
		want := float64(committed.Sub(sent)) / 1e6
		if got := found[marker]; got != want {
			t.Errorf("marker %d's store wait = %.6f ms, want %.6f ms from its insert commit", marker, got, want)
		}
	}
}

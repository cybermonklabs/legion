package embedqueue

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

func clearActivation(t testing.TB, db *store.Store) {
	t.Helper()
	mustExec(t, db.Pool, `update search_upkeep_state set activated_at = null, ages_filled_at = null where id`)
}

func takeTestQueue(t *testing.T, deps Deps) (Deps, *duty.Hold) {
	t.Helper()
	if deps.Leases == nil {
		deps.Leases = storetest.RawLeases(t, deps.Store.Pool)
	}
	deps.Holder = uuid.New()
	if deps.unrecorded == nil {
		deps.unrecorded = newUnrecordedFailures()
	}
	hold, err := duty.TryHold(t.Context(), deps.Leases, HoldName, deps.Holder, duty.HoldOptions{
		TTL: 15 * time.Second, Renew: 5 * time.Second, Margin: 2 * time.Second,
	})
	if err != nil || hold == nil {
		t.Fatalf("take test embedding hold: %v", err)
	}
	t.Cleanup(func() { releaseTestQueue(t, hold) })
	return deps, hold
}

func releaseTestQueue(t *testing.T, hold *duty.Hold) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := hold.Release(ctx); err != nil {
		t.Errorf("release test embedding hold: %v", err)
	}
}

func applyMarks(t testing.TB, db *store.Store) {
	t.Helper()
	var waiting bool
	if err := db.Pool.QueryRow(t.Context(), `select exists (select from search_upkeep_marks where source = any($1))`, upkeep.OwnSources).Scan(&waiting); err != nil {
		t.Fatalf("read whether marks wait for the search upkeep: %v", err)
	}
	if !waiting {
		return
	}
	stop := headCoverageWorker(t, db, nil)()
	waitForHeadCoverage(t, db)
	stop()
}

func withMarksApplied(t testing.TB, deps Deps) Deps {
	t.Helper()
	applyMarks(t, deps.Store)
	return deps
}

func recountCoverage(t *testing.T, db *store.Store) {
	t.Helper()
	if active, err := (CountsDeps{Store: db}).recountUpkeep(t.Context()); err != nil || !active {
		t.Fatalf("recount the search coverage: active=%t, %v", active, err)
	}
}

func enqueueIssueFixture(t *testing.T, q querier, key string) {
	t.Helper()
	mustExec(t, q, `insert into embedding_queue as waiting (kind,id,text_snapshot,content_hash,project_key)
		select 'issue',i.key,t.text,`+contentHash("t.text")+`,i.project_key
		from issues i cross join lateral (select `+issueText+` as text) t where i.key=$1
		on conflict (kind,id) do update set text_snapshot=excluded.text_snapshot,content_hash=excluded.content_hash,
			project_key=excluded.project_key,attempt_count=0,confirmed_failures=0,next_attempt_at=now(),
			dead=false,dead_model=null,pending_since=now()
		where waiting.content_hash is distinct from excluded.content_hash`, key)
}

func testBatch(t *testing.T, ctx context.Context, deps Deps) (int, int, bool, bool, error) {
	t.Helper()
	deps, hold := takeTestQueue(t, withMarksApplied(t, deps))
	defer releaseTestQueue(t, hold)
	return ProcessBatch(ctx, deps)
}

func testCover(t *testing.T, ctx context.Context, deps Deps) error {
	t.Helper()
	clearFixtureIssueMarks(t, deps.Store)
	deps, hold := takeTestQueue(t, deps)
	defer releaseTestQueue(t, hold)
	return Cover(ctx, deps)
}

func clearFixtureIssueMarks(t testing.TB, db *store.Store) {
	t.Helper()
	mustExec(t, db.Pool, `delete from search_upkeep_marks where source = any($1) and source = 'issue_text'`, upkeep.OwnSources)
}

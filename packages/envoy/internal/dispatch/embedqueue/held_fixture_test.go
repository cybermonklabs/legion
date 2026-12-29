package embedqueue

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

const beforeUpkeepSwitch = 20261229174720

func openBeforeUpkeepSwitch(t *testing.T) *store.Store {
	t.Helper()
	return storetest.OpenFrom(t, "this tree's runner through 20261229174720 (legacy upkeep trigger functions)",
		func(databaseURL string) error {
			ctx := context.Background()
			database, err := store.Open(ctx, databaseURL)
			if err != nil {
				return fmt.Errorf("open the database before the upkeep switch: %w", err)
			}
			storetest.WithBuildDeadline(database)
			defer database.Pool.Close()
			return database.MigrateThrough(ctx, beforeUpkeepSwitch)
		})
}

func activateTestQueue(t *testing.T, db *store.Store) {
	t.Helper()
	mustExec(t, db.Pool, `update search_upkeep_state set marking = true,
		activated_at = coalesce(activated_at, now()), ages_filled_at = coalesce(ages_filled_at, now()) where id`)
}

func takeTestQueue(t *testing.T, deps Deps) (Deps, *duty.Hold) {
	t.Helper()
	if deps.Leases == nil {
		deps.Leases = storetest.RawLeases(t, deps.Store.Pool)
	}
	deps.Holder = uuid.New()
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

func enqueueLegacyFixtures(t *testing.T, db *store.Store) {
	t.Helper()
	mustExec(t, db.Pool, `insert into embedding_queue as q (kind,id,text_snapshot,content_hash,covers,project_key,
		attempt_count,confirmed_failures,next_attempt_at,dead,dead_model,pending_since)
		select kind,id,text_snapshot,content_hash,covers,project_key,attempt_count,confirmed_failures,
			next_attempt_at,dead,dead_model,pending_since from embeddings
		where embedded_hash is distinct from content_hash
		on conflict (kind,id) do update set text_snapshot=excluded.text_snapshot,content_hash=excluded.content_hash,
			covers=excluded.covers,project_key=excluded.project_key,attempt_count=excluded.attempt_count,
			confirmed_failures=excluded.confirmed_failures,next_attempt_at=excluded.next_attempt_at,
			dead=excluded.dead,dead_model=excluded.dead_model,pending_since=excluded.pending_since
		where public.search_upkeep_kept_triggers_stand() and q.content_hash is distinct from excluded.content_hash`)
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

func legacyQueueDeps(t *testing.T, deps Deps) Deps {
	t.Helper()
	activateTestQueue(t, deps.Store)
	enqueueLegacyFixtures(t, deps.Store)
	return deps
}

func testBatch(t *testing.T, ctx context.Context, deps Deps) (int, int, bool, bool, error) {
	t.Helper()
	deps, hold := takeTestQueue(t, legacyQueueDeps(t, deps))
	defer releaseTestQueue(t, hold)
	return ProcessBatch(ctx, deps)
}

func testCover(t *testing.T, ctx context.Context, deps Deps) error {
	t.Helper()
	deps = legacyQueueDeps(t, deps)
	clearFixtureIssueMarks(t, deps.Store)
	deps, hold := takeTestQueue(t, deps)
	defer releaseTestQueue(t, hold)
	return Cover(ctx, deps)
}

func clearFixtureIssueMarks(t *testing.T, db *store.Store) {
	t.Helper()
	mustExec(t, db.Pool, `delete from search_upkeep_marks where source = any($1) and source = 'issue_text'`, upkeep.OwnSources)
}

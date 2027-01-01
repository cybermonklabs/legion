package store

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each advisory lock that store takes under a row of the registry is timed under that row's name:
// the wait of its take, and its hold once its transaction, its unlock or its connection's close ends
// it.
//
//nolint:paralleltest // it installs the process's lock timers (advisorystore.Instrument), which every registry take of the test binary reaches.
func TestStoresAdvisoryLocksAreTimedByTheirRows(t *testing.T) {
	ctx := testwait.Context(t)
	database := openTestStore(t)
	for _, step := range []struct {
		name  string
		locks []string
		take  func(t *testing.T)
	}{
		{"a GitHub installation's GraphQL slot (TakeGraphQLSlot)", []string{"github-graphql-slot"}, func(t *testing.T) {
			release, err := database.Pool.TakeGraphQLSlot(ctx, 7301, false)
			if err != nil {
				t.Fatalf("take the slot: %v", err)
			}
			release()
		}},
		{"the search index build's key (BuildSearchIndexes)", []string{"search-index-build"}, func(t *testing.T) {
			if _, err := database.BuildSearchIndexes(ctx); err != nil {
				t.Fatalf("build the search indexes: %v", err)
			}
		}},
		{"the keys of the other index builds (takeIndexBuildKeys)", []string{"meaning-vector-index-build", "index-retirement"}, func(t *testing.T) {
			pooled, err := database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("take a connection: %v", err)
			}
			conn := pooled.Hijack()
			taken, err := takeIndexBuildKeys(ctx, conn, meaningVectorsIndexBuildKey, indexRetirementKey)
			if err != nil || len(taken) != 2 {
				t.Fatalf("take the other index builds' keys: took %d, %v", len(taken), err)
			}
			_ = conn.Close(context.Background())
			advisorystore.ReportClosed(conn)
		}},
		{"a meaning graph build's session (readyMeaningGraphBuildSession)", []string{"meaning-graph-builds"}, func(t *testing.T) {
			pooled, err := database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("take a connection: %v", err)
			}
			if err := readyMeaningGraphBuildSession(ctx, pooled.Conn()); err != nil {
				t.Fatalf("ready the build's session: %v", err)
			}
			if err := database.endGraphBuildSession(ctx, pooled, nil); err != nil {
				t.Fatalf("end the build's session: %v", err)
			}
		}},
		{"a key fill batch's turn (takeBatchTurn)", []string{"key-fill-batch-turn", "migration"}, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if err := takeBatchTurn(ctx, tx, "lock timers test"); err != nil {
				t.Fatalf("take the batch's turn: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
		}},
		{"a session's first use (lockFirstUse)", []string{"session-first-use"}, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if err := lockFirstUse(ctx, tx, "lock-timers-first"); err != nil {
				t.Fatalf("take the session's first-use lock: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
		}},
		{"a key fill batch's try of first uses (tryLockFirstUses)", []string{"session-first-use"}, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if held, err := tryLockFirstUses(ctx, tx, []string{"lock-timers-tried", "lock-timers-tried"}); err != nil || !held {
				t.Fatalf("try the sessions' first-use locks: held %t, %v", held, err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
		}},
		{"a migration run's shared key (guardMigrationRun)", []string{"migration-run"}, func(t *testing.T) {
			_, end := database.guardMigrationRun(ctx)
			end()
		}},
	} {
		t.Run(step.name, func(t *testing.T) {
			registry := metrics.New()
			advisorystore.Instrument(registry)
			step.take(t)
			for _, metric := range []string{"envoy_dispatch_advisory_lock_wait_seconds", "envoy_dispatch_advisory_lock_hold_seconds"} {
				text := string(registry.Text(metric))
				for _, lock := range step.locks {
					if want := metric + `_count{lock="` + lock + `"} 1`; !strings.Contains(text, want+"\n") {
						t.Errorf("%s has no line %q after one take; it reads:\n%s", metric, want, text)
					}
				}
			}
		})
	}
}

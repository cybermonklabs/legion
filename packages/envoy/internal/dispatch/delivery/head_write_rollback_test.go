package delivery

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // its rollback takes 2.2 s of the 3 s that store.AbortedStatementBound gives it, a wall-clock bound parallel tests' load could push past.
func TestAHeadWriteKeepsItsConnectionWhenItsClientLeavesAndItsRollbackTakesLongerThanTwoSeconds(t *testing.T) {
	watch := storetest.Open(t)
	var slowed *atomic.Int64
	database := storetest.Reopened(t, watch, func(config *pgxpool.Config) {
		config.MaxConns = 1
		slowed = aborttest.SlowRollbacks(t, config, 2200*time.Millisecond)
	})
	backendOf := func(what string) (backend uint32) {
		if err := database.Pool.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&backend); err != nil {
			t.Fatalf("run the pool's %s statement: %v", what, err)
		}
		return backend
	}
	before := backendOf("first")
	holder, err := watch.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), `lock table pull_request_heads in access exclusive mode`); err != nil {
		t.Fatalf("hold the heads: %v", err)
	}
	request := aborttest.Serve(t, func(ctx context.Context) error {
		return UpsertPullRequestHead(ctx, database.Pool, nil, attributedHeadRow(170, nil, sourceNone))
	})
	testwait.Eventually(t, "the head's write to wait for the held table", func() bool {
		var waits bool
		err := holder.QueryRow(context.Background(), `select exists (select from pg_locks where not granted and pid = $1)`, before).Scan(&waits)
		return err != nil || waits
	})
	request.End()
	if err := request.Answer(t, "the head's write whose client left"); err == nil {
		t.Fatal("the write whose client left answered no error")
	}
	if slowed.Load() == 0 {
		t.Fatal("no rollback was held for longer than two seconds, so this test reads nothing")
	}
	if next := backendOf("next"); next != before {
		t.Errorf("the next statement ran on backend %d, want %d, the one the write ran on", next, before)
	}
}

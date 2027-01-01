package embedqueue

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/aborttest"
)

//nolint:paralleltest // its rollback takes 2.2 s of the 3 s that store.AbortedStatementBound gives it, a wall-clock bound parallel tests' load could push past.
func TestACoverageReadKeepsItsConnectionWhenItsRollbackTakesLongerThanTwoSeconds(t *testing.T) {
	var slowed *atomic.Int64
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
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
	if _, err := Coverage(t.Context(), database, ""); err != nil {
		t.Fatalf("read the coverage: %v", err)
	}
	if slowed.Load() == 0 {
		t.Fatal("no rollback was held for longer than two seconds, so this test reads nothing")
	}
	if next := backendOf("next"); next != before {
		t.Errorf("the next statement ran on backend %d, want %d, the one the coverage read ran on", next, before)
	}
}

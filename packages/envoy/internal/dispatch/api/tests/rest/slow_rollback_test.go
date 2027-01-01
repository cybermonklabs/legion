//go:build testhooks

package rest_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/aborttest"
)

//nolint:paralleltest // each rollback takes 2.2 s of the 3 s that store.AbortedStatementBound gives it, a wall-clock bound parallel tests' load could push past.
func TestAReadKeepsItsConnectionWhenItsRollbackTakesLongerThanTwoSeconds(t *testing.T) {
	var slowed *atomic.Int64
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.MaxConns = 1
		slowed = aborttest.SlowRollbacks(t, config, 2200*time.Millisecond)
	})
	server := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Store: database, SearchItemsWorkerRuns: true}})
	backendOf := func(t *testing.T, what string) (backend uint32) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&backend); err != nil {
			t.Fatalf("run the pool's %s statement: %v", what, err)
		}
		return backend
	}
	for _, row := range []struct {
		name string
		read func(t *testing.T)
	}{
		{"a create's near-copy check", func(t *testing.T) {
			ctx := core.WithHeldViewerForTest(t.Context(), apitest.EveryProjectViewer)
			gate := graphkit.ServerDuplicateGateForTest(server.Server, ctx, model.BrowserActor("alice"), "TEST", "Astrolabe calibration drifts after a reseat", apitest.DuplicateSpecAstrolabe, nil)
			if gate.NotMade != "" {
				t.Fatalf("the near-copy check was not made: %s", gate.NotMade)
			}
		}},
		{"a read under its own settings", func(t *testing.T) {
			if err := graphkit.Of(server.Server).InSettingsRead(t.Context(), "set local jit = off", func(pgx.Tx) error { return nil }); err != nil {
				t.Fatalf("read under settings: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			before, held := backendOf(t, "first"), slowed.Load()
			row.read(t)
			if slowed.Load() == held {
				t.Fatal("no rollback was held for longer than two seconds, so this row reads nothing")
			}
			if next := backendOf(t, "next"); next != before {
				t.Errorf("the next statement ran on backend %d, want %d, the one the read ran on", next, before)
			}
		})
	}
}

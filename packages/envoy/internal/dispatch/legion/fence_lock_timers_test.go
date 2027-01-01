//go:build testhooks

package legion

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A raise of a fence times its two locks under their rows: the activation lock and the project's
// gate, each with one wait and, after its commit, one hold.
//
//nolint:paralleltest // it installs the process's lock timers (advisorystore.Instrument), which every registry take of the test binary reaches.
func TestARaiseTimesTheFencesLocksByTheirRows(t *testing.T) {
	ctx := testwait.Context(t)
	database := fenceRig(t)
	registry := metrics.New()
	advisorystore.Instrument(registry)
	result, err := RaiseFence(ctx, database.Pool, "FENCEA", 1, "lock timers test", RaiseHooks{})
	if err != nil || !result.Raised {
		t.Fatalf("raise the fence to 1: %+v, %v", result, err)
	}
	for _, metric := range []string{"envoy_dispatch_advisory_lock_wait_seconds", "envoy_dispatch_advisory_lock_hold_seconds"} {
		text := string(registry.Text(metric))
		for _, lock := range []string{"legion-fence-activation", "legion-fence-gate"} {
			if want := metric + `_count{lock="` + lock + `"} 1`; !strings.Contains(text, want+"\n") {
				t.Errorf("%s has no line %q after one raise; it reads:\n%s", metric, want, text)
			}
		}
	}
}

// A daemon write's step times the project's gate under its row only where it took the gate: a
// transaction that wrote nothing and one that wrote at repeatable read leave no wait and no hold of
// the gate, and one that wrote at read committed leaves one wait and, after its commit, one hold.
//
//nolint:paralleltest // it installs the process's lock timers (advisorystore.Instrument), which every registry take of the test binary reaches.
func TestAStepTimesTheGateByItsRowOnlyWhereItTookIt(t *testing.T) {
	ctx := testwait.Context(t)
	database := fenceRig(t)
	registry := metrics.New()
	advisorystore.Instrument(registry)
	for n, row := range []struct {
		name   string
		level  pgx.TxIsoLevel
		writes bool
		takes  bool
	}{
		{name: "a transaction that wrote nothing"},
		{name: "a write at repeatable read", level: pgx.RepeatableRead, writes: true},
		{name: "a write at read committed", writes: true, takes: true},
	} {
		tx, err := database.Pool.BeginTx(store.WithFenceStep(ctx, TransactionStep("FENCEA", 0, nil, StepHooks{})), pgx.TxOptions{IsoLevel: row.level})
		if err != nil {
			t.Fatalf("%s: begin: %v", row.name, err)
		}
		statement, args := `select 1`, []any(nil)
		if row.writes {
			statement, args = `insert into fence_writes (n) values ($1)`, []any{n}
		}
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: the transaction's statement: %v", row.name, err)
		}
		if err := tx.Commit(ctx); (err == nil) != (row.level == "") {
			t.Fatalf("%s: the commit answered %v", row.name, err)
		}
		_ = tx.Rollback(ctx)
		for _, metric := range []string{"envoy_dispatch_advisory_lock_wait_seconds", "envoy_dispatch_advisory_lock_hold_seconds"} {
			text := string(registry.Text(metric))
			if want := metric + `_count{lock="legion-fence-gate"} 1`; row.takes && !strings.Contains(text, want+"\n") {
				t.Errorf("%s: %s has no line %q; it reads:\n%s", row.name, metric, want, text)
			}
			if !row.takes && strings.Contains(text, `lock="legion-fence-gate"`) {
				t.Errorf("%s: %s times the gate, which the step did not take; it reads:\n%s", row.name, metric, text)
			}
		}
	}
}

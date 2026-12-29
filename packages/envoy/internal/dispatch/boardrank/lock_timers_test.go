package boardrank

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/testpool"
)

// The renumber key is taken through its row of the advisory lock registry, so a traced pool
// times it: each take adds one wait when the server answers it, a shared take (LockRankWrite) and a
// granted try (TryRenumber) add one hold when their transaction ends, a refused try adds no hold,
// and no take logs that its connection has no write clock.
//
//nolint:paralleltest // it installs the process's lock timers and default logger.
func TestTheRenumberKeyTakesAreTimed(t *testing.T) {
	config, err := testpool.ParseConfig(storetest.Empty(t))
	if err != nil {
		t.Fatal(err)
	}
	advisorystore.TracePool(config)
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	met := metrics.New()
	advisorystore.Instrument(met)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	ctx := t.Context()
	begin := func() pgx.Tx {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	counts := func(step string, wait, hold int) {
		t.Helper()
		for _, m := range []struct {
			name string
			want int
		}{{"envoy_dispatch_advisory_lock_wait_seconds", wait}, {"envoy_dispatch_advisory_lock_hold_seconds", hold}} {
			got := 0
			prefix := m.name + `_count{lock="` + advisorystore.IssueRankRenumber.Name + `"} `
			for line := range strings.SplitSeq(string(met.Text(m.name)), "\n") {
				if value, ok := strings.CutPrefix(line, prefix); ok {
					if got, err = strconv.Atoi(value); err != nil {
						t.Fatal(err)
					}
				}
			}
			if got != m.want {
				t.Errorf("%s: %s{lock=%q} has %d samples, want %d", step, m.name, advisorystore.IssueRankRenumber.Name, got, m.want)
			}
		}
	}

	write := begin()
	if err := LockRankWrite(ctx, write); err != nil {
		t.Fatal(err)
	}
	counts("a rank write took the key shared", 1, 0)
	if err := write.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	counts("the rank write committed", 1, 1)

	holder, refused := begin(), begin()
	if err := LockRankWrite(ctx, holder); err != nil {
		t.Fatal(err)
	}
	var contended *Contended
	if err := TryRenumber(ctx, refused); !errors.As(err, &contended) || !contended.Renumber || contended.Key == 0 {
		t.Fatalf("a renumbering try past a shared holder: %v, want a *Contended that names the renumber key", err)
	}
	if err := refused.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	counts("a renumbering try was refused", 3, 1)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	counts("the shared holder rolled back", 3, 2)

	renumber := begin()
	if err := TryRenumber(ctx, renumber); err != nil {
		t.Fatalf("a renumbering try with no other holder: %v, want the key", err)
	}
	counts("a renumbering try took the key", 4, 2)
	if err := renumber.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	counts("the renumbering move committed", 4, 3)
	if strings.Contains(logs.String(), "no write clock") {
		t.Errorf("a take of the renumber key logged that its connection has no write clock:\n%s", logs.String())
	}
}

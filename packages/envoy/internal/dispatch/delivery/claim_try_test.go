package delivery

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The claim try itself (claimEffect) and its probe (waitForClaim), which every claim site shares
// (claim_sites_test.go drives each site).

// TestAClaimTryRestoresTheExactLockTimeoutItFound: whatever lock_timeout a transaction has when it
// claims, whether the server's default, its own `set local` or the session's setting, the claim's
// 1 ms try leaves exactly that setting behind it.
func TestAClaimTryRestoresTheExactLockTimeoutItFound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, row := range []struct{ name, session, local string }{
		{"default", "", ""},
		{"set-local", "", "4s"},
		{"session", "750ms", ""},
		{"set-local-over-session", "3s", "1500ms"},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			tx, _ := claimSiteBegin(t, database.Pool)
			if row.session != "" {
				if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, false)`, row.session); err != nil {
					t.Fatal(err)
				}
			}
			if row.local != "" {
				if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, row.local); err != nil {
					t.Fatal(err)
				}
			}
			var before, after string
			if err := tx.QueryRow(ctx, `show lock_timeout`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			if claimed, err := claimEffect(withDeliveryID(ctx, "restore-"+row.name), tx, effectRun); err != nil || !claimed {
				t.Fatalf("claim = %t, error %v", claimed, err)
			}
			if err := tx.QueryRow(ctx, `show lock_timeout`).Scan(&after); err != nil || after != before {
				t.Fatalf("lock_timeout after the claim = %q, error %v; want exactly %q", after, err, before)
			}
		})
	}
}

// TestABusyClaimTryAnswersWithinItsTryAndNamesTheClaim: where an older writer holds the claim
// uncommitted, the try answers *claimBusy naming the delivery and the effect, having waited for
// no more than its try and nothing like a probe's budget, and claims nothing.
func TestABusyClaimTryAnswersWithinItsTryAndNamesTheClaim(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const delivery = "busy-claim-try"
	older, _ := claimSiteBegin(t, database.Pool)
	claimSiteHold(t, older, delivery, effectRun)
	tx, _ := claimSiteBegin(t, database.Pool)
	started := time.Now()
	claimed, err := claimEffect(withDeliveryID(ctx, delivery), tx, effectRun)
	took := time.Since(started)
	var busy *claimBusy
	if !errors.As(err, &busy) || claimed {
		t.Fatalf("the try beside an older claim answered %t, %v; want *claimBusy", claimed, err)
	}
	if busy.delivery != delivery || busy.effect != effectRun {
		t.Fatalf("the busy claim names delivery %q effect %q, want %q %q", busy.delivery, busy.effect, delivery, effectRun)
	}
	if took >= store.SessionLockTry/4 {
		t.Fatalf("the busy try took %s, want far under a probe's %s", took, store.SessionLockTry)
	}
	if err := older.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if claims := claimSiteClaims(t, database.Pool, delivery, effectRun); claims != 0 {
		t.Fatalf("%d claims after the busy try and the older rollback, want none", claims)
	}
}

// TestAClaimProbeNeverCommitsItsClaim: a probe of a free claim inserts it and rolls back, so the
// claim is still free for the effect's own transaction. A probe of a claim an older writer holds
// waits until that writer ends, then rolls back too, leaving only what the older writer committed.
func TestAClaimProbeNeverCommitsItsClaim(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	if err := waitForClaim(ctx, database.Pool, &claimBusy{delivery: "free-claim-probe", effect: effectRun}); err != nil {
		t.Fatalf("a probe of a free claim: %v", err)
	}
	if claims := claimSiteClaims(t, database.Pool, "free-claim-probe", effectRun); claims != 0 {
		t.Fatalf("a probe left %d claims, want none", claims)
	}
	const delivery = "held-claim-probe"
	older, olderPID := claimSiteBegin(t, database.Pool)
	claimSiteHold(t, older, delivery, effectRun)
	probed := make(chan error, 1)
	go func() {
		probed <- waitForClaim(context.Background(), database.Pool, &claimBusy{delivery: delivery, effect: effectRun})
	}()
	testwait.Until(t, "the probe to wait behind the older claim", func() (bool, bool) {
		var behind bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity
			where datname = current_database() and $1::int = any(pg_blocking_pids(pid)))`, int32(olderPID)).Scan(&behind); err != nil {
			t.Fatal(err)
		}
		return behind, behind
	})
	if err := older.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the probe once the older claim rolled back", probed); err != nil {
		t.Fatalf("the probe once the older claim rolled back: %v", err)
	}
	if claims := claimSiteClaims(t, database.Pool, delivery, effectRun); claims != 0 {
		t.Fatalf("the probe left %d claims after the older writer rolled back, want none", claims)
	}
}

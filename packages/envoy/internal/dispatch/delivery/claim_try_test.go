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
			tx, _ := beginOn(t, database.Pool)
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
	older, _ := beginOn(t, database.Pool)
	claimSiteHold(t, older, delivery, effectRun)
	tx, _ := beginOn(t, database.Pool)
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
	older, olderPID := beginOn(t, database.Pool)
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

// TestBusyClaimProbesEndingAtTheirBoundKeepTheirPooledConnection: an older writer holds a claim
// while the call's probes (waitForClaim) end at their bound again and again. Each probe ends at its
// own statement and lock bounds and rolls back, so every probe, and then the effect, runs on the one
// connection of the call's pool, which opens no other. A probe that ended at a context of its own of
// the same span, begun before its BEGIN and so ending before the SQL bounds begun after it, would
// have pgx close its connection mid-statement, and the next probe would wait on a backend the pool
// opened anew.
func TestBusyClaimProbesEndingAtTheirBoundKeepTheirPooledConnection(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const name, delivery = "dispatch-repeated-claim-probes", "repeated-claim-probes"
	pool := claimSitePool(t, database, name, nil)
	const backendOf = `select concat_ws('/', pid, backend_start) from pg_stat_activity where pid = pg_backend_pid()`
	var backend string
	if err := pool.QueryRow(ctx, backendOf).Scan(&backend); err != nil {
		t.Fatalf("read the backend of the call's pool: %v", err)
	}
	opened := pool.Stat().NewConnsCount()
	older, olderPID := beginOn(t, database.Pool)
	claimSiteHold(t, older, delivery, effectRun)
	answered := make(chan error, 1)
	go func() {
		answered <- UpsertRun(claimSiteContext(context.Background(), delivery), pool, claimSiteRun(4107))
	}()
	// Each wait behind the older claim, by the backend and the virtualtransaction it waited in. Four
	// of them, one of which may be the effect's own 1 ms try, are at least three probes, two of which
	// ended at their bound before the last began.
	waits := map[string]string{}
	testwait.Until(t, "four waits behind the older claim in turn", func() (int, bool) {
		select {
		case err := <-answered:
			t.Fatalf("the call answered %v while the older claim was held", err)
		default:
		}
		rows, err := database.Pool.Query(ctx, `
			select concat_ws('/', a.pid, a.backend_start), l.virtualtransaction
			from pg_stat_activity a join pg_locks l on l.pid = a.pid
			where a.datname = current_database() and a.application_name = $1 and not l.granted
			  and $2::int = any(pg_blocking_pids(a.pid))`, name, int32(olderPID))
		if err != nil {
			t.Fatalf("read the call's waits behind the older claim: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var on, vxid string
			if err := rows.Scan(&on, &vxid); err != nil {
				t.Fatalf("read the call's waits behind the older claim: %v", err)
			}
			waits[on+" "+vxid] = on
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the call's waits behind the older claim: %v", err)
		}
		return len(waits), len(waits) >= 4
	})
	if err := older.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the call once the older claim rolled back", answered); err != nil {
		t.Fatalf("the call once the older claim rolled back: %v", err)
	}
	for wait, on := range waits {
		if on != backend {
			t.Errorf("the wait %s behind the older claim ran on backend %s, want the pool's one backend %s: a probe closed its connection", wait, on, backend)
		}
	}
	if more := pool.Stat().NewConnsCount() - opened; more != 0 {
		t.Errorf("the call's pool opened %d connections while the call probed, want none: a probe closed its connection", more)
	}
	var after string
	if err := pool.QueryRow(ctx, backendOf).Scan(&after); err != nil || after != backend {
		t.Errorf("the call's pool runs on backend %s after the call (%v), want the backend %s it ran on before", after, err, backend)
	}
	if claims := claimSiteClaims(t, database.Pool, delivery, effectRun); claims != 1 {
		t.Errorf("committed claims of %s = %d, want one", effectRun, claims)
	}
	if runs := claimSiteCount(t, database.Pool, `select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = 4107`); runs != 1 {
		t.Errorf("%d delivery runs 4107 stored, want the call's one", runs)
	}
}

// TestAClaimTryIsRefusedAtItsInsertsParse: a claim try sets its 1 ms bound in a round trip of its
// own, before its insert is parsed. While a migration holds applied_deliveries in access exclusive
// mode, a try on a connection that has never prepared the insert answers *claimBusy far under the
// transaction's own lock_timeout of 2 s, which an insert parsed before the bound would wait for.
func TestAClaimTryIsRefusedAtItsInsertsParse(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	holder, _ := beginOn(t, database.Pool)
	if _, err := holder.Exec(ctx, `lock table applied_deliveries in access exclusive mode`); err != nil {
		t.Fatalf("hold applied_deliveries: %v", err)
	}
	tx, _ := beginOn(t, database.Pool)
	if _, err := tx.Exec(ctx, `set local lock_timeout = '2s'`); err != nil {
		t.Fatalf("set the transaction's own lock_timeout: %v", err)
	}
	started := time.Now()
	claimed, err := claimEffect(withDeliveryID(ctx, "parsed-claim-try"), tx, effectRun)
	took := time.Since(started)
	if took >= store.SessionLockTry/4 {
		t.Errorf("the try took %s beside the table's holder, want far under the transaction's own 2s: it waited at its insert's parse outside its bound", took)
	}
	var busy *claimBusy
	if !errors.As(err, &busy) || claimed {
		t.Errorf("the try beside the table's holder answered %t, %v; want *claimBusy", claimed, err)
	}
}

// TestAClaimProbeBoundsEachTryWhileItsInsertIsParsed: a claim probe (waitForClaim) sets each try's
// bound in a round trip of its own, before its insert is parsed. While a migration holds
// applied_deliveries in access exclusive mode past one try, the probe's insert, which its
// connection has never prepared, waits at its parse; each try ends at its bound, so no sample of
// the probe's backend shows a transaction older than storetest.HeldWaitTransactionBound, and the
// probe ends once the table is let go.
func TestAClaimProbeBoundsEachTryWhileItsInsertIsParsed(t *testing.T) {
	// Not parallel: it checks storetest.HeldWaitTransactionBound across a held table.
	database := storetest.Open(t)
	single, pid := storetest.SingleConnectionBackend(t, database)
	samples, err := storetest.HoldTablePastATry(t, database, "applied_deliveries", pid, func() error {
		return waitForClaim(context.Background(), single.Pool, &claimBusy{delivery: "parsed-claim-probe", effect: effectRun})
	})
	if err != nil {
		t.Fatalf("the probe answered %v once applied_deliveries was let go, want nil", err)
	}
	if samples.Longest >= storetest.HeldWaitTransactionBound {
		t.Errorf("a probe try kept its transaction open %v while applied_deliveries was held, want under %v: it waited at its insert's parse outside its bound", samples.Longest, storetest.HeldWaitTransactionBound)
	}
}

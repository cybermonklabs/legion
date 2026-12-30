package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// The full reconcile expires an old pull request debt, then the scheduled authority
// pass applies a revocation parked just as long ago.
func TestAParkedRevocationOlderThanTheBackfillWindowIsAppliedByOneReconcilePass(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const user, issuer, subject = 42, "https://issuer.example", "octocat"
	if _, err := pool.Exec(ctx, `insert into github_connections (issuer, subject, state, github_user_id, github_login, access_token, updated_at)
		values ($1, $2, 'connected', $3, 'octocat', 'gh1:linked-before-the-revocation', clock_timestamp() - make_interval(secs => $4))`,
		issuer, subject, user, (BackfillWindow + 48*time.Hour).Seconds()); err != nil {
		t.Fatal(err)
	}
	revocation := githubAuthorityEnvelope(t, "github_app_authorization", "revoked-past-the-window", map[string]any{
		"action": "revoked", "sender": map[string]any{"id": float64(user), "login": "octocat", "type": "User"}})
	parkAuthorityEnvelope(t, ctx, pool, revocation)
	pull := testID(t)
	oweEnvelope(t, ctx, pool, pull, "notifications.github.acme.widgets.pr.42", `{"kind":"pr"}`, "a refused read")
	if _, err := pool.Exec(ctx, `update delivery_owed_envelopes set owed_since = now() - make_interval(secs => $1)`,
		(BackfillWindow + 24*time.Hour).Seconds()); err != nil {
		t.Fatal(err)
	}

	reconcile := NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor())
	leases, due := deliveryTestLeases(t, pool), time.Now()
	reconcile.leasedPass(ctx, leases, due)
	if owed := owedRows(t, ctx, pool, revocation.SourceEventID); owed != 1 {
		t.Fatalf("full reconcile left %d rows owing the old revocation, want one for the authority pass", owed)
	}
	if owed := owedRows(t, ctx, pool, pull); owed != 0 {
		t.Fatalf("full reconcile left %d rows owing the old pull request, want none", owed)
	}
	reconcile.runPass(ctx, leases, due)

	var state string
	var token bool
	var effects int
	if err := pool.QueryRow(ctx, `select state, access_token is not null,
		(select count(*) from applied_deliveries where delivery_id = $3 and effect = 'github_authority')
		from github_connections where issuer = $1 and subject = $2`, issuer, subject, revocation.SourceEventID).Scan(&state, &token, &effects); err != nil {
		t.Fatal(err)
	}
	if state != "reconnect_required" || token || effects != 1 {
		t.Fatalf("after one reconcile pass the revoked user's connection is %s, holds a token %t, and the revocation has %d applied effects; want reconnect_required with no token and one effect: the revocation parked past BackfillWindow was not applied",
			state, token, effects)
	}
	if owed := owedRows(t, ctx, pool, revocation.SourceEventID); owed != 0 {
		t.Fatalf("after the pass applied it %d rows still owe the revocation, want none", owed)
	}
}

func TestAuthorityReplayWaitsForItsLeaseAndDoesNotTakeTheAppLease(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	revocation := parkARevocationThenLinkAgain(t, ctx, pool, "revocation-at-authority-takeover")
	hold := func(lease string) func() {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1, hashtext($2))`, duty.LeaseNamespace, lease); err != nil {
			t.Fatal(err)
		}
		return func() {
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	hold(deliveryReconcileLease)
	releaseAuthority := hold(DeliveryAuthorityReplayLease)

	reconcile := NewReconcile(pool, nil, events.NewBroker(), NewAttributor())
	leases, due := deliveryTestLeases(t, pool), time.Now()
	reconcile.runPass(ctx, leases, due)
	if owed := owedRows(t, ctx, pool, revocation.SourceEventID); owed != 1 {
		t.Fatalf("the authority holder still has its lease, but the competing pass left %d owed rows, want one", owed)
	}
	if state, token, proofs := revocationConnection(t, ctx, pool, "does-not-link-again"); state != "connected" || !token || proofs != 1 {
		t.Fatalf("while the authority lease is held the competing pass left the link %s with token=%t and %d proofs", state, token, proofs)
	}

	releaseAuthority()
	reconcile.runPass(ctx, leases, due)
	if owed := owedRows(t, ctx, pool, revocation.SourceEventID); owed != 0 {
		t.Fatalf("after the authority lease was released %d rows still owe the revocation, want none", owed)
	}
	requireOnlyTheLinkAfterTheParkStands(t, ctx, pool, "takeover of the authority replay")
}

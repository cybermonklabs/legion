package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// A revocation the intake parked stays owed until it applies, however long ago the intake parked
// it: the expiry of owed envelopes older than BackfillWindow keeps it, and the replay selects it.
// So one reconcile pass ends the user's connection and deletes the revocation's row. An owed pull
// request parked as long ago expires in the same pass, so the pass did run the expiry.
//
// Fails at 12dce21d, where the expiry deletes every owed envelope older than BackfillWindow, the
// revocation included, before the replay, and the replay selects none older than it: the user's
// connection stays connected with its token.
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

	NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)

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
	if owed := owedRows(t, ctx, pool, pull); owed != 0 {
		t.Fatalf("control: after the pass %d rows still owe the pull request parked past BackfillWindow, want none: the pass did not expire it", owed)
	}
}

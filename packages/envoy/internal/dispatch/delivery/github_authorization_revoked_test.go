package delivery

import (
	"context"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func linkedAccountRows(t *testing.T, ctx context.Context, pool *store.Pool) map[string]map[string]any {
	t.Helper()
	rows, err := pool.Query(ctx, `select subject, to_jsonb(c) - 'updated_at' from github_connections c`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	accounts := map[string]map[string]any{}
	for rows.Next() {
		var subject string
		var account map[string]any
		if err := rows.Scan(&subject, &account); err != nil {
			t.Fatal(err)
		}
		accounts[subject] = account
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return accounts
}

func TestARevokedGitHubAuthorizationEndsEachConnectionOfItsUserAndKeepsItsAccountAndRefreshClaim(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for what, statement := range map[string]string{
		"connections": `insert into github_connections (issuer, subject, state, github_user_id, github_login, access_token, refresh_token,
				access_expires_at, refresh_expires_at, connection_generation, token_generation, refresh_claimant, refresh_claim_until)
			select 'https://issuer.example', subject, 'connected', github_user_id, github_login, 'gh1:access', 'gh1:refresh',
				now() + interval '1 hour', now() + interval '1 day', connection_generation, 5, gen_random_uuid(), now() + interval '1 minute'
			from (values ('alice', 10, 'octo-alice', 3), ('alice-work', 10, 'octo-alice', 7), ('bob', 20, 'octo-bob', 2))
				linked (subject, github_user_id, github_login, connection_generation)`,
		"proofs": `insert into github_reader_proofs (issuer, subject, github_user_id, connection_generation, token_generation,
				repository, repository_generation, granted, validated_at)
			select 'https://issuer.example', subject, github_user_id, 3, 5, 'acme/widgets', 0, true, now()
			from (values ('alice', 10), ('alice-work', 10), ('bob', 20)) proved (subject, github_user_id)`,
		"pending links": `insert into github_pending_links (nonce, person, issuer, subject, connection_generation)
			select 'nonce of ' || subject, subject, 'https://issuer.example', subject, 3
			from (values ('alice'), ('alice-work'), ('bob')) started (subject)`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the %s: %v", what, err)
		}
	}
	want := linkedAccountRows(t, ctx, pool)
	for _, subject := range []string{"alice", "alice-work"} {
		account := want[subject]
		account["state"] = "reconnect_required"
		account["access_token"], account["refresh_token"] = nil, nil
		account["connection_generation"] = account["connection_generation"].(float64) + 1
	}

	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	envelopes := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "github_app_authorization", Delivery: "revoked",
		EventID: "event-revoked", TraceID: "trace-revoked", Body: map[string]any{"action": "revoked",
			"sender": map[string]any{"id": float64(10), "login": "octo-alice", "type": "User"}}}, "@legion")
	if len(envelopes) != 1 {
		t.Fatalf("the revocation normalized to %d envelopes, want 1", len(envelopes))
	}
	if handled, err := in.route(ctx, nil, &envelopes[0]); handled || err != nil {
		t.Fatalf("route the revocation: handled=%t error=%v", handled, err)
	}

	if got := linkedAccountRows(t, ctx, pool); !reflect.DeepEqual(got, want) {
		t.Errorf("the connections after the revocation:\n%v\nwant:\n%v", got, want)
	}
	for table, left := range map[string]string{
		"github_reader_proofs": "bob",
		"github_pending_links": "alice alice-work bob",
	} {
		var subjects string
		if err := pool.QueryRow(ctx, `select coalesce(string_agg(subject, ' ' order by subject), '') from `+table).Scan(&subjects); err != nil {
			t.Fatal(err)
		}
		if subjects != left {
			t.Errorf("%s holds the rows of %q after the revocation, want %q", table, subjects, left)
		}
	}
}

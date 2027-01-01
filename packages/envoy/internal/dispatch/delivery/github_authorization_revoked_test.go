package delivery

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/github/githubtest"
)

func TestARevokedGitHubAuthorizationEndsEachConnectionOfItsUserAndKeepsItsAccountAndRefreshClaim(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const issuer = "https://issuer.example"
	for _, linked := range []struct {
		reader github.ReaderKey
		login  string
	}{
		{github.ReaderKey{Issuer: issuer, Subject: "alice", GitHubUserID: 10, ConnectionGeneration: 3, TokenGeneration: 5}, "octo-alice"},
		{github.ReaderKey{Issuer: issuer, Subject: "alice-work", GitHubUserID: 10, ConnectionGeneration: 7, TokenGeneration: 5}, "octo-alice"},
		{github.ReaderKey{Issuer: issuer, Subject: "bob", GitHubUserID: 20, ConnectionGeneration: 2, TokenGeneration: 5}, "octo-bob"},
	} {
		githubtest.SeedRefreshingConnection(t, pool, linked.reader, linked.login)
		atThree := linked.reader
		atThree.ConnectionGeneration = 3
		githubtest.SeedProof(t, pool, atThree, "acme/widgets")
		githubtest.SeedPendingLink(t, pool, atThree)
	}
	want := githubtest.StoredLinks(t, pool)
	for _, subject := range []string{"alice", "alice-work"} {
		account := want.Connections[subject]
		account["state"] = "reconnect_required"
		account["access_token"], account["refresh_token"] = nil, nil
		account["connection_generation"] = account["connection_generation"].(float64) + 1
		delete(want.Proofs, subject)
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

	got := githubtest.StoredLinks(t, pool)
	for _, table := range []struct {
		name      string
		got, left map[string]map[string]any
	}{
		{"github_connections", got.Connections, want.Connections},
		{"github_reader_proofs", got.Proofs, want.Proofs},
		{"github_pending_links", got.PendingLinks, want.PendingLinks},
	} {
		if !reflect.DeepEqual(table.got, table.left) {
			t.Errorf("%s after the revocation:\n%v\nwant:\n%v", table.name, table.got, table.left)
		}
	}
}

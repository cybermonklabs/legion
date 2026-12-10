package store

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
)

// githubLinkLifetime is the link flow's pending bound the router passes, ten minutes.
const githubLinkLifetime = 10 * time.Minute

// A link flow is taken once, by its own person and principal, within its pending bound: another
// person, another principal, a second completion and a flow past its bound take nothing. The one
// completion writes the connection under generation 1 with both tokens sealed for the principal
// and the GitHub account, and a token answer with no expiry (oauth-nonexpiring) keeps none.
func TestGitHubLinkFlowIsTakenOnceByItsOwnPrincipalWithinItsBound(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	connections := NewGitHubConnections(database.Pool, testSigningKey)
	alice := auth.Principal{Issuer: "https://issuer.example", Subject: "alice"}
	if err := connections.StartLink(t.Context(), "nonce-1", "alice@example.com", alice, githubLinkLifetime); err != nil {
		t.Fatal(err)
	}
	for name, taker := range map[string]struct {
		person    string
		principal auth.Principal
	}{
		"another person":              {"bob@example.com", alice},
		"the address's other subject": {"alice@example.com", auth.Principal{Issuer: alice.Issuer, Subject: "alice-2"}},
		"another issuer":              {"alice@example.com", auth.Principal{Issuer: "https://other.example", Subject: "alice"}},
	} {
		if _, err := connections.ClaimLink(t.Context(), "nonce-1", taker.person, taker.principal, githubLinkLifetime); !errors.Is(err, ErrGitHubLinkNotPending) {
			t.Errorf("%s took alice's flow: %v", name, err)
		}
	}
	claim, err := connections.ClaimLink(t.Context(), "nonce-1", "alice@example.com", alice, githubLinkLifetime)
	if err != nil || claim.ConnectionGeneration != 0 || claim.ClaimedAt.IsZero() {
		t.Fatalf("alice's own completion: %+v, %v", claim, err)
	}
	if _, err := connections.ClaimLink(t.Context(), "nonce-1", "alice@example.com", alice, githubLinkLifetime); !errors.Is(err, ErrGitHubLinkNotPending) {
		t.Errorf("a second completion of the flow: %v, want ErrGitHubLinkNotPending", err)
	}
	user := githuboauth.User{ID: 7100001, Login: "octo-alice"}
	if err := connections.CompleteLink(t.Context(), claim, user, githuboauth.Tokens{AccessToken: "throwaway_access_not_a_secret"}, nil); err != nil {
		t.Fatalf("the completion: %v", err)
	}
	linked, err := connections.Get(t.Context(), alice)
	if err != nil || linked.State != "connected" || linked.GitHubUserID != user.ID || linked.Login != user.Login ||
		linked.ConnectionGeneration != 1 || !linked.AccessExpiresAt.IsZero() || !linked.RefreshExpiresAt.IsZero() {
		t.Fatalf("the completion wrote %+v, %v", linked, err)
	}
	if token, err := connections.AccessToken(t.Context(), linked); err != nil || token != "throwaway_access_not_a_secret" {
		t.Errorf("the linked access token: %v", err)
	}
	var pending int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from github_pending_links`).Scan(&pending); err != nil || pending != 0 {
		t.Errorf("pending flows after the completion: %d, %v", pending, err)
	}

	if err := connections.StartLink(t.Context(), "nonce-2", "alice@example.com", alice, githubLinkLifetime); err != nil {
		t.Fatal(err)
	}
	githubAuthorityExec(t, database, `update github_pending_links set created_at = now() - interval '11 minutes' where nonce = 'nonce-2'`)
	if _, err := connections.ClaimLink(t.Context(), "nonce-2", "alice@example.com", alice, githubLinkLifetime); !errors.Is(err, ErrGitHubLinkNotPending) {
		t.Errorf("a flow past its ten minutes: %v, want ErrGitHubLinkNotPending", err)
	}
	// The next start drops the lapsed flow.
	if err := connections.StartLink(t.Context(), "nonce-3", "alice@example.com", alice, githubLinkLifetime); err != nil {
		t.Fatal(err)
	}
	var lapsed int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from github_pending_links where nonce = 'nonce-2'`).Scan(&lapsed); err != nil || lapsed != 0 {
		t.Errorf("the lapsed flow after the next start: %d, %v", lapsed, err)
	}
}

// A completion that took its flow before an unlink, or before its principal's connection
// generation moved, writes nothing: the unlink deleted its flow, or the generation it started from
// no longer stands. The connection stays as the unlink left it, and the expiring pair a completion
// that does stand writes keeps both lifetimes from the claim's time.
func TestGitHubLinkCompletionLosesToAnUnlinkOrAMovedGeneration(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	connections := NewGitHubConnections(database.Pool, testSigningKey)
	alice := auth.Principal{Issuer: "https://issuer.example", Subject: "alice"}
	user := githuboauth.User{ID: 7100001, Login: "octo-alice"}
	tokens := githuboauth.Tokens{AccessToken: "throwaway_access_not_a_secret", RefreshToken: "throwaway_refresh_not_a_secret",
		AccessExpiresIn: 8 * time.Hour, RefreshExpiresIn: 184 * 24 * time.Hour}
	take := func(nonce string) GitHubLinkClaim {
		t.Helper()
		if err := connections.StartLink(t.Context(), nonce, "alice@example.com", alice, githubLinkLifetime); err != nil {
			t.Fatal(err)
		}
		claim, err := connections.ClaimLink(t.Context(), nonce, "alice@example.com", alice, githubLinkLifetime)
		if err != nil {
			t.Fatal(err)
		}
		return claim
	}

	// A never-linked principal's unlink moves no connection, and still ends the flow in flight.
	held := take("held")
	if ended, err := connections.Unlink(t.Context(), alice, nil); err != nil || ended.State != "unlinked" || ended.ConnectionGeneration != 0 {
		t.Fatalf("the unlink: %+v, %v", ended, err)
	}
	if err := connections.CompleteLink(t.Context(), held, user, tokens, nil); !errors.Is(err, ErrGitHubLinkEnded) {
		t.Fatalf("a completion after the unlink: %v, want ErrGitHubLinkEnded", err)
	}
	if after, err := connections.Get(t.Context(), alice); err != nil || after.State != "unlinked" {
		t.Fatalf("the connection after the defeated completion: %+v, %v", after, err)
	}

	first := take("first")
	if err := connections.CompleteLink(t.Context(), first, user, tokens, nil); err != nil {
		t.Fatal(err)
	}
	linked, err := connections.Get(t.Context(), alice)
	if err != nil {
		t.Fatal(err)
	}
	if !linked.AccessExpiresAt.Equal(first.ClaimedAt.Add(tokens.AccessExpiresIn)) || !linked.RefreshExpiresAt.Equal(first.ClaimedAt.Add(tokens.RefreshExpiresIn)) {
		t.Errorf("the expiries %v and %v, want 8 hours and 184 days after the claim at %v", linked.AccessExpiresAt, linked.RefreshExpiresAt, first.ClaimedAt)
	}
	// A relink flow started at generation 1, overtaken by an unlink that moves it to 2.
	relink := take("relink")
	if relink.ConnectionGeneration != 1 {
		t.Fatalf("the relink started from generation %d, want 1", relink.ConnectionGeneration)
	}
	githubAuthorityExec(t, database, `update github_connections set connection_generation = connection_generation + 1 where subject = 'alice'`)
	if err := connections.CompleteLink(t.Context(), relink, user, tokens, nil); !errors.Is(err, ErrGitHubLinkEnded) {
		t.Fatalf("a completion whose generation moved: %v, want ErrGitHubLinkEnded", err)
	}
	if after, err := connections.Get(t.Context(), alice); err != nil || after.ConnectionGeneration != 2 || after.TokenGeneration != linked.TokenGeneration {
		t.Fatalf("the connection after the defeated relink: %+v, %v", after, err)
	}
}

// A relink revokes at GitHub the access token of the connection it replaces, opened for the GitHub
// account it was sealed for, and never the pair it writes: a relink from one GitHub account to
// another revokes the first account's token, and a relink under that same other account then
// revokes the token it held.
func TestAGitHubRelinkRevokesTheTokenItReplacesUnderTheAccountItWasSealedFor(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	connections := NewGitHubConnections(database.Pool, testSigningKey)
	alice := auth.Principal{Issuer: "https://issuer.example", Subject: "alice"}
	link := func(nonce string, user githuboauth.User, access string, provider GitHubProvider) {
		t.Helper()
		if err := connections.StartLink(t.Context(), nonce, "alice@example.com", alice, githubLinkLifetime); err != nil {
			t.Fatal(err)
		}
		claim, err := connections.ClaimLink(t.Context(), nonce, "alice@example.com", alice, githubLinkLifetime)
		if err != nil {
			t.Fatal(err)
		}
		tokens := githuboauth.Tokens{AccessToken: access, RefreshToken: access + "_refresh"}
		if err := connections.CompleteLink(t.Context(), claim, user, tokens, provider); err != nil {
			t.Fatalf("the link %s to %s: %v", nonce, user.Login, err)
		}
	}
	first := githuboauth.User{ID: 7100001, Login: "octo-alice"}
	other := githuboauth.User{ID: 7100002, Login: "octo-alice-work"}
	link("first", first, "first_access_not_a_secret", nil)
	provider := &heldProvider{}

	link("to-other", other, "second_access_not_a_secret", provider)
	if _, revoked := provider.seen(); !slices.Equal(revoked, []string{"first_access_not_a_secret"}) {
		t.Fatalf("the relink to another GitHub account revoked %q, want the first account's access token once", revoked)
	}

	link("again", other, "third_access_not_a_secret", provider)
	if _, revoked := provider.seen(); !slices.Equal(revoked, []string{"first_access_not_a_secret", "second_access_not_a_secret"}) {
		t.Errorf("the relink under the same GitHub account revoked %q, want the second access token next", revoked)
	}
}

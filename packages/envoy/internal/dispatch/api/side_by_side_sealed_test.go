//go:build testhooks

package api

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The run opens the GitHub tokens a world's server stores with the key the world names, as the server
// would: for the connection and the kind each was sealed for, and no other.
func TestTheWorldsKeyOpensTheGitHubTokensItsServerSeals(t *testing.T) {
	t.Parallel()
	ctx, database := t.Context(), storetest.Open(t)
	seedPeople(t, database, drivePerson)
	connections, nonce := store.NewGitHubConnections(database.Pool, testSigningKey), uuid.NewString()
	if err := connections.StartLink(ctx, nonce, drivePerson, drivePrincipal, time.Hour); err != nil {
		t.Fatal(err)
	}
	claim, err := connections.ClaimLink(ctx, nonce, drivePerson, drivePrincipal, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := connections.CompleteLink(ctx, claim, githuboauth.User{ID: 7001, Login: "ada-on-github"},
		githuboauth.Tokens{AccessToken: "an access token", RefreshToken: "a refresh token", AccessExpiresIn: time.Hour, RefreshExpiresIn: time.Hour}, nil); err != nil {
		t.Fatal(err)
	}
	var of sidebyside.GitHubConnection
	var access, refresh string
	if err := database.Pool.QueryRow(ctx, `select issuer, subject, github_user_id::text, access_token, refresh_token from github_connections`).
		Scan(&of.Issuer, &of.Subject, &of.UserID, &access, &refresh); err != nil {
		t.Fatalf("read the stored connection: %v", err)
	}
	for _, stored := range []struct{ kind, sealed, holds string }{{"access", access, "an access token"}, {"refresh", refresh, "a refresh token"}} {
		if token, err := sidebyside.OpenGitHubToken(sideBySideTokenKey(), stored.kind, of, stored.sealed); err != nil || token != stored.holds {
			t.Errorf("the stored %s token opens as %q (%v), want %q", stored.kind, token, err, stored.holds)
		}
	}
	if token, err := sidebyside.OpenGitHubToken(sideBySideTokenKey(), "access", of, refresh); err == nil {
		t.Errorf("the refresh token opens as an access token, %q", token)
	}
}

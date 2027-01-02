package github

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// TestAnUnlinkRevokesTheTokenThatARefreshStoresWhileItWaits disconnects an account whose token a refresh is storing. GitHub has to
// be asked to revoke the token that the disconnect ended, which is the new one. The old one would leave the new one alive.
func TestAnUnlinkRevokesTheTokenThatARefreshStoresWhileItWaits(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	connections, reader := linkedReader(t, database)
	ctx := testwait.Context(t)
	refreshed, _ := connections.sealTokens(connectionOwner(reader.Key), githuboauth.Tokens{AccessToken: "refreshed_access"})
	refresh, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer refresh.Rollback(context.WithoutCancel(ctx))
	if _, err := refresh.Exec(ctx, `update github_connections set access_token = $1, token_generation = token_generation + 1`, refreshed); err != nil {
		t.Fatalf("store the refreshed token: %v", err)
	}
	provider, ended := &heldProvider{}, make(chan error, 1)
	go func() {
		_, err := connections.Unlink(ctx, database.Pool, auth.Principal{Issuer: reader.Key.Issuer, Subject: reader.Key.Subject}, provider)
		ended <- err
	}()
	testwait.Eventually(t, "the disconnect to wait for the refresh", func() bool {
		var waiting int
		if err := database.Pool.QueryRow(ctx, lockwaittest.CountWaiting).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting == 1
	})
	if err := refresh.Commit(ctx); err != nil {
		t.Fatalf("commit the refreshed token: %v", err)
	}
	if err := testwait.Receive(t, "the disconnect to be answered", ended); err != nil {
		t.Fatalf("disconnect: %v", err)
	}
	if _, revoked := provider.seen(); !slices.Equal(revoked, []string{"refreshed_access"}) {
		t.Errorf("the disconnect had GitHub revoke %q, want the refreshed token that it ended", revoked)
	}
}

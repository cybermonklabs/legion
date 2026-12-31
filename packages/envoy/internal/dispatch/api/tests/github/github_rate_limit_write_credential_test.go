//go:build testhooks

package github_test

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The record of GitHub's rate limit commits before the deploy that met the limit is written. A
// deploy whose sign-in has ended by then is refused with nothing stored, so its Idempotency-Key
// must stay free: the person's next sign-in sends the same deploy under it.
//
// Control: a record that keeps the request's ordinary before-commit steps marks the key
// committed, and the repeat is answered 409 KEY_COMMITTED for a deploy nobody stored.
func TestADeployRefusedAfterAGitHubRateLimitLeavesItsKeyFree(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	asked, release := make(chan struct{}), make(chan struct{})
	var reads atomic.Int64
	options := testserver.ResultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main", nil, apitest.GitHubRoute{
		Pattern: "GET /repos/" + repo + "/commits/" + apitest.HeadCommit,
		Handler: func(w http.ResponseWriter, _ *http.Request) {
			if reads.Add(1) > 1 {
				fmt.Fprintf(w, `{"sha":%q}`, apitest.HeadCommit)
				return
			}
			close(asked)
			select {
			case <-release:
				apitest.DiscoveryRateLimited.Write(w)
			case <-t.Context().Done():
			}
		},
	})
	database, fake := storetest.Open(t), clocktest.New(time.Now())
	sessions, cache := peoplestore.NewPgSessionStore(database.Pool), identity.NewCache(fake)
	options.Store, options.Clock, options.IdentityCache = database, fake, cache
	options.Identity = identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: sessions, Cache: cache}
	handler, _, _ := testserver.NewTestServer(t, options)
	deployUnderANewSignIn := func() *http.Request {
		request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/deploys", apitest.DeployBody("renderer", apitest.HeadCommit), "")
		request.Header = apitest.SeedCheckCookie(t, database)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(contracts.IdempotencyKeyHeader, "rate-limited-deploy")
		return request
	}
	const deploys = `select count(*) from deploys`

	answer := apitest.StartResultRequest(handler, deployUnderANewSignIn())
	testwait.Receive(t, "GitHub's held read of the deploy's commit", asked)
	if err := sessions.RevokeSessions(t.Context(), apitest.CheckPerson); err != nil {
		t.Fatalf("end the sign-in: %v", err)
	}
	fake.Advance(apitest.RevokedWithin)
	close(release)
	refused := testwait.Receive(t, "the deploy after GitHub's rate limit", answer)
	if wait := ratelimittest.RecordedWait(t, database, githubapp.InstallationScope(apitest.StandInInstallation)); wait != apitest.RateLimitWait {
		t.Errorf("the deploy's GitHub read recorded a rate limit of %s, want GitHub's %s", wait, apitest.RateLimitWait)
	}
	if refused.Code != http.StatusUnauthorized || apitest.ResponseCode(t, refused) != "NO_IDENTITY" {
		t.Errorf("the deploy whose sign-in ended during its GitHub read: %d %s, want 401 NO_IDENTITY", refused.Code, refused.Body)
	}
	if stored := apitest.CountRows(t, database, deploys); stored != 0 {
		t.Errorf("the refused deploy stored %d rows, want none", stored)
	}

	ratelimittest.PassLimits(t, database)
	again := apitest.ServedBy(handler, deployUnderANewSignIn())
	if stored := apitest.CountRows(t, database, deploys); again.Code != http.StatusCreated || stored != 1 {
		t.Errorf("the same deploy under its key and a new sign-in: %d %s with %d rows stored, want 201 and one", again.Code, again.Body, stored)
	}
}

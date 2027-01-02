//go:build testhooks

package github_test

import (
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/github"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestGitHubAccountAnswersTheSameInEachStateOfRowSecurity reads the linked GitHub account at a browser sign-in, which the
// drives of TestAllPublicDeploymentUnchanged don't have. In each state of row security each person gets their own account at
// both addresses, in the role of requests. With the full member's row hidden from that role, their account reads as unlinked.
func TestGitHubAccountAnswersTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const issuer, full, limited = "https://issuer.example", "alice", "carol@example.com"
	accounts := map[string]int64{full: 10, limited: 20}
	people := &signInRecordingIdentity{principals: map[string]auth.Principal{
		full:    {Issuer: issuer, Subject: "full-subject"},
		limited: {Issuer: issuer, Subject: "limited-subject"},
	}}
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Identity: people, Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules),
	})
	people.header = apitest.HeaderIdentity(database)
	for person, id := range accounts {
		testserver.SeedMember(t, database, deps, person, "full", "")
		apitest.SeedExec(t, database, person+"'s connection", `insert into github_connections
			(issuer, subject, state, github_user_id, github_login, access_token) values ($1, $2, 'connected', $3, $4, 'gh1:never-opened')`,
			issuer, people.principals[person].Subject, id, "login-"+strconv.FormatInt(id, 10))
	}
	account := func(path, person string) github.GitHubAccountStatusForTest {
		t.Helper()
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, person)
		apitest.RequireTaken(t, person+" at "+path, answer, http.StatusOK)
		return apitest.DecodeBody[github.GitHubAccountStatusForTest](t, answer)
	}
	addresses := []string{"/api/v2/me/github-account", "/api/v1/me/github-account"}
	limit := func() { testserver.SeedMember(t, database, deps, limited, "restricted", "") }
	testserver.InEachRowSecurityState(t, database, &roles, limit, func(state testserver.RowSecurityState) {
		for _, path := range addresses {
			state.RequireRole(t, path, func() {
				for person, id := range accounts {
					if got := account(path, person); got.State != "connected" || got.GitHubUserID == nil || *got.GitHubUserID != strconv.FormatInt(id, 10) {
						t.Errorf("while %s, %s at %s: %+v, want their own account %d", state.Name, person, path, got, id)
					}
				}
			})
		}
	})
	storetest.HideFromRequests(t, database, "github_connections", `subject = 'full-subject'`)
	for _, path := range addresses {
		if got := account(path, full); got.State != github.GithubAccountUnlinkedForTest {
			t.Errorf("%s with the row hidden from the role of requests: %+v, want %s", path, got, github.GithubAccountUnlinkedForTest)
		}
	}
}

//go:build testhooks

package github_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/github"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
)

type recordedSignIn struct {
	person   string
	underKey bool
}

type signInRecordingIdentity struct {
	header     identity.HeaderIdentity
	principals map[string]auth.Principal
	mu         sync.Mutex
	signIns    []recordedSignIn
}

func (i *signInRecordingIdentity) Login(r *http.Request) (string, error) {
	_, underKey := r.Context().Value(core.RequestKeyClaimKeyForTest{}).(core.RequestKeyClaimForTest)
	person, err := i.header.Login(r)
	i.mu.Lock()
	defer i.mu.Unlock()
	i.signIns = append(i.signIns, recordedSignIn{person: person, underKey: underKey})
	return person, err
}

func (i *signInRecordingIdentity) Principal(_ *http.Request, email string) (auth.Principal, bool, error) {
	principal, found := i.principals[email]
	return principal, found, nil
}

func (i *signInRecordingIdentity) Taken() []recordedSignIn {
	i.mu.Lock()
	defer i.mu.Unlock()
	taken := i.signIns
	i.signIns = nil
	return taken
}

var _ identity.PrincipalIdentity = (*signInRecordingIdentity)(nil)

func TestGitHubAccountKeyedDisconnectSignsInBeforeItsKeyAndEndsOnlyItsOwnPrincipalsConnection(t *testing.T) {
	t.Parallel()
	const issuer = "https://issuer.example"
	people := &signInRecordingIdentity{principals: map[string]auth.Principal{
		"alice": {Issuer: issuer, Subject: "alice-subject"},
		"bob":   {Issuer: issuer, Subject: "bob-subject"},
	}}
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Identity: people})
	people.header = apitest.HeaderIdentity(database)
	for person, id := range map[string]int64{"alice": 10, "bob": 20} {
		apitest.SeedExec(t, database, person+"'s connection", `insert into github_connections
			(issuer, subject, state, github_user_id, github_login, access_token) values ($1, $2, 'connected', $3, $4, 'gh1:never-opened')`,
			issuer, people.principals[person].Subject, id, person+"-gh")
	}
	const v1, v2 = "/api/v1/me/github-account", "/api/v2/me/github-account"
	account := func(what string, response *httptest.ResponseRecorder, state, generation string) {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s, want 200", what, response.Code, response.Body.String())
		}
		if got := apitest.DecodeBody[github.GitHubAccountStatusForTest](t, response); got.State != state || got.ConnectionGeneration != generation {
			t.Fatalf("%s: %s, want state %s at connection generation %s", what, response.Body.String(), state, generation)
		}
	}
	signedIn := func(what string, want ...recordedSignIn) {
		t.Helper()
		if got := people.Taken(); !slices.Equal(got, want) {
			t.Fatalf("%s signed in %+v, want %+v: once a request, before its key is claimed", what, got, want)
		}
	}

	first := apitest.KeyedRequest(t, handler, http.MethodDelete, v2, nil, "alice", "disconnect-1")
	account("alice's keyed disconnect", first, github.GithubAccountUnlinkedForTest, "2")
	signedIn("alice's keyed disconnect", recordedSignIn{person: "alice"})

	machine := apitest.NewDispatchRequest(t, http.MethodDelete, v2, nil, "bob")
	machine.Header.Set("Authorization", "Bearer agent-token")
	machine.Header.Set(contracts.IdempotencyKeyHeader, "disconnect-2")
	refused := httptest.NewRecorder()
	handler.ServeHTTP(refused, machine)
	if refused.Code != http.StatusForbidden || apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Code != apicode.BrowserSignInRequired.Name() {
		t.Fatalf("a machine credential beside bob's person: %d %s, want 403 %s",
			refused.Code, refused.Body.String(), apicode.BrowserSignInRequired.Name())
	}
	signedIn("a machine credential beside bob's person")

	bobs := apitest.DispatchRequest(t, handler, http.MethodGet, v2, nil, "bob")
	account("bob's read after alice's disconnect and the machine credential", bobs, "connected", "1")
	if got := apitest.DecodeBody[github.GitHubAccountStatusForTest](t, bobs); got.GitHubUserID == nil || *got.GitHubUserID != "20" {
		t.Fatalf("bob's read after alice's disconnect and the machine credential: %s, want his own GitHub account 20", bobs.Body.String())
	}
	signedIn("bob's read", recordedSignIn{person: "bob"})

	repeat := apitest.KeyedRequest(t, handler, http.MethodDelete, v2, nil, "alice", "disconnect-1")
	if repeat.Code != http.StatusOK || !apitest.Replayed(repeat) || repeat.Body.String() != first.Body.String() {
		t.Fatalf("alice's repeat under her key: %d replayed=%t %s, want her first answer %s replayed",
			repeat.Code, apitest.Replayed(repeat), repeat.Body.String(), first.Body.String())
	}
	signedIn("alice's repeat under her key", recordedSignIn{person: "alice"})

	account("bob's unkeyed /api/v1 disconnect", apitest.DispatchRequest(t, handler, http.MethodDelete, v1, nil, "bob"), github.GithubAccountUnlinkedForTest, "2")
	signedIn("bob's unkeyed disconnect", recordedSignIn{person: "bob"})
}

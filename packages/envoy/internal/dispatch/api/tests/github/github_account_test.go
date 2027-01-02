//go:build testhooks

package github_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/me"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/github"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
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
	const path = "/api/v2/me/github-account"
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

	first := apitest.KeyedRequest(t, handler, http.MethodDelete, path, nil, "alice", "disconnect-1")
	account("alice's keyed disconnect", first, github.GithubAccountUnlinkedForTest, "2")
	signedIn("alice's keyed disconnect", recordedSignIn{person: "alice"})

	machine := apitest.NewDispatchRequest(t, http.MethodDelete, path, nil, "bob")
	machine.Header.Set("Authorization", "Bearer agent-token")
	machine.Header.Set(contracts.IdempotencyKeyHeader, "disconnect-2")
	refused := httptest.NewRecorder()
	handler.ServeHTTP(refused, machine)
	if refused.Code != http.StatusForbidden || apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Code != apicode.BrowserSignInRequired.Name() {
		t.Fatalf("a machine credential beside bob's person: %d %s, want 403 %s",
			refused.Code, refused.Body.String(), apicode.BrowserSignInRequired.Name())
	}
	signedIn("a machine credential beside bob's person")

	bobs := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
	account("bob's read after alice's disconnect and the machine credential", bobs, "connected", "1")
	if got := apitest.DecodeBody[github.GitHubAccountStatusForTest](t, bobs); got.GitHubUserID == nil || *got.GitHubUserID != "20" {
		t.Fatalf("bob's read after alice's disconnect and the machine credential: %s, want his own GitHub account 20", bobs.Body.String())
	}
	signedIn("bob's read", recordedSignIn{person: "bob"})

	repeat := apitest.KeyedRequest(t, handler, http.MethodDelete, path, nil, "alice", "disconnect-1")
	if repeat.Code != http.StatusOK || !apitest.Replayed(repeat) || repeat.Body.String() != first.Body.String() {
		t.Fatalf("alice's repeat under her key: %d replayed=%t %s, want her first answer %s replayed",
			repeat.Code, apitest.Replayed(repeat), repeat.Body.String(), first.Body.String())
	}
	signedIn("alice's repeat under her key", recordedSignIn{person: "alice"})

	account("bob's unkeyed disconnect", apitest.DispatchRequest(t, handler, http.MethodDelete, path, nil, "bob"), github.GithubAccountUnlinkedForTest, "2")
	signedIn("bob's unkeyed disconnect", recordedSignIn{person: "bob"})
}

func TestTheLinkOfAGitHubAccountEndsAtTheOwnEntryOfItsPerson(t *testing.T) {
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
	const path = "/api/v2/me"
	entry := func(what string, response *httptest.ResponseRecorder, want *me.GitHubAccountStatus) {
		t.Helper()
		who := apitest.DecodeBody[me.MeV2](t, response)
		left := []string{}
		if want == nil {
			left = []string{"github_account"}
		}
		if response.Code != http.StatusOK || !reflect.DeepEqual(who.GitHubAccount, want) || !slices.Equal(who.LeftOut, left) || who.LeftOut == nil {
			t.Errorf("%s: %d %s, want the account %+v and left_out %v", what, response.Code, response.Body, want, left)
		}
	}
	linked := func(id, login string) *me.GitHubAccountStatus {
		return &me.GitHubAccountStatus{State: "connected", GitHubUserID: &id, GitHubLogin: &login, ConnectionGeneration: "1"}
	}
	read := func(person string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, person)
	}
	entry("alice's entry", read("alice"), linked("10", "alice-gh"))
	entry("the entry of a person with no verified sign-in", read("carol"), nil)
	entry("the entry of a token", apitest.AgentRequest(t, handler, http.MethodGet, path, nil, "agent-token"), nil)

	for what, body := range map[string]map[string]any{
		"no member": {}, "a member that is none of the entry's": {"github_login": nil},
		"an account": {"github_account": map[string]any{}}, "another member beside it": {"github_account": nil, "approval_mode": "ask"}, "a text": {"github_account": "unlinked"},
	} {
		if refused := apitest.DispatchRequest(t, handler, http.MethodPatch, path, body, "alice"); refused.Code != http.StatusBadRequest ||
			apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Code != apicode.InvalidInput.Name() {
			t.Errorf("a body with %s: %d %s, want 400 %s", what, refused.Code, refused.Body, apicode.InvalidInput.Name())
		}
	}
	end := map[string]any{"github_account": nil}
	apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodPatch, path, end, "carol"), http.StatusForbidden, apicode.BrowserSignInRequired.Name())
	apitest.RequireRefused(t, apitest.AgentRequest(t, handler, http.MethodPatch, path, end, "agent-token"), http.StatusForbidden, apicode.BrowserSignInRequired.Name())
	entry("alice's entry after the refused requests", read("alice"), linked("10", "alice-gh"))

	unlinked := &me.GitHubAccountStatus{State: github.GithubAccountUnlinkedForTest, ConnectionGeneration: "2"}
	first := apitest.KeyedRequest(t, handler, http.MethodPatch, path, end, "alice", "unlink-1")
	entry("alice's change", first, unlinked)
	repeat := apitest.KeyedRequest(t, handler, http.MethodPatch, path, end, "alice", "unlink-1")
	if !apitest.Replayed(repeat) || repeat.Body.String() != first.Body.String() {
		t.Errorf("alice's repeat under her key: replayed=%t %s, want %s replayed", apitest.Replayed(repeat), repeat.Body, first.Body)
	}
	entry("alice's entry after it", read("alice"), unlinked)
	entry("bob's entry after alice's change", read("bob"), linked("20", "bob-gh"))
}

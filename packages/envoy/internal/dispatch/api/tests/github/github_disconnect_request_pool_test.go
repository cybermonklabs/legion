//go:build testhooks

package github_test

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/github"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestADisconnectedGitHubAccountAnswersTheSameInEachStateOfRowSecurity disconnects the GitHub account of a full member and of
// one who is limited in two of the three states, beside a request pool. Each time the person's tokens, proofs and started
// links go, and the other person's stay. A request may only read the columns of the answer here, so the token is read and the
// connection is emptied under the owner rule of the route. With the row hidden from the role of requests the account is
// still disconnected, and the answer, which that role reads, doesn't find it.
func TestADisconnectedGitHubAccountAnswersTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const issuer, full, limited = "https://issuer.example", "alice", "carol@example.com"
	const route, path = "DELETE /api/v2/me/github-account", "/api/v2/me/github-account"
	people := &signInRecordingIdentity{principals: map[string]auth.Principal{
		full:    {Issuer: issuer, Subject: "full-subject"},
		limited: {Issuer: issuer, Subject: "limited-subject"},
	}}
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	tracer := &testserver.PoolTracer{}
	_, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Identity: people, Tracer: tracer, Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules),
	})
	people.header = apitest.HeaderIdentity(database)
	handler := tracer.HandlersOf(t, served, roles.Load, route)
	for _, person := range []string{full, limited} {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	apitest.SeedExec(t, database, "leave requests the columns of the answer", `revoke all on github_connections from dispatch_app;
		grant select (issuer, subject, state, github_user_id, github_login, connection_generation, token_generation, access_expires_at, refresh_expires_at)
			on github_connections to dispatch_app`)
	link := func() {
		t.Helper()
		apitest.SeedExec(t, database, "link both accounts", `
			delete from github_connections;
			delete from github_pending_links;
			delete from github_reader_proofs;
			insert into github_connections (issuer, subject, state, github_user_id, github_login, access_token, refresh_token)
				select '`+issuer+`', subject, 'connected', 10, subject || '-login', 'gh1:never-opened', 'gh1:never-opened' from unnest(array['full-subject', 'limited-subject']) subject;
			insert into github_pending_links (nonce, person, issuer, subject, connection_generation)
				select subject || '-nonce', subject, issuer, subject, connection_generation from github_connections;
			insert into github_reader_proofs
				select issuer, subject, github_user_id, connection_generation, token_generation, 'acme/widgets', 0, true, now() from github_connections`)
	}
	left := func(subject string) int64 {
		return apitest.CountRows(t, database, `select (select count(*) from github_connections where subject = $1 and access_token is not null and refresh_token is not null)
			+ (select count(*) from github_pending_links where subject = $1) + (select count(*) from github_reader_proofs where subject = $1)`, subject)
	}
	disconnects := 0
	disconnect := func(person, generation string) {
		t.Helper()
		disconnects++
		key := fmt.Sprintf("disconnect-%d", disconnects)
		answer := apitest.KeyedRequest(t, handler, http.MethodDelete, path, nil, person, key)
		apitest.RequireTaken(t, person+" disconnects", answer, http.StatusOK)
		if marked := apitest.CountRows(t, database, `select count(*) from request_keys where login = $1 and idempotency_key = $2 and committed_at is not null`, person, key); marked != 1 {
			t.Errorf("%s's disconnect left %d keys marked as committed, want one", person, marked)
		}
		apitest.RequireAnswerAgain(t, person+"'s repeated disconnect", answer, apitest.KeyedRequest(t, handler, http.MethodDelete, path, nil, person, key))
		got := apitest.DecodeBody[github.GitHubAccountStatusForTest](t, answer)
		if got.State != github.GithubAccountUnlinkedForTest || got.ConnectionGeneration != generation || got.GitHubUserID != nil || got.GitHubLogin != nil {
			t.Errorf("%s disconnects: %s, want %s at generation %s", person, answer.Body, github.GithubAccountUnlinkedForTest, generation)
		}
	}
	limit := func() { testserver.SeedMember(t, database, deps, limited, "restricted", "") }
	testserver.InEachRowSecurityState(t, database, &roles, limit, func(state testserver.RowSecurityState) {
		for person, other := range map[string]string{full: limited, limited: full} {
			link()
			tracer.Take()
			state.RequireRole(t, route+" as "+person, func() { disconnect(person, "2") })
			tracer.RequireHandlersOnRequests(t, route+" as "+person+" while "+state.Name)
			if own, others := left(people.principals[person].Subject), left(people.principals[other].Subject); own != 0 || others != 3 {
				t.Errorf("while %s, %s's disconnect left %d of their own rows with a secret and %d of the other person's, want 0 and 3", state.Name, person, own, others)
			}
		}
	})
	own, onRequests := testserver.BothForms(t, served, route)
	calls := func(form http.Handler) int64 {
		t.Helper()
		link()
		answer, calls := tracer.CallsOf(form, apitest.NewDispatchRequest(t, http.MethodDelete, path, nil, full))
		apitest.RequireTaken(t, "disconnect", answer, http.StatusOK)
		return calls
	}
	calls(own)
	calls(onRequests)
	if before, now := calls(own), calls(onRequests); before == 0 || now > before+1 {
		t.Errorf("%s takes %d calls on the request pool and %d on the server's own, want one more at most", route, now, before)
	}
	link()
	storetest.HideFromRequests(t, database, "github_connections", `subject = 'full-subject'`)
	disconnect(full, "0")
	if own := left("full-subject"); own != 0 {
		t.Errorf("with the connection hidden from the role of requests, the disconnect left %d rows with a secret, want none", own)
	}
}

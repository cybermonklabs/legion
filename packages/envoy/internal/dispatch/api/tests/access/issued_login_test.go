//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

type loginRig struct {
	*testserver.BrokerTokenRig
	account string
}

func newLoginRig(t *testing.T) loginRig {
	t.Helper()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Oidc: issuer.Verifier(t), AccessAccounts: []core.ServiceSubject{{Subject: apitest.ServiceTokenSubject}},
	})
	testserver.SeedSessionProjects(t, rig.Database, apitest.BrokerTestProject, "OTHER")
	return loginRig{BrokerTokenRig: rig, account: issuer.MintMethod(t, apitest.ServiceTokenAudience)}
}

func (r loginRig) record(t *testing.T, what string, login any, status int, code apicode.Code) {
	t.Helper()
	apitest.WantAccess(t, what, apitest.AgentRequest(t, r.Handler, http.MethodPost, cipheroauth.IssuedLoginPath, login, r.account), status, code)
}

func (r loginRig) row(t *testing.T, session string) (content, version string) {
	t.Helper()
	if err := r.Database.Pool.QueryRow(t.Context(), `select replace((to_jsonb(s) - 'id' - 'first_at')::text, s.id, 'the session'), s.xmin::text from agent_sessions s where id = $1`, session).Scan(&content, &version); err != nil {
		t.Fatalf("read the row of %s: %v", session, err)
	}
	return content, version
}

func (r loginRig) persons(t *testing.T, session string) string {
	t.Helper()
	var logins string
	if err := r.Database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(login, ', '), '') from session_owners where session_id = $1`, session).Scan(&logins); err != nil {
		t.Fatalf("read whose session %s is: %v", session, err)
	}
	return logins
}

// TestARecordedLoginIsTheUseThatItsFirstRequestStores gives Dispatch a login before the agent's first request under it, and
// reads the same row and person as the ones that a first request alone leaves. Neither that request nor the same login again
// changes them.
func TestARecordedLoginIsTheUseThatItsFirstRequestStores(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, "limited@example.com", "restricted", "OTHER")
	both := []string{apitest.BrokerTestProject, "OTHER"}
	for _, tc := range []struct {
		name  string
		login cipheroauth.IssuedLogin
	}{
		{"a person's agent with one project", cipheroauth.IssuedLogin{Person: "alice", Projects: []string{"OTHER"}, ProjectScope: cipheroauth.ProjectScopeNamed}},
		{"a person's signed-in agent that names its projects", cipheroauth.IssuedLogin{Person: "alice", Projects: both, ProjectScope: cipheroauth.ProjectScopePerson}},
		{"a limited member's agent", cipheroauth.IssuedLogin{Person: "limited@example.com", Projects: []string{"OTHER"}, ProjectScope: cipheroauth.ProjectScopePerson}},
		{"a job's agent with one project", cipheroauth.IssuedLogin{Projects: []string{"OTHER"}, ProjectScope: cipheroauth.ProjectScopeNamed}},
		{"a job's agent with two projects", cipheroauth.IssuedLogin{Projects: both, ProjectScope: cipheroauth.ProjectScopePublic}},
		{"a run that hands in results for a person", cipheroauth.IssuedLogin{Person: "alice", Projects: []string{"OTHER"}, ProjectScope: cipheroauth.ProjectScopeResults}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caller := testserver.NewBrokerCaller(t)
			holder := tc.login.Person
			if tc.login.ProjectScope == cipheroauth.ProjectScopeResults {
				holder = ""
			}
			firstRequest := func(session string) {
				t.Helper()
				answer, path := apitest.LiveNamedToken(caller.Jkt), "/api/v2/me"
				if tc.login.ProjectScope == cipheroauth.ProjectScopeResults {
					answer, path = apitest.ResultsOnlyToken(caller.Jkt, "OTHER"), "/api/v2/openapi"
				}
				answer.Session, answer.Person, answer.Projects, answer.ProjectScope = session, tc.login.Person, tc.login.Projects, tc.login.ProjectScope
				if answer.Person == "" {
					answer.Service, answer.Scope = apitest.BrokerTestJob, ""
				}
				rig.Broker.Says("token-of-"+session, answer)
				if got := rig.Serve(caller.Presenting(t, http.MethodGet, path, "token-of-"+session, nil)); got.Code != http.StatusOK {
					t.Fatalf("the first request of %s: %d %s", session, got.Code, got.Body.String())
				}
			}
			name := strings.ReplaceAll(tc.name, " ", "-")
			firstRequest("unannounced-" + name)
			want, _ := rig.row(t, "unannounced-"+name)

			login := tc.login
			login.Session = "announced-" + name
			rig.record(t, "the login", login, http.StatusNoContent, apicode.Code{})
			recorded, version := rig.row(t, login.Session)
			if recorded != want {
				t.Errorf("the login left the row\n%s\nwant that of a first request\n%s", recorded, want)
			}
			if use := testserver.ReadSessionUse(t, rig.Database, login.Session); !slices.Equal(use.Projects, slices.Sorted(slices.Values(login.Projects))) {
				t.Errorf("the login's row names the projects %v, want %v", use.Projects, login.Projects)
			}
			wantPersons := func(when string) {
				t.Helper()
				if got, want := rig.persons(t, login.Session), rig.persons(t, "unannounced-"+name); got != want || want != holder {
					t.Errorf("%s the agent is %q's, want %q's as after a first request alone, which shall be %q's", when, got, want, holder)
				}
			}
			wantPersons("after the login")
			rig.record(t, "the same login again", login, http.StatusNoContent, apicode.Code{})
			firstRequest(login.Session)
			wantPersons("after the login again and the first request")
			if after, latest := rig.row(t, login.Session); after != recorded || latest != version {
				t.Errorf("the login again and the first request changed the row from\n%s (%s) to\n%s (%s)", recorded, version, after, latest)
			}
		})
	}
}

func TestNobodyElsesTokenNamesAnAgentWhoseLoginIsRecorded(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	issue := testserver.CreateProjectIssue(t, rig.Handler, apitest.BrokerTestProject, "An issue that everyone writes on", "")
	token := apitest.MintPersonalToken(t, rig.Handler, "bob", "bob's token", nil).Token
	asAgent := func(session string) *httptest.ResponseRecorder {
		return apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "Written as the agent.", "actor": apitest.NamedSession(session)}, token)
	}
	apitest.WantStatus(t, "bob's token names an agent that Dispatch does not know", asAgent("unknown-agent"), http.StatusCreated)

	login := cipheroauth.IssuedLogin{Session: "alices-agent", Person: "alice", Projects: []string{"OTHER"}, ProjectScope: cipheroauth.ProjectScopeNamed}
	rig.record(t, "alice's login", login, http.StatusNoContent, apicode.Code{})
	apitest.RequireSessionOfAnotherPersonRefused(t, "bob's token names alice's agent", asAgent(login.Session))

	login.Person = "bob"
	rig.record(t, "a login of bob's for the same agent", login, http.StatusNoContent, apicode.Code{})
	apitest.RequireSessionOfAnotherPersonRefused(t, "bob's token names it after that login", asAgent(login.Session))
	if persons := rig.persons(t, login.Session); persons != "alice" {
		t.Errorf("the agent is %q's, want alice's until its first request under bob's login", persons)
	}
}

func TestALoginThatCannotBeRecordedIsRefusedAndIsTakenOnceItCanBe(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	count := func(t *testing.T, want int64) {
		t.Helper()
		if rows := apitest.CountRows(t, rig.Database, `select count(*) from agent_sessions where $1 <> ''`, "any"); rows != want {
			t.Errorf("%d sessions have a row, want %d", rows, want)
		}
	}
	login := func(change func(*cipheroauth.IssuedLogin)) cipheroauth.IssuedLogin {
		login := cipheroauth.IssuedLogin{Session: "refused", Person: "alice", Projects: []string{"OTHER"}, ProjectScope: cipheroauth.ProjectScopeNamed}
		change(&login)
		return login
	}
	for what, refused := range map[string]cipheroauth.IssuedLogin{
		"a login of no session":            login(func(l *cipheroauth.IssuedLogin) { l.Session = "" }),
		"a login of a session id too long": login(func(l *cipheroauth.IssuedLogin) { l.Session = strings.Repeat("s", store.MaxSessionIDBytes+1) }),
		"a login that names no project":    login(func(l *cipheroauth.IssuedLogin) { l.Projects = []string{} }),
		"a login without a list":           login(func(l *cipheroauth.IssuedLogin) { l.Projects = nil }),
		"a login that names an empty one":  login(func(l *cipheroauth.IssuedLogin) { l.Projects = []string{"OTHER", ""} }),
	} {
		rig.record(t, what, refused, http.StatusBadRequest, apicode.InvalidBody)
	}
	count(t, 0)

	whole := login(func(l *cipheroauth.IssuedLogin) { l.Session = "held" })
	release := holdSessionUse(t, rig.Database, whole.Session)
	rig.record(t, "a login while another transaction holds its session", whole, http.StatusServiceUnavailable, apicode.TransactionTimeout)
	count(t, 0)
	release()
	rig.record(t, "the same login once the session is free", whole, http.StatusNoContent, apicode.Code{})
	count(t, 1)

	hold, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	free := sync.OnceFunc(func() { _ = hold.Rollback(context.Background()) })
	defer free()
	if _, err := advisorystore.LockSessionOwners([]string{"alice"}).Exec(t.Context(), hold); err != nil {
		t.Fatalf("hold the lock that the record of alice's agent takes first: %v", err)
	}
	ofAlice := login(func(l *cipheroauth.IssuedLogin) { l.Session = "of-alice" })
	rig.record(t, "a login while nobody can say that the agent is alice's", ofAlice, http.StatusServiceUnavailable, apicode.TransactionTimeout)
	if persons := rig.persons(t, ofAlice.Session); persons != "" {
		t.Errorf("the agent is %q's while the lock is held, so nothing was held up", persons)
	}
	free()
	rig.record(t, "the same login once that can be said", ofAlice, http.StatusNoContent, apicode.Code{})
	if persons := rig.persons(t, ofAlice.Session); persons != "alice" {
		t.Errorf("the agent is %q's, want alice's", persons)
	}
	count(t, 2)

	mend := breakSessionUse(t, rig.Database, useCommitRefused, "")
	broken := login(func(l *cipheroauth.IssuedLogin) { l.Session = "broken" })
	rig.record(t, "a login that the database refuses", broken, http.StatusInternalServerError, apicode.InternalError)
	count(t, 2)
	mend()
	rig.record(t, "the same login once the database takes it", broken, http.StatusNoContent, apicode.Code{})
	count(t, 3)
}

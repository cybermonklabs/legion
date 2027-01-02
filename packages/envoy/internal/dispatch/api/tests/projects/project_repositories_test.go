//go:build testhooks

package projects_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func projectRepositoriesServer(t *testing.T, issuer *apitest.ServiceTokenIssuer, readers ...string) *testserver.BrokerTokenRig {
	t.Helper()
	subjects := make([]core.ServiceSubject, len(readers))
	for i, reader := range readers {
		subjects[i] = core.ServiceSubject{Subject: reader}
	}
	return testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t), ProjectRepositoryReaders: subjects})
}

func repositoriesAddresses(project string) []string {
	return []string{"/api/v2/access/projects/" + project + "/repositories", core.InternalPrefix + "/projects/" + project + "/repositories"}
}

func seedPrivateProjectIssues(t *testing.T, handler http.Handler, database *store.Store) {
	t.Helper()
	apitest.CreateTestProject(t, handler, "PRIV", "OPEN")
	apitest.SeedExec(t, database, "the private project's owner, visibility and default repository", `
		update projects set owner = 'alice', visibility = 'private', default_repo = 'acme/widgets' where key = 'PRIV'`)
	apitest.SeedExec(t, database, "the issues", `
		insert into issues (key, project_key, number, title, status, parent_key, repo, created_by, rank, closed_at) values
			('PRIV-1', 'PRIV', 1, 'Names a repository', 'todo', null, 'acme/gadgets', '{"kind":"user","id":"alice"}', 'U1', null),
			('PRIV-2', 'PRIV', 2, 'Inherits it', 'in_progress', 'PRIV-1', null, '{"kind":"user","id":"alice"}', 'U2', null),
			('PRIV-3', 'PRIV', 3, 'Takes the default', 'todo', null, null, '{"kind":"user","id":"alice"}', 'U3', null),
			('PRIV-4', 'PRIV', 4, 'Closed', 'done', null, 'Other/Thing', '{"kind":"user","id":"alice"}', 'U4', now()),
			('OPEN-1', 'OPEN', 1, 'Another project''s', 'todo', null, 'acme/elsewhere', '{"kind":"user","id":"alice"}', 'U1', null)`)
}

// If this test fails because it is brittle, delete it.
func TestTheProjectRepositoriesAreWhatItsIssuesResolveToForAListedReader(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := projectRepositoriesServer(t, issuer, apitest.ProjectRepositoryReader)
	seedPrivateProjectIssues(t, rig.Handler, rig.Database)
	apitest.CreateTestProject(t, rig.Handler, "EMPTY")
	token := issuer.MintAs(t, apitest.ProjectRepositoryReader)

	for _, read := range []struct{ project, body string }{
		{"PRIV", `{"project":"PRIV","repositories":["acme/gadgets","acme/widgets","other/thing"]}`},
		{"EMPTY", `{"project":"EMPTY","repositories":[]}`},
	} {
		for _, target := range repositoriesAddresses(read.project) {
			response := apitest.AgentRequest(t, rig.Handler, http.MethodGet, target, nil, token)
			if response.Code != http.StatusOK || response.Body.String() != read.body+"\n" {
				t.Errorf("GET %s answered %d %q, want 200 %q", target, response.Code, response.Body.String(), read.body)
			}
		}
	}
	const v1 = "/api/v1/access/projects/PRIV/repositories"
	if response := apitest.AgentRequest(t, rig.Handler, http.MethodGet, v1, nil, token); response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), "acme/") {
		t.Errorf("GET %s answered %d %q, want 404 and no list: the route is served at /api/v2 alone", v1, response.Code, response.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestTheProjectRepositoriesRefuseEveryCallerButAListedReader(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := projectRepositoriesServer(t, issuer, apitest.ProjectRepositoryReader, apitest.BrokerTestAccount)
	unlisted := projectRepositoriesServer(t, issuer)
	seedPrivateProjectIssues(t, rig.Handler, rig.Database)
	seedPrivateProjectIssues(t, unlisted.Handler, unlisted.Database)
	apitest.SeedExec(t, rig.Database, "a full member and a restricted one", `
		insert into people (email, member_kind) values ('bystander@example.org', 'full'), ('restricted@example.org', 'restricted')`)
	for _, target := range repositoriesAddresses("PRIV") {
		t.Run(target, func(t *testing.T) { refusesEveryCallerButAListedReader(t, issuer, rig, unlisted, target) })
	}
}

func refusesEveryCallerButAListedReader(t *testing.T, issuer *apitest.ServiceTokenIssuer, rig, unlisted *testserver.BrokerTokenRig, target string) {
	t.Helper()
	broker := func(answer func(jkt string) ciphertoken.Introspection, token string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			caller := testserver.NewBrokerCaller(t)
			token += strings.ReplaceAll(target, "/", "-")
			rig.Broker.Says(token, answer(caller.Jkt))
			return rig.Serve(caller.Presenting(t, http.MethodGet, target, token, nil))
		}
	}

	for _, test := range []struct {
		name   string
		call   func() *httptest.ResponseRecorder
		status int
		code   apicode.Code
	}{
		{
			name: "the listed reader's verified service-account token",
			call: func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, rig.Handler, http.MethodGet, target, nil, issuer.MintAs(t, apitest.ProjectRepositoryReader))
			},
			status: http.StatusOK,
		},
		{
			name: "no credential",
			call: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, "")
			},
			status: http.StatusUnauthorized, code: apicode.NoIdentity,
		},
		{
			name: "a person signed in at a browser",
			call: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, "alice")
			},
			status: http.StatusForbidden, code: apicode.ProjectRepositoryReaderRequired,
		},
		{
			name: "a person who does not see the project",
			call: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, "bystander@example.org")
			},
			status: http.StatusForbidden, code: apicode.ProjectRepositoryReaderRequired,
		},
		{
			name: "a restricted member",
			call: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, "restricted@example.org")
			},
			status: http.StatusForbidden, code: apicode.ProjectRepositoryReaderRequired,
		},
		{
			name: "a personal token",
			call: func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, rig.Handler, http.MethodGet, target, nil, testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson))
			},
			status: http.StatusForbidden, code: apicode.ProjectRepositoryReaderRequired,
		},
		{
			name: "the deployment's shared agent token",
			call: func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, rig.Handler, http.MethodGet, target, nil, "agent-token")
			},
			status: http.StatusForbidden, code: apicode.ProjectRepositoryReaderRequired,
		},
		{
			name:   "a session's broker token, acting for its person",
			call:   broker(apitest.LiveNamedToken, "a-token-acting-for-a-person"),
			status: http.StatusForbidden, code: apicode.ProjectRepositoryReaderRequired,
		},
		{
			name:   "an account entry's broker token, naming a listed service and no person and no project",
			call:   broker(apitest.PersonlessAccountToken, "a-token-of-an-account-entry"),
			status: http.StatusForbidden, code: apicode.ProjectRepositoryReaderRequired,
		},
		{
			name: "a verified service-account token whose subject is not listed",
			call: func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, rig.Handler, http.MethodGet, target, nil, issuer.MintMethod(t, apitest.ServiceTokenAudience))
			},
			status: http.StatusUnauthorized, code: apicode.Unauthorized,
		},
		{
			name: "the reader's subject at a server whose setting lists nobody",
			call: func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, unlisted.Handler, http.MethodGet, target, nil, issuer.MintAs(t, apitest.ProjectRepositoryReader))
			},
			status: http.StatusForbidden, code: apicode.ProjectRepositoryReaderRequired,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := test.call()
			body := response.Body.String()
			if response.Code != test.status {
				t.Fatalf("answered %d %s, want %d", response.Code, body, test.status)
			}
			if test.status == http.StatusOK {
				if want := `{"project":"PRIV","repositories":["acme/gadgets","acme/widgets","other/thing"]}` + "\n"; body != want {
					t.Fatalf("answered %q, want %q", body, want)
				}
				return
			}
			if code, _ := testserver.RefusalOf(t, response); code != test.code.Name() {
				t.Fatalf("answered %d %s, want %d %s", response.Code, body, test.status, test.code.Name())
			}
			for _, named := range []string{"PRIV", "priv", "acme/widgets", "acme/gadgets", "other/thing", `"repositories":`} {
				if strings.Contains(body, named) {
					t.Errorf("the refusal %s names the private project (%q)", body, named)
				}
			}
		})
	}
}

func TestTheProjectRepositoriesOfAProjectDispatchDoesNotHoldAreNotFound(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := projectRepositoriesServer(t, issuer, apitest.ProjectRepositoryReader)
	seedPrivateProjectIssues(t, rig.Handler, rig.Database)
	token := issuer.MintAs(t, apitest.ProjectRepositoryReader)
	for _, project := range []string{"GONE", "priv"} {
		for _, target := range repositoriesAddresses(project) {
			response := apitest.AgentRequest(t, rig.Handler, http.MethodGet, target, nil, token)
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusNotFound || code != apicode.ProjectNotFound.Name() {
				t.Errorf("GET %s answered %d %s, want 404 PROJECT_NOT_FOUND", target, response.Code, response.Body.String())
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAListedSubjectIsHeldToItsIssuerAndItsLineNamesTheIssuer(t *testing.T) {
	t.Parallel()
	cipher, dispatch := apitest.NewServiceTokenIssuer(t), apitest.NewServiceTokenIssuer(t)
	const target = "/api/v2/access/projects/PRIV/repositories"
	type tokenOf struct {
		issuer *apitest.ServiceTokenIssuer
		status int
		caller string
	}
	for _, server := range []struct {
		name    string
		oidc    core.ServiceTokenVerifier
		readers []core.ServiceSubject
		tokens  []tokenOf
	}{
		{
			name:    "two named issuers",
			oidc:    oidc.NewVerifierSet([]oidc.NamedIssuer{{Name: "cipher", URL: cipher.URL()}, {Name: "dispatch", URL: dispatch.URL()}}, apitest.ServiceTokenAudience, oidc.WithWaitArm(testwait.BoundArm(t))),
			readers: []core.ServiceSubject{{Issuer: "cipher", Subject: apitest.ProjectRepositoryReader}},
			tokens: []tokenOf{
				{cipher, http.StatusOK, "cipher/" + apitest.ProjectRepositoryReader},
				{dispatch, http.StatusUnauthorized, "dispatch/" + apitest.ProjectRepositoryReader},
			},
		},
		{
			name:    "the control: one bare issuer URL",
			oidc:    cipher.Verifier(t),
			readers: []core.ServiceSubject{{Subject: apitest.ProjectRepositoryReader}},
			tokens:  []tokenOf{{cipher, http.StatusOK, apitest.ProjectRepositoryReader}},
		},
	} {
		t.Run(server.name, func(t *testing.T) {
			logged, logger := apitest.ServerLog()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: logger, Oidc: server.oidc, ProjectRepositoryReaders: server.readers})
			seedPrivateProjectIssues(t, handler, database)
			for _, token := range server.tokens {
				before := len(apitest.AccessLines(t, logged))
				response := apitest.AgentRequest(t, handler, http.MethodGet, target, nil, token.issuer.MintAs(t, apitest.ProjectRepositoryReader))
				if response.Code != token.status {
					t.Errorf("GET %s with %s's token answered %d %s, want %d", target, token.caller, response.Code, response.Body.String(), token.status)
				}
				apitest.Carries(t, apitest.OneAccessLogLine(t, logged, before), "caller_kind=service", "caller="+token.caller)
			}
		})
	}
}

func TestTheProjectRepositoriesOfAProjectWithAChainTooDeepAreARefusal(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := projectRepositoriesServer(t, issuer, apitest.ProjectRepositoryReader)
	apitest.CreateTestProject(t, rig.Handler, "DEEP")
	apitest.SeedExec(t, rig.Database, "a chain one link past the cap", `
		insert into issues (key, project_key, number, title, status, parent_key, created_by, rank)
		select 'DEEP-' || n, 'DEEP', n, 'Chain ' || n, 'todo',
		       case when n = 1 then null else 'DEEP-' || (n - 1) end,
		       '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series(1, $1::int) n
		order by n`, core.ParentDepthCapForTest+2)
	apitest.SeedExec(t, rig.Database, "an issue naming a repository", `
		insert into issues (key, project_key, number, title, status, repo, created_by, rank)
		values ('DEEP-100', 'DEEP', 100, 'Names a repository', 'todo', 'acme/gadgets', '{"kind":"user","id":"alice"}', 'Z')`)
	for _, target := range repositoriesAddresses("DEEP") {
		response := apitest.AgentRequest(t, rig.Handler, http.MethodGet, target, nil, issuer.MintAs(t, apitest.ProjectRepositoryReader))
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusInternalServerError || code != apicode.InternalError.Name() {
			t.Fatalf("GET %s answered %d %s, want 500 INTERNAL_ERROR", target, response.Code, response.Body.String())
		}
		if body := response.Body.String(); strings.Contains(body, "acme/gadgets") || strings.Contains(body, "repositories") {
			t.Errorf("the refusal %s of GET %s carries a list", body, target)
		}
	}
}

func TestTheBrokersProjectRepositoriesClientReadsThisRoute(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := projectRepositoriesServer(t, issuer, apitest.ProjectRepositoryReader)
	seedPrivateProjectIssues(t, rig.Handler, rig.Database)
	apitest.CreateTestProject(t, rig.Handler, "EMPTY")
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	tokenFile := func(token string) ciphertoken.Account {
		path := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
		return ciphertoken.NewAccountToken("BROKER_PROJECT_REPOSITORIES_TOKEN_FILE", path)
	}
	reader := ciphertest.NewProjectRepositoriesReader(server.URL, tokenFile(issuer.MintAs(t, apitest.ProjectRepositoryReader)), server.Client())
	ctx := t.Context()

	got, err := reader.Repositories(ctx, "PRIV")
	if want := []string{"acme/gadgets", "acme/widgets", "other/thing"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("the client read PRIV's repositories as %q, %v; want %q", got, err, want)
	}
	if got, err := reader.Repositories(ctx, "EMPTY"); err != nil || got == nil || len(got) != 0 {
		t.Errorf("the client read EMPTY's repositories as %#v, %v; want an empty list that is not nil", got, err)
	}
	if got, err := reader.Repositories(ctx, "GONE"); err == nil || got != nil || !strings.Contains(err.Error(), fmt.Sprint(http.StatusNotFound)) {
		t.Errorf("the client read a project Dispatch does not hold as %q, %v; want an error naming the 404", got, err)
	}
	unlisted := ciphertest.NewProjectRepositoriesReader(server.URL, tokenFile(issuer.MintMethod(t, apitest.ServiceTokenAudience)), server.Client())
	if got, err := unlisted.Repositories(ctx, "PRIV"); !errors.Is(err, ciphertest.ErrDispatchReadRefused) || got != nil {
		t.Errorf("an unlisted subject's client read PRIV's repositories as %q, %v; want ciphertest.ErrDispatchReadRefused", got, err)
	}
}

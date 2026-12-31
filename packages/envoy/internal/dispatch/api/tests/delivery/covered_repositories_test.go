//go:build testhooks

package delivery_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func coveredRepos(answer core.PageForTest[api.CoveredRepositoryForTest]) []string {
	repos := make([]string, 0, len(answer.Items))
	for _, item := range answer.Items {
		repos = append(repos, item.Repo)
	}
	return repos
}

func readCoveredRepositories(t *testing.T, handler http.Handler, target, token string) core.PageForTest[api.CoveredRepositoryForTest] {
	t.Helper()
	response := apitest.AgentRequest(t, handler, http.MethodGet, target, nil, token)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as a service: %d %s", target, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[core.PageForTest[api.CoveredRepositoryForTest]](t, response)
}

func TestTheCoveredRepositoriesAreTheRepositoriesOfHeadsAndProjectDefaults(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})
	apitest.WritePullRequestHeads(t, database,
		apitest.PullRequestHead{Repo: "Acme/Gadgets", Number: 1, State: "open"},
		apitest.PullRequestHead{Repo: "acme/gadgets", Number: 2, State: "merged"},
		apitest.PullRequestHead{Repo: "Zeta/Closed-Only", Number: 3, State: "closed"},
		apitest.PullRequestHead{Repo: "beta/merged-only", Number: 4, State: "merged"},
		apitest.PullRequestHead{Repo: "acme/Old-Widgets", Number: 5, State: "open"},
		apitest.PullRequestHead{Repo: "acme/widgets", Number: 6, State: "closed"},
	)
	apitest.CreateTestProject(t, handler, "GADGETS", "OMEGA", "NODEFAULT", "OLDNAME")
	for _, project := range []struct{ key, repo string }{
		{"GADGETS", "acme/gadgets"}, {"OMEGA", "omega/defaults-only"}, {"OLDNAME", "acme/old-widgets"},
	} {
		apitest.SeedExec(t, database, "the default repository of "+project.key, `update projects set default_repo = $1 where key = $2`, project.repo, project.key)
	}

	want := []string{"acme/gadgets", "acme/old-widgets", "acme/widgets", "beta/merged-only", "omega/defaults-only", "zeta/closed-only"}
	token := issuer.MintMethod(t, apitest.ServiceTokenAudience)
	for _, version := range []string{"/api/v2", "/api/v1"} {
		answer := readCoveredRepositories(t, handler, version+"/covered-repositories", token)
		if got := coveredRepos(answer); !slices.Equal(got, want) {
			t.Errorf("GET %s/covered-repositories = %q, want %q", version, got, want)
		}
		if answer.Total != len(want) || answer.Limit != 50 || answer.Offset != 0 {
			t.Errorf("GET %s/covered-repositories answered total %d, limit %d and offset %d, want %d, 50 and 0",
				version, answer.Total, answer.Limit, answer.Offset, len(want))
		}
	}
}

func TestTheCoveredRepositoriesPageByLimitAndOffsetAndRefuseAnUnknownKey(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})
	const stored = 205
	apitest.SeedExec(t, database, "205 open heads, one repository each", `
		insert into pull_request_heads (repo, number, head_sha, state)
		select format('owner/repo-%s', lpad(n::text, 3, '0')), n, lpad(n::text, 40, '0'), 'open'
		from generate_series(1, $1::int) n
	`, stored)
	repo := func(n int) string { return fmt.Sprintf("owner/repo-%03d", n) }
	token := issuer.MintMethod(t, apitest.ServiceTokenAudience)

	for _, page := range []struct {
		query                string
		limit, offset, first int
		count                int
	}{
		{query: "", limit: 50, offset: 0, first: 1, count: 50},
		{query: "?limit=200", limit: 200, offset: 0, first: 1, count: 200},
		{query: "?limit=1&offset=7", limit: 1, offset: 7, first: 8, count: 1},
		{query: "?limit=10&offset=200", limit: 10, offset: 200, first: 201, count: 5},
		{query: "?offset=205", limit: 50, offset: 205, count: 0},
		{query: "?offset=1000", limit: 50, offset: 1000, count: 0},
	} {
		target := "/api/v2/covered-repositories" + page.query
		answer := readCoveredRepositories(t, handler, target, token)
		if answer.Items == nil {
			t.Errorf("GET %s answered items null, want an array", target)
		}
		want := make([]string, 0, page.count)
		for n := page.first; n < page.first+page.count; n++ {
			want = append(want, repo(n))
		}
		if got := coveredRepos(answer); !slices.Equal(got, want) {
			t.Errorf("GET %s = %d repositories %q…, want %d from %q", target, len(got), firstOf(got), len(want), firstOf(want))
		}
		if answer.Total != stored || answer.Limit != page.limit || answer.Offset != page.offset {
			t.Errorf("GET %s answered total %d, limit %d and offset %d, want %d, %d and %d",
				target, answer.Total, answer.Limit, answer.Offset, stored, page.limit, page.offset)
		}
	}

	for _, refused := range []struct {
		query string
		code  apicode.Code
	}{
		{"?limit=0", apicode.InvalidLimit},
		{"?limit=201", apicode.InvalidLimit},
		{"?limit=ten", apicode.InvalidLimit},
		{"?offset=-1", apicode.InvalidOffset},
	} {
		target := "/api/v2/covered-repositories" + refused.query
		response := apitest.AgentRequest(t, handler, http.MethodGet, target, nil, token)
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != refused.code.Name() {
			t.Errorf("GET %s answered %d %s, want 400 %s", target, response.Code, response.Body.String(), refused.code.Name())
		}
	}

	for _, version := range []string{"/api/v2", "/api/v1"} {
		target := version + "/covered-repositories?repo=acme/widgets"
		response := apitest.AgentRequest(t, handler, http.MethodGet, target, nil, token)
		refusal := apitest.DecodeBody[core.QueryKeyUnknownBody](t, response)
		if response.Code != http.StatusBadRequest || refusal.Code != apicode.QueryKeyUnknown.Name() ||
			refusal.Key != "repo" || !slices.Equal(refusal.Declared, []string{"limit", "offset", "session"}) {
			t.Errorf("GET %s answered %d %s, want 400 QUERY_KEY_UNKNOWN naming repo and [limit offset session]",
				target, response.Code, response.Body.String())
		}
	}
}

func firstOf(repos []string) string {
	if len(repos) == 0 {
		return ""
	}
	return repos[0]
}

func TestTheCoveredRepositoriesRefuseACallerThatProvesNoService(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})
	handler, database := rig.Handler, rig.Database
	const privateKey, privateName, privateRepo = "COVERT", "Covert launch", "acme/covert-launch"
	if created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": privateKey, "name": privateName,
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create the private project: %d %s", created.Code, created.Body.String())
	}
	apitest.SeedExec(t, database, "the private project's owner, visibility and default repository", `
		update projects set owner = 'alice', visibility = 'private', default_repo = $1 where key = $2
	`, privateRepo, privateKey)
	apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: "acme/widgets", Number: 1, State: "merged"})
	const target = "/api/v2/covered-repositories"
	broker := func(answer func(jkt string) ciphertoken.Introspection, token string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			caller := testserver.NewBrokerCaller(t)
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
			name: "a verified service-account token",
			call: func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, handler, http.MethodGet, target, nil, issuer.MintMethod(t, apitest.ServiceTokenAudience))
			},
			status: http.StatusOK,
		},
		{
			name:   "an account entry's broker token, naming a service and no person under the project scope named",
			call:   broker(apitest.PersonlessAccountToken, "a-token-of-an-account-entry"),
			status: http.StatusOK,
		},
		{
			name: "a person signed in at a browser",
			call: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			},
			status: http.StatusForbidden, code: apicode.ServiceCallerRequired,
		},
		{
			name: "a personal token",
			call: func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, handler, http.MethodGet, target, nil, testserver.PersonalTokenHolding(t, database, model.ScopePerson))
			},
			status: http.StatusForbidden, code: apicode.ServiceCallerRequired,
		},
		{
			name:   "a session's broker token, acting for its person",
			call:   broker(apitest.LiveNamedToken, "a-token-acting-for-a-person"),
			status: http.StatusForbidden, code: apicode.ServiceCallerRequired,
		},
		{
			name: "the deployment's shared agent token",
			call: func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, handler, http.MethodGet, target, nil, "agent-token")
			},
			status: http.StatusForbidden, code: apicode.ServiceCallerRequired,
		},
		{
			name:   "the broker token of a machine nobody signed in on, naming a service under the project scope person",
			call:   broker(apitest.ServiceOnlyToken, "a-token-of-a-machine-nobody-signed-in-on"),
			status: http.StatusForbidden, code: apicode.ServiceCallerRequired,
		},
		{
			name:   "a job's broker token, naming a service and no person under the project scope named with its one project",
			call:   broker(apitest.LiveJobNamedToken, "a-token-of-a-named-job"),
			status: http.StatusForbidden, code: apicode.ServiceCallerRequired,
		},
		{
			name: "a job's broker token, naming a service and no person under the project scope public",
			call: broker(func(jkt string) ciphertoken.Introspection {
				return apitest.LiveJobPublicToken(jkt)
			}, "a-token-of-a-public-job"),
			status: http.StatusForbidden, code: apicode.ServiceCallerRequired,
		},
		{
			name:   "the read entry's broker token, naming a service and no person under the project scope none",
			call:   broker(apitest.ReadOnlyToken, "a-token-of-the-read-entry"),
			status: http.StatusForbidden, code: apicode.ServiceCallerRequired,
		},
		{
			name: "no credential",
			call: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "")
			},
			status: http.StatusUnauthorized, code: apicode.NoIdentity,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := test.call()
			if response.Code != test.status {
				t.Fatalf("answered %d %s, want %d", response.Code, response.Body.String(), test.status)
			}
			body := response.Body.String()
			if test.status == http.StatusOK {
				answer := apitest.DecodeBody[core.PageForTest[api.CoveredRepositoryForTest]](t, response)
				if got, want := coveredRepos(answer), []string{privateRepo, "acme/widgets"}; !slices.Equal(got, want) {
					t.Fatalf("answered %q, want %q", got, want)
				}
				return
			}
			if code, _ := testserver.RefusalOf(t, response); code != test.code.Name() {
				t.Fatalf("answered %d %s, want %d %s", response.Code, body, test.status, test.code.Name())
			}
			for _, named := range []string{privateKey, privateName, privateRepo, strings.ToLower(privateKey)} {
				if strings.Contains(body, named) {
					t.Errorf("the refusal %s names the private project (%q)", body, named)
				}
			}
		})
	}
	t.Run("provesServiceAlone checks ServiceAccount by value, not pointer identity", func(t *testing.T) {
		service := apitest.ServiceTokenSubject
		copied := *core.ServiceAccountCredentialForTest
		if !core.ProvesServiceAloneForTest(model.Actor{Service: &service, Credential: &copied}) {
			t.Error("provesServiceAlone refused a value-copied Credential{ServiceAccount: true}")
		}
		if core.ProvesServiceAloneForTest(model.Actor{Service: &service, Credential: &model.Credential{}}) {
			t.Error("provesServiceAlone admitted a zero Credential{} paired with a Service")
		}
		if core.ProvesServiceAloneForTest(model.Actor{Service: &service, Credential: core.ScopelessCredentialForTest}) {
			t.Error("provesServiceAlone admitted scopelessCredential paired with a Service")
		}
	})
}

func TestTheCoveredRepositoriesUseTheirDeclaredOwnerRuleUnderRowSecurity(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})
	handler, database := rig.Handler, rig.Database
	const privateKey, privateDefault, privateHead = "COVERT", "acme/covert-default", "acme/covert-head"
	apitest.WantStatus(t, "create private project", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": privateKey, "name": "Covert project",
	}, "alice"), http.StatusCreated)
	apitest.SeedExec(t, database, "set private project default repository", `
		update projects set owner = 'alice', visibility = 'private', default_repo = $1 where key = $2
	`, privateDefault, privateKey)
	apitest.WritePullRequestHeads(t, database,
		apitest.PullRequestHead{Repo: privateHead, Number: 1, State: "open"},
		apitest.PullRequestHead{Repo: "acme/widgets", Number: 2, State: "merged"},
	)
	apitest.SeedExec(t, database, "install restrictive pull_request_heads policy for the request role", `
		alter table public.pull_request_heads enable row level security;
		create policy test_hide_covered_heads on public.pull_request_heads as restrictive to dispatch_app using (false) with check (false);
	`)

	requests := storetest.Request(t, database)
	viewerCtx := store.WithViewer(t.Context(), store.Viewer{Open: true})
	plainNames, err := core.SpecFormStrings(viewerCtx, requests.Pool, api.CoveredRepositoriesStatementForTest)
	if err != nil {
		t.Fatalf("plain request-role read of covered repositories: %v", err)
	}
	if slices.Contains(plainNames, privateHead) || slices.Contains(plainNames, "acme/widgets") {
		t.Fatalf("plain request-role read without owner rule saw %q, want no repository of a pull request head", plainNames)
	}
	undeclared := store.WithOwnerRules(viewerCtx, "GET /api/v2/covered-repositories", nil)
	if _, err := api.CoveredRepositoriesForTest(undeclared, core.Deps{Store: requests}); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("coveredRepositories without route declaration = %v, want ErrOwnerRuleNotDeclared", err)
	}

	want := []string{privateDefault, privateHead, "acme/widgets"}
	serviceToken := issuer.MintMethod(t, apitest.ServiceTokenAudience)
	caller := testserver.NewBrokerCaller(t)
	const accountToken = "covered-repos-account-token"
	rig.Broker.Says(accountToken, apitest.PersonlessAccountToken(caller.Jkt))

	for _, version := range []string{"/api/v2", "/api/v1"} {
		target := version + "/covered-repositories"
		serviceAns := readCoveredRepositories(t, handler, target, serviceToken)
		if got := coveredRepos(serviceAns); !slices.Equal(got, want) {
			t.Errorf("GET %s as service account = %q, want %q", target, got, want)
		}
		accountResp := rig.Serve(caller.Presenting(t, http.MethodGet, target, accountToken, nil))
		if accountResp.Code != http.StatusOK {
			t.Fatalf("GET %s as personless account = %d %s", target, accountResp.Code, accountResp.Body.String())
		}
		if got := coveredRepos(apitest.DecodeBody[core.PageForTest[api.CoveredRepositoryForTest]](t, accountResp)); !slices.Equal(got, want) {
			t.Errorf("GET %s as personless account = %q, want %q", target, got, want)
		}
		refused := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.ServiceCallerRequired.Name() {
			t.Errorf("GET %s as person = %d %s, want 403 SERVICE_CALLER_REQUIRED", target, refused.Code, refused.Body.String())
		}
	}
}

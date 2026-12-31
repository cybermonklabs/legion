package routes

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/githubfacts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheGitHubProxyHidesWhatAPrivateProjectLinksAndNames: VAULT is private and names one of two full
// members. To the other one these are missing: an issue of GitHub's and a pull request that an issue
// of VAULT's links; the check runs at a commit that is the head of a pull request of VAULT's alone;
// and everything of a repository that only VAULT names. Beside each stands what both members go on
// reading: what an issue of HUB's links or holds, in VAULT's own repository too; a commit that is also
// the head of HUB's pull request; the workflow runs at VAULT's head in a repository that HUB names
// too; and a repository that no project names. The listed member reads it all, and so does the other
// one while VAULT is public.
func TestTheGitHubProxyHidesWhatAPrivateProjectLinksAndNames(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	app, base := proxyGitHub(t)
	handler := storeRouterWith(t, database, func(people *peoplestore.PgPeopleStore) identity.Identity {
		return identity.HeaderIdentity{People: people}
	}, func(options *AppContextOptions) {
		options.App, options.GitHubAPIBase, options.GitHubFacts = app, base, githubfacts.Store{DB: database.Pool}
	})
	send := func(method, target, body, login, source string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, "http://dispatch.test"+target, strings.NewReader(body))
		request.Header.Set("X-Dispatch-User", login)
		if source != "" {
			request.Header.Set(githubapi.SourceHeader, source)
		}
		if body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	for _, login := range []string{proxyListed, proxyOutside} {
		proxyExec(t, database, "make "+login+" a full member", `insert into people (email, member_kind) values ($1, 'full')`, login)
	}
	for _, project := range []string{"HUB", "VAULT"} {
		if created := send(http.MethodPost, "/api/v1/projects", fmt.Sprintf(`{"key":%q,"name":%q}`, project, project), proxyListed, ""); created.Code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", project, created.Code, created.Body)
		}
		if created := send(http.MethodPost, "/api/v1/issues", fmt.Sprintf(`{"project":%q,"title":"A title"}`, project), proxyListed, ""); created.Code != http.StatusCreated {
			t.Fatalf("file %s's issue: %d %s", project, created.Code, created.Body)
		}
	}
	proxyExec(t, database, "name acme/web for HUB", `update projects set default_repo = 'acme/web' where key = 'HUB'`)
	proxyExec(t, database, "name acme/web for VAULT", `update projects set default_repo = 'acme/web' where key = 'VAULT'`)
	proxyExec(t, database, "name acme/vault for VAULT's issue", `update issues set repo = 'acme/vault' where key = 'VAULT-1'`)
	for url, issue := range map[string]string{
		"https://github.com/Acme/Web/issues/807": "VAULT-1", "https://github.com/acme/web/pull/808": "VAULT-1", "https://github.com/acme/web/issues/809": "HUB-1",
		"https://github.com/acme/vault/issues/903": "HUB-1",
	} {
		proxyExec(t, database, "link "+url, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, issue, url)
	}
	seedProxyHead(t, database, 801, "VAULT-1", true)
	seedProxyHead(t, database, 802, "HUB-1", true)
	seedProxyHead(t, database, 803, "VAULT-1", true)
	seedProxyHead(t, database, 808, "", true)
	seedProxyHead(t, database, 904, "HUB-1", true)
	hiddenHead, sharedHead, visibleHead, noHead := "abcdef"+strings.Repeat("1", 34), "abcdee"+strings.Repeat("2", 34), strings.Repeat("4", 40), strings.Repeat("3", 40)
	proxyExec(t, database, "give #801 a head of its own", `update pull_request_heads set head_sha = $1 where number = 801`, hiddenHead)
	proxyExec(t, database, "give #802 and #803 one head", `update pull_request_heads set head_sha = $1 where number in (802, 803)`, sharedHead)
	proxyExec(t, database, "put #904 in VAULT's repository", `update pull_request_heads set repo = 'acme/vault', head_sha = $1 where number = 904`, visibleHead)

	checks := func(repo, commit string) string { return "repos/acme/" + repo + "/commits/" + commit + "/check-runs" }
	runs := func(repo, commit string) string { return "repos/acme/" + repo + "/actions/runs?head_sha=" + commit }
	hidden := []proxyRead{
		{"repos/acme/web/issues/807", ""}, {"repos/acme/web/pulls/808", ""}, {"repos/acme/web/issues/808", ""},
		{checks("web", hiddenHead), ""}, {checks("web", strings.ToUpper(hiddenHead[:9])), ""}, {checks("web", hiddenHead), githubapi.SourceGitHub},
		{"repos/acme/vault/pulls/901", ""}, {"repos/Acme/Vault/issues/902", ""}, {checks("vault", noHead), ""}, {runs("vault", noHead), ""},
	}
	open := []proxyRead{
		{"repos/acme/web/issues/809", ""}, {"repos/acme/web/issues/805", ""},
		{checks("web", sharedHead), ""}, {checks("web", noHead), ""}, {runs("web", hiddenHead), ""},
		{"repos/acme/vault/issues/903", ""}, {"repos/acme/vault/pulls/904", ""}, {checks("vault", visibleHead), ""}, {runs("vault", visibleHead), ""},
		{"repos/acme/open/pulls/901", ""}, {checks("open", noHead), ""}, {runs("open", noHead), ""},
	}
	all := slices.Concat(hidden, open)
	answers := func(login string, reads []proxyRead) map[proxyRead]string {
		got := map[proxyRead]string{}
		for _, read := range reads {
			response := send(http.MethodGet, githubapi.Prefix+read.path, "", login, read.source)
			got[read] = fmt.Sprintf("%d %s", response.Code, response.Body)
		}
		return got
	}
	before := answers(proxyListed, all)
	requireBefore := func(what, login string, reads []proxyRead) {
		t.Helper()
		for read, answer := range answers(login, reads) {
			if answer != before[read] {
				t.Errorf("%s: %s answers %q, want %q", what, read, answer, before[read])
			}
		}
	}
	for read, answer := range before {
		if !strings.HasPrefix(answer, "200 ") {
			t.Errorf("before VAULT is private: %s answers %q, want a 200", read, answer)
		}
	}

	setProxyVisibility(t, database, "VAULT", model.ProjectPrivate)
	requireBefore("the listed member once VAULT is private", proxyListed, all)
	requireBefore("the outsider once VAULT is private", proxyOutside, open)
	for read, answer := range answers(proxyOutside, hidden) {
		if !strings.HasPrefix(answer, "404 ") || strings.Contains(answer, "tapir") || strings.Contains(answer, "lemur") || strings.Contains(answer, "the check of") {
			t.Errorf("the outsider's read of %s, VAULT's, answers %q, want a 404 without a word of it", read, answer)
		}
	}

	setProxyVisibility(t, database, "VAULT", model.ProjectPublic)
	requireBefore("the outsider once VAULT is public again", proxyOutside, all)
}

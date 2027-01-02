//go:build testhooks

package routes

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/githubfacts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var proxyUnusualLinks = map[int]string{
	807: "https://github.com/acme/web/pull/807.diff",
	834: "https://github.com/acme/web/pull/834.patch",
	822: "https://api.github.com/repos/acme/web/pulls/822",
	825: "https://api.github.com/repos/acme/web/issues/825",
	835: "https://redirect.github.com/acme/web/pull/835",
	836: "https://github.com/acme/web//pull/836",
	837: "https://github.com/acme/web/pull/0837",
	838: "https://github.com./acme/web/issues/838",
	839: "https://github.com/acme/web/pull/%38%33%39",
	840: "https://patch-diff.githubusercontent.com/raw/acme/web/pull/840.diff",
	802: "https://github.dev/acme/web/pull/802",
	804: "https://vscode.dev/github/acme/web/pull/804",
}

// TestAnUnusualLinkHidesItsPullRequest: VAULT is private, and its issue links pull requests and issues of GitHub's,
// each in an unusual form of its address. A full member whom VAULT does not name is answered what GitHub answers for a
// number that it does not have, with the row policies off and on, and the listed member reads each of them. VAULT's
// list of repositories stays as it was. So it is for the links that a write stores and for the links that stood before.
func TestAnUnusualLinkHidesItsPullRequest(t *testing.T) {
	t.Parallel()
	for name, link := range map[string]func(t *testing.T, database *store.Store, patch func(links []model.ExternalLink)){
		"a link that a write stores": func(_ *testing.T, _ *store.Store, patch func(links []model.ExternalLink)) {
			var links []model.ExternalLink
			for _, typed := range proxyUnusualLinks {
				links = append(links, model.ExternalLink{URL: typed})
			}
			patch(links)
		},
		"a link that stood before": func(t *testing.T, database *store.Store, _ func(links []model.ExternalLink)) {
			for _, typed := range proxyUnusualLinks {
				proxyExec(t, database, "link "+typed, `insert into issue_external_links (issue_key, url, kind) values ('VAULT-1', $1, 'url')`, typed)
			}
			if rewritten, done, err := usecases.RewriteLinks(t.Context(), database.Pool, ""); err != nil || !done || rewritten != len(proxyUnusualLinks) {
				t.Errorf("the repair of the stored links: %d rewritten, done %t, %v; want %d, true and no error", rewritten, done, err, len(proxyUnusualLinks))
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			app, base := proxyGitHub(t)
			handler := storeRouterWith(t, database, func(people *peoplestore.PgPeopleStore) identity.Identity {
				return identity.HeaderIdentity{People: people}
			}, func(options *AppContextOptions) {
				options.App, options.GitHubAPIBase, options.GitHubFacts = app, base, githubfacts.Store{DB: database.Pool}
			})
			send := func(method, target, body, login string) *httptest.ResponseRecorder {
				request := httptest.NewRequest(method, "http://dispatch.test"+target, strings.NewReader(body))
				request.Header.Set("X-Dispatch-User", login)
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
			for project, repository := range map[string]string{"HUB": "acme/web", "VAULT": "acme/vault"} {
				for target, body := range map[string]string{"/api/v1/projects": fmt.Sprintf(`{"key":%q,"name":%q}`, project, project)} {
					if created := send(http.MethodPost, target, body, proxyListed); created.Code != http.StatusCreated {
						t.Fatalf("create %s: %d %s", project, created.Code, created.Body)
					}
				}
				if created := send(http.MethodPost, "/api/v1/issues", fmt.Sprintf(`{"project":%q,"title":"A title"}`, project), proxyListed); created.Code != http.StatusCreated {
					t.Fatalf("file %s's issue: %d %s", project, created.Code, created.Body)
				}
				proxyExec(t, database, "name "+repository, `update projects set default_repo = $2 where key = $1`, project, repository)
			}
			repositories := func() []string {
				t.Helper()
				named, err := refs.ProjectRepositories(t.Context(), database.Pool, "VAULT")
				if err != nil {
					t.Fatal(err)
				}
				return named
			}
			before := repositories()
			link(t, database, func(links []model.ExternalLink) {
				t.Helper()
				body := `{"external_links":[`
				for i, typed := range links {
					if i > 0 {
						body += ","
					}
					body += fmt.Sprintf(`{"url":%q}`, typed.URL)
				}
				if patched := send(http.MethodPatch, "/api/v1/issues/VAULT-1", body+"]}", proxyListed); patched.Code != http.StatusOK {
					t.Fatalf("link them from VAULT-1: %d %s", patched.Code, patched.Body)
				}
			})
			if after := repositories(); !slices.Equal(after, before) {
				t.Errorf("VAULT's repositories are %q once its issue links pull requests, want %q as before", after, before)
			}

			setProxyVisibility(t, database, "VAULT", model.ProjectPrivate)
			requireHidden := func(when string) {
				t.Helper()
				for number, typed := range proxyUnusualLinks {
					kind := "pulls"
					if strings.Contains(typed, "/issues/") {
						kind = "issues"
					}
					read := func(login string, number int) (int, string) {
						response := send(http.MethodGet, fmt.Sprintf("%srepos/acme/web/%s/%d", githubapi.Prefix, kind, number), "", login)
						return response.Code, response.Body.String()
					}
					wantStatus, want := read(proxyOutside, 888)
					if status, body := read(proxyOutside, number); status != http.StatusNotFound || status != wantStatus || body != want {
						t.Errorf("%s, the outsider's read of %s answers %d %s, want %d %s", when, typed, status, body, wantStatus, want)
					}
					if status, body := read(proxyListed, number); status != http.StatusOK || !strings.Contains(body, proxyTitles[number]) {
						t.Errorf("%s, the listed member's read of %s answers %d %s, want 200 with its title", when, typed, status, body)
					}
				}
			}
			requireHidden("with the row policies off")
			storetest.TurnRowSecurityOn(t, database)
			requireHidden("with the row policies on")
		})
	}
}

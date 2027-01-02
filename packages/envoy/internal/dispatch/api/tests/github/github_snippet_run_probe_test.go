//go:build testhooks

package github_test

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apigithub "github.com/sjawhar/envoy/internal/dispatch/api/github"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestProbeWhetherARunReachesItsPersonsLinkedGitHubAccount(t *testing.T) {
	for _, way := range []string{"cookie", "iap"} {
		t.Run(way, func(t *testing.T) {
			fake := &snippetAuthorityGitHub{visibility: "PRIVATE", denied: map[string]bool{}}
			base := githubtest.Server(t, githubtest.Spec{Handle: fake.Serve(t)})
			database := storetest.Open(t)
			people := peoplestore.NewPgPeopleStore(database.Pool, apitest.TestSigningKey, nil)
			sessions := peoplestore.NewPgSessionStore(database.Pool)
			var person identity.Identity
			var signIn func(*http.Request)
			var login, issuer, subject string
			switch way {
			case "cookie":
				login, issuer, subject = "alice", "https://issuer.example", "alice"
				person = identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: sessions, Principals: people}
				run, err := people.SignInPrincipal(t.Context(), login, "fixture-refresh-token", login, auth.Principal{Issuer: issuer, Subject: subject})
				if err != nil {
					t.Fatal(err)
				}
				generation, err := sessions.EnsureSession(t.Context(), login)
				if err != nil {
					t.Fatal(err)
				}
				session, principal := auth.IssuePrincipalSession(login, generation, run, apitest.TestSigningKey, false)
				cookie, err := http.ParseSetCookie(session)
				if err != nil {
					t.Fatal(err)
				}
				binding, err := http.ParseSetCookie(principal)
				if err != nil {
					t.Fatal(err)
				}
				signIn = func(r *http.Request) { r.AddCookie(cookie); r.AddCookie(binding) }
			case "iap":
				keys := apitest.NewIAPSocketKeys(t, database, clock.Real())
				person = keys.Identity
				login, issuer, subject = "a.person@example.com", oidc.CanonicalIssuer(oidc.IAPIssuer), "accounts.google.com:118000000000000000001"
				header := keys.Assertion(t, time.Now().Add(time.Hour))
				signIn = func(r *http.Request) {
					for name, values := range header {
						r.Header[name] = values
					}
				}
			}
			handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				Store: database, App: &auth.AppConfig{ClientID: "Iv1.authority", PEM: apitest.FixtureAppPEM(t)}, GithubAPIBase: base, Identity: person, TestHooks: true,
				GithubOAuth: githuboauth.New("Iv1.authority", "not-a-secret", base, base), Metrics: metrics.New(),
			})
			serve := func(method, target string, body any, bearer string) *httptest.ResponseRecorder {
				r := apitest.NewDispatchRequest(t, method, target, body, "")
				if bearer != "" {
					r.Header.Set("Authorization", "Bearer "+bearer)
				} else {
					signIn(r)
				}
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				return w
			}
			apitest.RequireTaken(t, "create the project", serve(http.MethodPost, "/api/v1/projects", map[string]string{"key": "AUTH", "name": "Authority"}, ""), http.StatusCreated)
			apitest.SeedExec(t, database, "repository filter", `update projects set default_repo = $1 where key = 'AUTH'`, apitest.SnippetRepository)
			owner := fmt.Sprintf("%d:%s%d:%s:%d", len(issuer), issuer, len(subject), subject, 10)
			block, err := aes.NewCipher(apitest.TestSigningKey.Derive("dispatch github account tokens v1")[0])
			if err != nil {
				t.Fatal(err)
			}
			seal, err := cipher.NewGCMWithRandomNonce(block)
			if err != nil {
				t.Fatal(err)
			}
			sealed := "gh1:" + base64.RawURLEncoding.EncodeToString(seal.Seal(nil, nil, []byte("ghu_"+subject), []byte("access\x00"+owner)))
			apitest.SeedExec(t, database, "linked connection", `insert into github_connections
				(issuer, subject, state, github_user_id, github_login, access_token) values ($1,$2,'connected',$3,$2,$4)`, issuer, subject, 10, sealed)
			target := apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12)
			snippet := func(status int, body []byte) string {
				var answer apigithub.GitHubSnippetAnswerForTest
				if status != http.StatusOK || json.Unmarshal(body, &answer) != nil {
					return fmt.Sprintf("HTTP %d %s", status, body)
				}
				if answer.Snippet == nil {
					return "no snippet"
				}
				return "lines"
			}
			direct := serve(http.MethodGet, target, nil, "")
			t.Logf("PROBE %s: %s at the browser reads %s", way, login, snippet(direct.Code, direct.Body.Bytes()))
			minted := serve(http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "probe", "scopes": []string{model.ScopePerson}}, "")
			apitest.RequireTaken(t, "mint a token", minted, http.StatusCreated)
			token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
			listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
			client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
			for _, grant := range []struct{ name, bearer string }{{"the sign-in", ""}, {"the token", token}} {
				started := serve(http.MethodPost, apitest.CommandBarRuns, map[string]string{"words": "What does main.go say?"}, grant.bearer)
				if started.Code != http.StatusCreated {
					t.Logf("PROBE %s: a run on %s does not start: %d %s", way, grant.name, started.Code, started.Body)
					continue
				}
				run := apitest.DecodeBody[struct{ ID string }](t, started).ID
				claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "probe-" + way})
				if err != nil || claim.Run == nil || claim.Run.ID != run {
					t.Fatalf("claim the run on %s: %+v, %v", grant.name, claim.Run, err)
				}
				read, err := client.Call(t.Context(), agentwire.CallRequest{
					Run: run, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch,
					Arguments: apitest.ReadCall(t, target),
				})
				if err != nil {
					t.Logf("PROBE %s: a run on %s reads: error %v", way, grant.name, err)
					continue
				}
				t.Logf("PROBE %s: a run on %s reads %s", way, grant.name, snippet(read.Status, read.Body))
			}
			t.Logf("PROBE %s: GitHub saw %d reads", way, fake.Count())
		})
	}
}

package routes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	ops "github.com/sjawhar/envoy/dispatchops/github"
	wire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/github/githubtest"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	repository = "acme/widgets"
	commit     = "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"
)

var alice = auth.Principal{Issuer: "https://issuer.example", Subject: "alice"}

// serve answers each request with the handlers of deps as alice at her browser, who sees the
// project VAULT. change alters what the server would have read of the request.
func serve(t *testing.T, deps Deps, path string, query any, change func(*routing.Request)) *httptest.ResponseRecorder {
	t.Helper()
	config := huma.DefaultConfig("github", "2")
	config.OpenAPIPath, config.DocsPath, config.SchemasPath, config.CreateHooks = "", "", "", nil
	mux := http.NewServeMux()
	layer := routing.Layer{
		Chain: func(routing.OperationFacts, routing.Hooks) func(http.Handler) http.Handler {
			return func(next http.Handler) http.Handler { return next }
		},
		Request: func(r *http.Request, _ routing.OperationFacts) *routing.Request {
			request := &routing.Request{Query: query, PathValue: r.PathValue, Headers: r.Header, Version: 2, Callers: routing.Callers{
				Admitted:  func() (any, bool, error) { return model.Actor{Kind: "user", ID: "alice"}, true, nil },
				Principal: func(string) (any, bool, bool, error) { return alice, true, true, nil },
				Viewer:    func(context.Context) (any, error) { return model.Viewer{Sees: []string{"VAULT"}}, nil },
			}}
			if change != nil {
				change(request)
			}
			return request
		},
		Needs: func(routing.OperationFacts) routing.HookNeeds { return routing.HookNeeds{} },
	}
	if _, err := routing.Compose(humago.New(mux, config), 2, layer, New(deps).Bindings()); err != nil {
		t.Fatalf("compose github's operations: %v", err)
	}
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
	return response
}

// named answers for issues that a project does, or does not, name each repository.
func named(names bool) func(context.Context, store.Queryer, []string, string) (bool, error) {
	return func(context.Context, store.Queryer, []string, string) (bool, error) { return names, nil }
}

const snippetPath = "/api/v2/repositories/" + repository + "/snippet"

func TestEachAnswerOfASnippetForbidsACacheToKeepIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	first := ops.SnippetQuery{Blob: commit + "/main.go", From: 1}
	for _, c := range []struct {
		name   string
		deps   Deps
		path   string
		query  ops.SnippetQuery
		change func(*routing.Request)
		fails  bool
	}{
		{name: "no project names the repository", deps: Deps{Pool: database.Pool, NamesRepository: named(false)}, path: snippetPath, query: first},
		{name: "a name GitHub does not allow", deps: Deps{Pool: database.Pool, NamesRepository: named(false)}, path: "/api/v2/repositories/acme/wid%20gets/snippet", query: first, fails: true},
		{name: "a blob with no file", deps: Deps{Pool: database.Pool, NamesRepository: named(false)}, path: snippetPath, query: ops.SnippetQuery{Blob: "main", From: 1}, fails: true},
		{name: "no database", path: snippetPath, query: first, fails: true},
		{name: "a viewer that cannot be read", deps: Deps{Pool: database.Pool, NamesRepository: named(false)}, path: snippetPath, query: first, fails: true, change: func(request *routing.Request) {
			request.Callers.Viewer = func(context.Context) (any, error) { return nil, errors.New("the database closed the connection") }
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			response := serve(t, c.deps, c.path, c.query, c.change)
			if failed := response.Code != http.StatusOK; failed != c.fails {
				t.Fatalf("answered %d %s, want a refusal: %t", response.Code, response.Body, c.fails)
			}
			if got := response.Header().Values("Cache-Control"); len(got) != 1 || got[0] != "private, no-store" {
				t.Errorf("answered %d with Cache-Control %q, want private, no-store once", response.Code, got)
			}
			for _, name := range []string{contracts.GitHubSnippetRepositoryIDHeader, contracts.GitHubSnippetValidityMSHeader} {
				if got, sent := response.Header()[http.CanonicalHeaderKey(name)]; sent {
					t.Errorf("an answer with no lines sent %s: %q", name, got)
				}
			}
		})
	}
}

func TestAPrivateSnippetsLifetimeEndsWithItsProofOrItsToken(t *testing.T) {
	t.Parallel()
	ms := func(d time.Duration) *int64 { value := d.Milliseconds(); return &value }
	for _, c := range []struct {
		name  string
		aging github.Aging
		most  time.Duration
	}{
		{"a proof 50 minutes old", github.Aging{Kind: "proof", AgeMS: ms(50 * time.Minute)}, 10 * time.Minute},
		{"a token that expires in five minutes", github.Aging{Kind: "token", ExpiresInMS: ms(5 * time.Minute)}, 5 * time.Minute},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			connections := github.NewConnections(database.Pool, auth.SingleSigningKey("signing-key"))
			linked := githubtest.Link(t, connections, alice, githuboauth.User{ID: 10, Login: "alice"},
				githuboauth.Tokens{AccessToken: "throwaway_access", RefreshToken: "throwaway_refresh", AccessExpiresIn: 8 * time.Hour, RefreshExpiresIn: 24 * time.Hour})
			claim, won, err := github.Claim(t.Context(), database.Pool, repository, github.CacheKey("seed"))
			if err != nil || !won {
				t.Fatalf("claim the seed read: won %t, %v", won, err)
			}
			published, err := github.Publish(t.Context(), database.Pool, claim, github.Publication{
				RepositoryID: 3130, Decision: &github.Decision{Visibility: github.Private, DecidedAt: claim.StartedAt},
				Reader: &linked.ReaderKey, Proof: &github.Proof{Granted: true, MadeAt: claim.StartedAt},
				Files: []github.File{{Commit: commit, Path: "main.go", Content: "package main\n"}},
			})
			if err != nil || !published {
				t.Fatalf("publish the private file: %t, %v", published, err)
			}
			c.aging.Repository, c.aging.GitHubUserID, c.aging.Person = repository, "10", alice.Subject
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if aged, err := github.AgeForTest(t.Context(), tx, c.aging); err != nil || !aged {
				t.Fatalf("age the %s: %t, %v", c.aging.Kind, aged, err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}

			response := serve(t, Deps{Pool: database.Pool, Connections: connections, NamesRepository: named(true)}, snippetPath, ops.SnippetQuery{Blob: commit + "/main.go", From: 1}, nil)
			var answer wire.GitHubSnippetAnswer
			if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || answer.Snippet == nil || answer.Snippet.Lines[0] != "package main" {
				t.Fatalf("answered %d %s (%v), want the private line", response.Code, response.Body, err)
			}
			validity, err := strconv.ParseInt(response.Header().Get(contracts.GitHubSnippetValidityMSHeader), 10, 64)
			if left := time.Duration(validity) * time.Millisecond; err != nil || left > c.most || left < c.most-time.Minute {
				t.Errorf("the lines stay valid for %v (%v), want at most %v and no more than a minute less", left, err, c.most)
			}
		})
	}
}

func TestASnippetLinkAtASHA256CommitNamesItsCommit(t *testing.T) {
	t.Parallel()
	sha256Commit := strings.Repeat("c7", 32)
	for ref, want := range map[string]bool{
		sha256Commit:                  true,
		strings.ToUpper(sha256Commit): true,
		strings.Repeat("ab", 20):      true,
		sha256Commit[:63]:             false,
		strings.Repeat("ab", 21):      false,
		"main":                        false,
	} {
		if got := commitRef(ref); got != want {
			t.Errorf("commitRef(%q) = %v, want %v", ref, got, want)
		}
	}
}

package app_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	ops "github.com/sjawhar/envoy/dispatchops/github"
	wire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/github/githubtest"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// verifiedBrowser is a deployment whose browser sign-in names principal for each person.
type verifiedBrowser struct {
	identity.HeaderIdentity
	principal auth.Principal
}

func (v verifiedBrowser) Principal(*http.Request, string) (auth.Principal, bool, error) {
	return v.principal, true, nil
}

// asPerson sends each request as the person it names.
type asPerson string

func (person asPerson) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set(identity.UserHeader, string(person))
	return http.DefaultTransport.RoundTrip(request)
}

// TestGitHubsWritesAnswerTheirClientCall sends github's two writes from a Go client that holds only
// the operation values: one that takes nothing and answers a body, and one that takes a body and
// answers none.
func TestGitHubsWritesAnswerTheirClientCall(t *testing.T) {
	t.Parallel()
	database, broker := storetest.Open(t), events.NewBroker()
	keys, alice := auth.SingleSigningKey("client-signing-key"), auth.Principal{Issuer: "https://issuer.example", Subject: "alice"}
	documents := docs.New(docs.Deps{Store: database, Events: broker})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), documents); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	deps, err := api.NewDeps(api.DepsInput{
		Store: database, Events: broker, Docs: documents, GitHubTokenKeys: keys, TestHooksEnabled: true,
		Identity: verifiedBrowser{HeaderIdentity: identity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(database.Pool, keys, nil)}, principal: alice},
	})
	if err != nil {
		t.Fatalf("build the server's dependencies: %v", err)
	}
	mux := http.NewServeMux()
	testcleanup.Add(t, app.MountAPI(mux, t.Context(), deps).Wait)
	server := httptest.NewServer(mux)
	testcleanup.Add(t, server.Close)
	client := &http.Client{Transport: asPerson("alice")}

	linked := githubtest.Link(t, deps.GitHubConnections, alice, githuboauth.User{ID: 10, Login: "alice"}, githuboauth.Tokens{AccessToken: "throwaway_access"})
	disconnected, err := apptest.Call(t.Context(), ops.DisconnectAccount, client, server.URL, nil, nil, nil)
	if err != nil {
		t.Fatalf("disconnect the account: %v", err)
	}
	want := wire.GitHubAccountStatus{State: github.Unlinked, ConnectionGeneration: strconv.FormatInt(linked.ConnectionGeneration+1, 10)}
	if disconnected.Status != http.StatusOK || disconnected.Output.Body != want {
		t.Errorf("the disconnect answered %d %+v, want 200 %+v", disconnected.Status, disconnected.Output.Body, want)
	}

	const repository = "acme/widgets"
	githubtest.SeedPublic(t, database.Pool, repository, 3130, 0)
	hour := time.Hour.Milliseconds()
	aged, err := apptest.Call(t.Context(), ops.AgeState, client, server.URL, nil, nil, wire.GithubAgeInput{Kind: "visibility", Repository: repository, AgeMS: &hour})
	if err != nil || aged.Status != http.StatusNoContent {
		t.Fatalf("the age hook answered %d, %v; want 204", aged.Status, err)
	}
	record, found, err := github.AuthorityForTest(t.Context(), database.Pool, "visibility", repository, 0)
	if age := time.Since(record.ValidatedAt); err != nil || !found || age < 59*time.Minute || age > 61*time.Minute {
		t.Errorf("the visibility is %v old (found %t, %v), want one hour", age, found, err)
	}
}

func TestGitHubsTestHooksAreServedOnlyWithTheFlag(t *testing.T) {
	t.Parallel()
	for _, serving := range []struct {
		why     string
		options []apptest.Option
		served  bool
	}{
		{"with the flag", nil, true},
		{"without the flag", []apptest.Option{apptest.WithoutTestHooks()}, false},
	} {
		server := apptest.New(t, serving.options...)
		for _, sent := range []struct{ method, path, body string }{
			{http.MethodGet, "/api/v2/_test/github/authority?kind=generation&repository=acme/widgets", ""},
			{http.MethodPost, "/api/v2/_test/github/age", `{"kind":"visibility","repository":"acme/widgets","age_ms":1}`},
		} {
			request := httptest.NewRequestWithContext(t.Context(), sent.method, sent.path, strings.NewReader(sent.body))
			request.Header.Set(identity.UserHeader, "alice")
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.Mux.ServeHTTP(response, request)
			// apptest's server has no database, so a hook that it serves refuses with 503.
			if want := map[bool]int{true: http.StatusServiceUnavailable, false: http.StatusNotFound}[serving.served]; response.Code != want {
				t.Errorf("a server %s answered %s %s with %d %s, want %d", serving.why, sent.method, sent.path, response.Code, response.Body, want)
			}
		}
	}
}

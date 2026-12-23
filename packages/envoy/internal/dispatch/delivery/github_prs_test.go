package delivery

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// fakeInstallation is one entry fakeGitHub's installations field lists, for a test that exercises
// more than the single default installation (ListInstallations/ListInstallationRepositoriesByID).
type fakeInstallation struct {
	id        int64
	repos     []string
	suspended bool
}

// fakeGitHub is a minimal httptest stand-in for the GitHub App and REST APIs this package's
// fetchers call: installation resolution, token minting, and whatever read handlers a test
// installs on mux. Shared by github_prs_test.go and github_runs_test.go. Defaults to a full
// permission set (contents/actions/pull_requests all "read") and a single-repository
// installation ("acme/widgets") so an ordinary test needs no boilerplate; a test exercising a
// missing permission or a multi-repository installation overrides permissions/installationRepos
// before calling newTestClient.
type fakeGitHub struct {
	t                 *testing.T
	mux               *http.ServeMux
	installID         int64
	tokenMints        atomic.Int64
	permissions       map[string]string
	installationRepos []string
	// installations, when set, lists every installation GET /app/installations answers and backs
	// GET /installation/repositories' per-installation routing; nil means the single-installation
	// default (installID/installationRepos) everywhere, matching every test before this field
	// existed. Round 5's errgroup-concurrent cross-installation search mints several
	// installations' tokens at once, so tokenMints is atomic rather than a bare int.
	installations []fakeInstallation
	// tokenLifetime is how long a minted installation token lives, as expires_at tells the client;
	// zero is GitHub's hour. tokenExpiry records each minted token's expiry for tokenExpired.
	tokenLifetime time.Duration
	tokenExpiry   sync.Map
	// clock is the fake's time: a minted token expires tokenLifetime after clock's moment at its
	// mint, and tokenExpired reads clock's moment against that expiry. The real clock, unless a
	// test that outlives a token gives it a fake it moves (expiringTokens).
	clock clock.Clock
	// installationStatus, keyed by "owner/repo", answers that repository's installation lookup
	// with the status and GitHub's error body rather than the installation: 404 is a repository
	// the App is not installed on, or one deleted. answerInstallation sets it, under mu, since a
	// test changes it between passes. suspendedInstallation, keyed the same way, answers the
	// installation with a suspended_at, which GitHub sets while an owner has the App suspended:
	// the lookup finds it and no token can be minted for it.
	mu                    sync.Mutex
	installationStatus    map[string]int
	suspendedInstallation map[string]bool
}

// suspendInstallation makes the installation lookup of repo ("owner/repo") answer an installation
// GitHub has suspended.
func (f *fakeGitHub) suspendInstallation(repo string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.suspendedInstallation == nil {
		f.suspendedInstallation = map[string]bool{}
	}
	f.suspendedInstallation[repo] = true
}

// installationSuspended reports whether suspendInstallation named repo.
func (f *fakeGitHub) installationSuspended(repo string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.suspendedInstallation[repo]
}

// answerInstallation makes the installation lookup of repo ("owner/repo") answer status, and
// answer the installation again for a status of zero.
func (f *fakeGitHub) answerInstallation(repo string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.installationStatus == nil {
		f.installationStatus = map[string]int{}
	}
	f.installationStatus[repo] = status
}

// installationAnswer is the status answerInstallation set for repo, zero for none.
func (f *fakeGitHub) installationAnswer(repo string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.installationStatus[repo]
}

// tokenExpired reports whether r's bearer is an installation token this fake minted whose expiry
// has passed on the fake's clock: GitHub answers such a request 401 Bad credentials.
func (f *fakeGitHub) tokenExpired(r *http.Request) bool {
	expires, ok := f.tokenExpiry.Load(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	return ok && !f.clock.Now().Before(expires.(time.Time))
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	f := &fakeGitHub{
		t: t, mux: http.NewServeMux(), installID: 1,
		permissions:       map[string]string{"contents": "read", "actions": "read", "pull_requests": "read"},
		installationRepos: []string{"acme/widgets"},
		clock:             clock.Real(),
	}
	f.mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		if status := f.installationAnswer(r.PathValue("owner") + "/" + r.PathValue("repo")); status != 0 {
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
			return
		}
		answer := map[string]any{
			"id":          f.installID,
			"app_slug":    "delivery-test",
			"permissions": f.permissions,
		}
		if f.installationSuspended(r.PathValue("owner") + "/" + r.PathValue("repo")) {
			answer["suspended_at"] = "2026-11-30T00:00:00Z"
		}
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			f.t.Errorf("encode installation: %v", err)
		}
	})
	f.mux.HandleFunc("GET /app/installations", func(w http.ResponseWriter, r *http.Request) {
		installations := f.installations
		if installations == nil {
			installations = []fakeInstallation{{id: f.installID, repos: f.installationRepos}}
		}
		payload := make([]map[string]any, len(installations))
		for i, inst := range installations {
			payload[i] = map[string]any{
				"id": inst.id, "app_slug": "delivery-test",
				"account":     map[string]any{"login": fmt.Sprintf("account-%d", inst.id)},
				"permissions": f.permissions,
			}
			if inst.suspended {
				payload[i]["suspended_at"] = "2026-11-30T00:00:00Z"
			}
		}
		mustEncode(t, w, payload)
	})
	f.mux.HandleFunc("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		repos := f.installationRepos
		if f.installations != nil {
			id := installationIDFromToken(r)
			for _, inst := range f.installations {
				if inst.id == id {
					repos = inst.repos
					break
				}
			}
		}
		payload := make([]map[string]any, len(repos))
		for i, name := range repos {
			payload[i] = map[string]any{"full_name": name}
		}
		mustEncode(t, w, map[string]any{"total_count": len(payload), "repositories": payload})
	})
	f.mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		mints := f.tokenMints.Add(1)
		lifetime := f.tokenLifetime
		if lifetime == 0 {
			lifetime = time.Hour
		}
		token, expires := fmt.Sprintf("ghs_fake_%s_%d", r.PathValue("id"), mints), f.clock.Now().Add(lifetime)
		f.tokenExpiry.Store(token, expires)
		w.WriteHeader(http.StatusCreated)
		if err := json.NewEncoder(w).Encode(map[string]any{"token": token, "expires_at": expires.Format(time.RFC3339Nano)}); err != nil {
			f.t.Errorf("encode token: %v", err)
		}
	})
	return f
}

// installationIDFromToken recovers the installation id POST /app/installations/{id}/access_tokens
// encoded into its own fake token ("ghs_fake_<id>_<mint counter>"), so GET
// /installation/repositories can answer the asking installation's own repos rather than always
// the default one.
func installationIDFromToken(r *http.Request) int64 {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	parts := strings.Split(token, "_")
	if len(parts) < 3 {
		return 0
	}
	id, _ := strconv.ParseInt(parts[2], 10, 64)
	return id
}

func (f *fakeGitHub) handle(pattern string, handler http.HandlerFunc) {
	f.mux.HandleFunc(pattern, handler)
}

// newTestClient builds the App client this fake answers, with options (a shared rate limit,
// githubapp.WithLimits) where a test needs them.
func (f *fakeGitHub) newTestClient(options ...githubapp.Option) *githubapp.Client {
	f.t.Helper()
	return newAppClient(f.t, githubtest.Spec{Handle: f.mux.ServeHTTP}, options...)
}

// newHoldingClient is newTestClient, with options given before the deadline it adds, for a row
// whose fake holds a call while the row takes its next step, or answers a page so large that its
// read can pass 20 s on a loaded machine: each call the client sends ends only at the test's give-up
// (githubtest.RequestDeadlineAtTheGiveUp), or at the row's release or the caller's own end. At
// githubapp.RequestTimeout (20 s), the client's own bound on a call, it would give a held call up on
// its own, and ask again or fail it, while the row stages a step that needs the call held; and it
// would end a slow read with context.DeadlineExceeded, which the code under test records in place of
// the answer the row asserts.
func (f *fakeGitHub) newHoldingClient(options ...githubapp.Option) *githubapp.Client {
	f.t.Helper()
	return f.newTestClient(append(options, githubapp.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(f.t)))...)
}

// fixtureAppKey is the one App key every App client of this package's tests signs with
// (newAppClient), made once per test binary: no stand-in for GitHub here checks a signature, so no
// verdict reads which key signed, and a 2048-bit key made for each client cost each test that
// builds one more than the rest of its setup, the more so under -race on a loaded machine.
var fixtureAppKey = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })

// newAppClient is a GitHub App client, signed with the package's fixture key (fixtureAppKey), of
// the GitHub stand-in spec describes, with options where a test needs them.
func newAppClient(t *testing.T, spec githubtest.Spec, options ...githubapp.Option) *githubapp.Client {
	t.Helper()
	key, err := fixtureAppKey()
	if err != nil {
		t.Fatalf("generate fixture key: %v", err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	base := githubtest.Server(t, spec)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, base, options...)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if client == nil {
		t.Fatal("new client: got nil for a configured app")
	}
	return client
}

func mustEncode(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("encode response: %v", err)
	}
}

// refuseRequest answers a request a fake GitHub's handler cannot serve: it fails the test with
// t.Error, naming what the handler could not read, and answers 400. A handler runs on the fake
// server's goroutine, where t.Fatal would end that goroutine alone, so the handler returns after
// it, and the product's call then fails on the 400.
func refuseRequest(t *testing.T, w http.ResponseWriter, format string, args ...any) {
	t.Helper()
	message := fmt.Sprintf(format, args...)
	t.Error(message)
	http.Error(w, message, http.StatusBadRequest)
}

func ptrTime(s string) *time.Time {
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return &v
}

func TestFetchPullRequestMapsEveryField(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/42", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{
			"number":           42,
			"title":            "Add retries",
			"html_url":         "https://github.com/acme/widgets/pull/42",
			"user":             map[string]any{"login": "octocat"},
			"labels":           []map[string]any{{"name": "bug"}, {"name": "needs-review"}},
			"body":             "Fixes #7",
			"created_at":       "2024-01-01T00:00:00Z",
			"merged_at":        "2024-01-02T00:00:00Z",
			"merge_commit_sha": "deadbeef",
			"additions":        12,
			"deletions":        3,
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/42/commits", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("per_page"); got != "1" {
			t.Errorf("commits request per_page = %q, want 1", got)
		}
		mustEncode(t, w, []map[string]any{
			{
				"sha": "c0ffee",
				"commit": map[string]any{
					"author":    map[string]any{"date": "2023-12-30T10:00:00Z"},
					"committer": map[string]any{"date": "2023-12-30T11:00:00Z"},
				},
			},
			{
				"sha": "later",
				"commit": map[string]any{
					"author": map[string]any{"date": "2023-12-31T10:00:00Z"},
				},
			},
		})
	})
	client := fake.newTestClient()

	pr, err := FetchPullRequest(t.Context(), clock.Real(), client, "acme", "widgets", 42)
	if err != nil {
		t.Fatalf("FetchPullRequest: %v", err)
	}
	want := FetchedPullRequest{
		Number:         42,
		Title:          "Add retries",
		URL:            "https://github.com/acme/widgets/pull/42",
		Author:         "octocat",
		Labels:         []string{"bug", "needs-review"},
		CreatedAt:      *ptrTime("2024-01-01T00:00:00Z"),
		MergedAt:       ptrTime("2024-01-02T00:00:00Z"),
		MergeCommitSHA: new("deadbeef"),
		Additions:      new(12),
		Deletions:      new(3),
		Body:           "Fixes #7",
		FirstCommitAt:  ptrTime("2023-12-30T10:00:00Z"),
	}
	assertPullRequestsEqual(t, pr, want)
}

func TestFetchPullRequestUsesCommitterDateWhenAuthorIsAbsent(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/7", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": 7, "title": "x", "html_url": "u", "user": map[string]any{"login": "a"},
			"created_at": "2024-01-01T00:00:00Z", "merged_at": "2024-01-02T00:00:00Z",
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/7/commits", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, []map[string]any{
			{"sha": "nouser", "commit": map[string]any{"committer": map[string]any{"date": "2023-12-29T00:00:00Z"}}},
		})
	})
	client := fake.newTestClient()

	pr, err := FetchPullRequest(t.Context(), clock.Real(), client, "acme", "widgets", 7)
	if err != nil {
		t.Fatalf("FetchPullRequest: %v", err)
	}
	if pr.FirstCommitAt == nil || !pr.FirstCommitAt.Equal(*ptrTime("2023-12-29T00:00:00Z")) {
		t.Fatalf("FirstCommitAt = %v, want the committer date", pr.FirstCommitAt)
	}
}

func TestFetchPullRequestNoCommitsIsAnError(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/9", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{"number": 9, "title": "x", "html_url": "u", "user": map[string]any{"login": "a"}})
	})
	fake.handle("GET /repos/acme/widgets/pulls/9/commits", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, []map[string]any{})
	})
	client := fake.newTestClient()

	_, err := FetchPullRequest(t.Context(), clock.Real(), client, "acme", "widgets", 9)
	if err == nil {
		t.Fatal("FetchPullRequest: err = nil, want a malformed-commits error")
	}
}

func TestFetchPullRequestUpstream404IsWrappedNotPanic(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/404", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	client := fake.newTestClient()

	_, err := FetchPullRequest(t.Context(), clock.Real(), client, "acme", "widgets", 404)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("FetchPullRequest: err = %v, want an error naming the 404 status", err)
	}
}

func TestFetchPullRequestUpstream500IsWrapped(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/500", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"message":"boom"}`)
	})
	client := fake.newTestClient()

	_, err := FetchPullRequest(t.Context(), clock.Real(), client, "acme", "widgets", 500)
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("FetchPullRequest: err = %v, want an error naming the 500 status", err)
	}
}

// decodeGraphQLRequest reads the variables of a POST /graphql request's {query, variables} body,
// the shape every search test asserts against instead of REST search's URL query parameters. A body
// it cannot decode is refused (refuseRequest), and ok is false: the handler returns.
func decodeGraphQLRequest(t *testing.T, w http.ResponseWriter, r *http.Request) (variables map[string]any, ok bool) {
	t.Helper()
	var decoded struct {
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&decoded); err != nil {
		refuseRequest(t, w, "decode GraphQL request body: %v", err)
		return nil, false
	}
	return decoded.Variables, true
}

func searchNodeJSON(number int, title, author string, createdAt, mergedAt string) map[string]any {
	return map[string]any{
		"number":    number,
		"title":     title,
		"url":       fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
		"author":    map[string]any{"login": author},
		"createdAt": createdAt,
		"mergedAt":  mergedAt,
		"body":      "",
		"labels":    map[string]any{"nodes": []any{}},
	}
}

// searchResponseJSON wraps nodes in the GraphQL `data.search` envelope fetchSearchPage decodes.
func searchResponseJSON(issueCount int, nodes []map[string]any, hasNextPage bool, endCursor string) map[string]any {
	return map[string]any{
		"data": map[string]any{
			"search": map[string]any{
				"issueCount": issueCount,
				"pageInfo":   map[string]any{"hasNextPage": hasNextPage, "endCursor": endCursor},
				"nodes":      nodes,
			},
		},
	}
}

func TestSearchMergedPullRequestsBuildsTheQuery(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	var gotQuery string
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		variables, ok := decodeGraphQLRequest(t, w, r)
		if !ok {
			return
		}
		gotQuery, _ = variables["q"].(string)
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	client := fake.newTestClient()

	since := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	if _, err := SearchMergedPullRequests(t.Context(), clock.Real(), client, "acme", "widgets", []string{"alice", "bob"}, since, until); err != nil {
		t.Fatalf("SearchMergedPullRequests: %v", err)
	}

	want := "repo:acme/widgets is:pr is:merged merged:2024-01-01T00:00:00Z..2024-01-02T00:00:00Z author:alice author:bob"
	if gotQuery != want {
		t.Fatalf("search query = %q, want %q", gotQuery, want)
	}
}

func TestSearchMergedPullRequestsAcrossInstallationScopesToInstallationRepos(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.installationRepos = []string{"acme/widgets", "acme/other-widgets"}
	var gotQuery string
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		variables, ok := decodeGraphQLRequest(t, w, r)
		if !ok {
			return
		}
		gotQuery, _ = variables["q"].(string)
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	client := fake.newTestClient()

	since := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	// The fake's single default installation (fake.installationRepos) covers acme/widgets and
	// acme/other-widgets: the query itself must carry an explicit repo: qualifier for every
	// repository the installation's GET /installation/repositories lists, since an unqualified
	// query is NOT scoped by the authenticating token for public-repository content (it searches
	// all of public GitHub).
	if _, err := searchAllInstallations(t.Context(), client, []string{"alice", "bob"}, since, until); err != nil {
		t.Fatalf("SearchMergedPullRequestsAcrossInstallation: %v", err)
	}

	want := "repo:acme/widgets repo:acme/other-widgets is:pr is:merged merged:2024-01-01T00:00:00Z..2024-01-02T00:00:00Z author:alice author:bob"
	if gotQuery != want {
		t.Fatalf("search query = %q, want %q", gotQuery, want)
	}
}

// TestSearchMergedPullRequestsAcrossInstallationSearchesEveryInstallation proves S4: the search
// covers every live installation the App has, not only the one tokenOwner/tokenRepo resolves to --
// LEGION-294's population rule names no installation boundary, and Rev measured roughly a quarter
// of the real population living outside the deploy repository's own installation.
func TestSearchMergedPullRequestsAcrossInstallationSearchesEveryInstallation(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.installations = []fakeInstallation{
		{id: 1, repos: []string{"acme/widgets"}},
		{id: 2, repos: []string{"other-org/other-repo"}},
		{id: 3, repos: []string{"frozen/tools"}, suspended: true},
	}
	var mu sync.Mutex
	var queriesSeen []string
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		variables, ok := decodeGraphQLRequest(t, w, r)
		if !ok {
			return
		}
		q, _ := variables["q"].(string)
		mu.Lock()
		queriesSeen = append(queriesSeen, q)
		mu.Unlock()
		if strings.Contains(q, "other-org/other-repo") {
			node := searchNodeJSON(99, "feat: from the second installation", "alice", "2024-01-01T00:00:00Z", "2024-01-01T01:00:00Z")
			mustEncode(t, w, searchResponseJSON(1, []map[string]any{node}, false, ""))
			return
		}
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	client := fake.newTestClient()

	since := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	results, err := searchAllInstallations(t.Context(), client, []string{"alice"}, since, until)
	if err != nil {
		t.Fatalf("SearchMergedPullRequestsAcrossInstallation: %v", err)
	}

	if len(queriesSeen) != 2 || fake.tokenMints.Load() != 2 {
		t.Fatalf("made queries %v and minted %d tokens, want one query and mint for each live installation", queriesSeen, fake.tokenMints.Load())
	}
	if len(results) != 1 || results[0].Number != 99 {
		t.Fatalf("results = %+v, want exactly the PR found under the second installation", results)
	}
}

// An installation of more repositories than one search query names is searched in queries of at
// most 2,000 repo: qualifiers each, which together name each repository once. Each window is
// visited once, with what every query found in it, so the progress a caller records at the window
// holds for every repository of the installation.
func TestAnInstallationOfManyRepositoriesIsSearchedInQueriesOfAtMostTwoThousand(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	repos := make([]string, 4500)
	for i := range repos {
		repos[i] = fmt.Sprintf("acme/repo-%04d", i)
	}
	fake.installationRepos = repos
	var mu sync.Mutex
	named := map[string]int{}
	queries := 0
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		variables, ok := decodeGraphQLRequest(t, w, r)
		if !ok {
			return
		}
		q, _ := variables["q"].(string)
		var inQuery []string
		for _, field := range strings.Fields(q) {
			if repo, ok := strings.CutPrefix(field, "repo:"); ok {
				inQuery = append(inQuery, repo)
			}
		}
		if len(inQuery) == 0 || len(inQuery) > 2000 {
			refuseRequest(t, w, "a search query names %d repositories, want 1 to 2000", len(inQuery))
			return
		}
		mu.Lock()
		queries++
		for _, repo := range inQuery {
			named[repo]++
		}
		mu.Unlock()
		first, _ := strconv.Atoi(strings.TrimPrefix(inQuery[0], "acme/repo-"))
		node := searchNodeJSON(first+1, "feat: a change", "alice", "2024-01-01T00:00:00Z", "2024-01-01T01:00:00Z")
		mustEncode(t, w, searchResponseJSON(1, []map[string]any{node}, false, ""))
	})
	since := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	var visits [][]int
	err := SearchMergedPullRequestsAcrossInstallation(t.Context(), clock.Real(), fake.newTestClient(), []string{"alice"},
		func(int64) (time.Time, error) { return since, nil }, until, nil,
		func(_ githubapp.Installation, windowUntil time.Time, prs []FetchedPullRequest) error {
			numbers := make([]int, len(prs))
			for i, pr := range prs {
				numbers[i] = pr.Number
			}
			mu.Lock()
			defer mu.Unlock()
			if !windowUntil.Equal(until) {
				t.Errorf("a window ends at %s, want %s", windowUntil, until)
			}
			visits = append(visits, numbers)
			return nil
		})
	if err != nil {
		t.Fatalf("SearchMergedPullRequestsAcrossInstallation: %v", err)
	}
	twice := 0
	for _, count := range named {
		if count != 1 {
			twice++
		}
	}
	if queries != 3 || len(named) != len(repos) || twice != 0 {
		t.Fatalf("made %d queries naming %d of the %d repositories, %d of them more than once; want 3 queries naming each once", queries, len(named), len(repos), twice)
	}
	if len(visits) != 1 || !slices.Equal(visits[0], []int{1, 2001, 4001}) {
		t.Fatalf("visited windows %v, want one window holding the pull request each query found: [[1 2001 4001]]", visits)
	}
}

func TestSearchMergedPullRequestsPaginatesAcrossPages(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	var cursorsSeen []string
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		variables, ok := decodeGraphQLRequest(t, w, r)
		if !ok {
			return
		}
		after, _ := variables["after"].(string)
		cursorsSeen = append(cursorsSeen, after)
		switch after {
		case "":
			mustEncode(t, w, searchResponseJSON(150, repeatSearchNodes(100, 1), true, "cursor-100"))
		case "cursor-100":
			mustEncode(t, w, searchResponseJSON(150, repeatSearchNodes(50, 101), false, ""))
		default:
			refuseRequest(t, w, "unexpected cursor %q", after)
		}
	})
	client := fake.newTestClient()

	results, err := SearchMergedPullRequests(t.Context(), clock.Real(), client, "acme", "widgets", []string{"alice"},
		time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("SearchMergedPullRequests: %v", err)
	}
	if len(results) != 150 {
		t.Fatalf("len(results) = %d, want 150", len(results))
	}
	if len(cursorsSeen) != 2 || cursorsSeen[0] != "" || cursorsSeen[1] != "cursor-100" {
		t.Fatalf("cursors fetched = %v, want [\"\" cursor-100]", cursorsSeen)
	}
	if results[0].Number != 1 || results[149].Number != 150 {
		t.Fatalf("results not in page order: first=%d last=%d", results[0].Number, results[149].Number)
	}
	if mints := fake.tokenMints.Load(); mints != 1 {
		t.Fatalf("minted %d installation tokens over two pages, want 1", mints)
	}
}

// TestFetchCommitMessagesAsksForATokenPerPage: a pull request's history read asks for a token
// before each page it reads, of its commit list (up to maxCommitPages of them), of the pull
// request and of its comparison, so a page answered after the previous page's token expired is
// asked for with a new one. The comparison's pages after page 1 are under way together, so only
// its page 1 outlives the tokens minted before it: each later page is asked under a token minted
// once page 1 has answered.
func TestFetchCommitMessagesAsksForATokenPerPage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                string
		commits             int
		pull, list, compare int32
	}{
		{name: "a list under 250 commits", commits: 105, list: 2},
		{name: "a history past 250 commits", commits: 600, pull: 1, list: 3, compare: 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeGitHub(t)
			refuse, expired, outlive := expiringTokens(t, fake)
			h := &servedHistory{repo: "acme/widgets", number: 7, base: fmt.Sprintf("%040d", 0),
				history: historyOfLength(7, row.commits, func(int) string { return "feat: a step" }),
				fail: func(w http.ResponseWriter, r *http.Request, what string, page int) bool {
					if refuse(w, r) {
						return true
					}
					if what != "compare" || page == 1 {
						outlive()
					}
					return false
				}}
			calls := serveHistory(t, fake, h)
			messages, err := fetchCommitMessages(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", 7, historyOptions{head: h.headSHA()})
			if err != nil {
				t.Fatalf("fetchCommitMessages across a token's expiry: %v", err)
			}
			if len(messages) != row.commits || expired.Load() != 0 {
				t.Fatalf("read %d commit messages, want %d; %d requests carried an expired token, want none", len(messages), row.commits, expired.Load())
			}
			if calls.pull.Load() != row.pull || calls.list.Load() != row.list || calls.compare.Load() != row.compare {
				t.Fatalf("read the pull request %d times, %d list pages and %d comparison pages; want %d, %d and %d",
					calls.pull.Load(), calls.list.Load(), calls.compare.Load(), row.pull, row.list, row.compare)
			}
		})
	}
}

// TestAPullRequestsWholeHistoryIsRead: the history read (fetchCommitMessagesWithToken) answers a
// pull request's whole history, oldest first, or no history and a typed error, each row against a
// fake GitHub in the formats GitHub answered for #10593, with each request the fake served counted
// against the count the read answers, and a token asked for each page. GitHub lists a pull
// request's newest 250 commits at most and names no page after them, so a list of 250 is whole
// only where the pull request counts 250; past that the comparison of its base and head is the
// history, accepted only where it adds up to the pull request's count and head, holds every listed
// commit and holds at most maxHistoryCommits. A comparison that counts other than the pull request
// ends after its page 1, and a pull request GitHub counts at its cap is the process's load's to
// read, so a read with no history deadline asks no page of its comparison. GitHub failing to
// answer is the read's error and unanswered, and a rate limit goes back as one. A caller that holds
// the pull request's count, base and head makes no read of the pull request.
func TestAPullRequestsWholeHistoryIsRead(t *testing.T) {
	t.Parallel()
	const number = 4205
	base := fmt.Sprintf("%040d", 0)
	step := func(i int) string { return fmt.Sprintf("step %d", i) }
	// trailed is a history of 300 commits whose commit older is an older commit, outside the newest
	// 250, whose commit newer is one of the newest 250, and the trailers each carries.
	trailed := func(older, newer string) []githubapp.Commit {
		return historyOfLength(number, 300, func(i int) string {
			switch {
			case i == 10 && older != "":
				return "An older step\n\nDispatch: " + older
			case i == 280 && newer != "":
				return "A newer step\n\nDispatch: " + newer
			}
			return step(i)
		})
	}
	long := historyOfLength(number, 300, step)
	stray := githubapp.Commit{SHA: fmt.Sprintf("%040x", 0xdead), Message: "a commit of no list"}
	count := func(n int) *int { return &n }
	whole := func(err error) bool { return err == nil }
	incomplete := func(final bool) func(error) bool {
		return func(err error) bool {
			var short *commitListIncompleteError
			return errors.As(err, &short) && errors.Is(err, errCommitListIncomplete) && short.Number == number && short.Final == final
		}
	}
	tooLong := func(err error) bool {
		return errors.Is(err, githubapp.PageLimitError(maxHistoryCommits/comparePageSize))
	}
	status := func(code int) func(error) bool {
		return func(err error) bool {
			var refused *githubapp.StatusError
			return errors.As(err, &refused) && refused.Status == code
		}
	}
	limited := func(err error) bool { _, ok := githubapp.AsRateLimit(err); return ok }
	failing := func(what string, code int) func(http.ResponseWriter, *http.Request, string, int) bool {
		return func(w http.ResponseWriter, _ *http.Request, asked string, _ int) bool {
			if asked != what {
				return false
			}
			if code == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "60")
			}
			w.WriteHeader(code)
			return true
		}
	}
	for _, row := range []struct {
		name    string
		history *servedHistory
		// known says the caller holds the pull request's count, base and head.
		known bool
		// read says how the read ends: whole answers history's messages and no error.
		read func(error) bool
		// trailers is the commit trailer keys a whole history names, in commit order.
		trailers []string
		// refused is commitReadRefusedForGood of the read's error.
		refused bool
		// pull, list and compare are the requests the fake served; calls is what the read counts,
		// a page asked again after GitHub's timeout counted once.
		pull, list, compare int32
		calls               int
	}{
		{name: "a list under 250 commits", history: &servedHistory{history: historyOfLength(number, 30, step)},
			read: whole, list: 1, calls: 1},
		{name: "a list of 250 the pull request counts", history: &servedHistory{history: historyOfLength(number, 250, step)},
			read: whole, pull: 1, list: 3, calls: 4},
		{name: "a list of 250 whose count the caller holds", history: &servedHistory{history: historyOfLength(number, 250, step)}, known: true,
			read: whole, list: 3, calls: 3},
		{name: "an older trailer and a newer one", history: &servedHistory{history: trailed("GDGT-11", "GDGT-12")},
			read: whole, trailers: []string{"GDGT-11", "GDGT-12"}, pull: 1, list: 3, compare: 2, calls: 6},
		{name: "an older trailer and a newer one whose count, base and head the caller holds", history: &servedHistory{history: trailed("GDGT-11", "GDGT-12")}, known: true,
			read: whole, trailers: []string{"GDGT-11", "GDGT-12"}, list: 3, compare: 2, calls: 5},
		{name: "an older trailer alone of a held issue", history: &servedHistory{history: trailed("GDGT-11", "GDGT-9999")},
			read: whole, trailers: []string{"GDGT-11", "GDGT-9999"}, pull: 1, list: 3, compare: 2, calls: 6},
		{name: "a newer trailer alone", history: &servedHistory{history: trailed("", "GDGT-12")},
			read: whole, trailers: []string{"GDGT-12"}, pull: 1, list: 3, compare: 2, calls: 6},
		{name: "an older trailer, a newer one and a title that mentions a third", history: &servedHistory{history: trailed("GDGT-11", "GDGT-12"), title: "GDGT-13: the work"},
			read: whole, trailers: []string{"GDGT-11", "GDGT-12"}, pull: 1, list: 3, compare: 2, calls: 6},
		{name: "a comparison whose page 1 passes 1 MiB", history: capturedHistory(t),
			read: whole, pull: 1, list: 3, compare: 2, calls: 6},
		{name: "a merged pull request the comparison counts otherwise", history: &servedHistory{history: long, merged: true, compared: long[1:]},
			read: incomplete(true), refused: true, pull: 1, list: 3, compare: 1, calls: 5},
		{name: "an open pull request whose head is behind its base", history: &servedHistory{history: long, compared: []githubapp.Commit{}, status: "behind"},
			read: incomplete(false), pull: 1, list: 3, compare: 1, calls: 5},
		{name: "a comparison whose last commit is not the head", history: &servedHistory{history: long, compared: slices.Concat(long[:298], []githubapp.Commit{long[299], long[298]})},
			read: incomplete(false), pull: 1, list: 3, compare: 2, calls: 6},
		{name: "a listed commit the comparison lacks", history: &servedHistory{history: long, compared: slices.Concat(long[:200], []githubapp.Commit{stray}, long[201:])},
			read: incomplete(false), pull: 1, list: 3, compare: 2, calls: 6},
		{name: "a list whose head moved", history: &servedHistory{history: long, list: long[49:299]},
			read: incomplete(false), pull: 1, list: 3, calls: 4},
		{name: "a merged pull request whose list's head moved", history: &servedHistory{history: long, merged: true, list: long[49:299]},
			read: incomplete(true), refused: true, pull: 1, list: 3, calls: 4},
		{name: "a pull request GitHub counts at its cap, read with no history deadline", history: &servedHistory{history: long, merged: true, commits: count(githubCommitCap), total: count(githubCommitCap)},
			read: func(err error) bool { return errors.Is(err, errPastCapNeedsResultsRead) }, refused: true, pull: 1, list: 3, calls: 4},
		{name: "an open pull request whose count is under maxHistoryCommits", history: &servedHistory{history: long, total: count(maxHistoryCommits + 1)},
			read: tooLong, refused: true, pull: 1, list: 3, compare: 1, calls: 5},
		{name: "a comparison GitHub answers 502 at every try", history: &servedHistory{history: long, fail: failing("compare", http.StatusBadGateway)},
			read: status(http.StatusBadGateway), pull: 1, list: 3, compare: githubPageAttempts, calls: 5},
		{name: "a pull request GitHub answers 503", history: &servedHistory{history: long, fail: failing("pull", http.StatusServiceUnavailable)},
			read: status(http.StatusServiceUnavailable), pull: 1, list: 3, calls: 4},
		{name: "a comparison GitHub answers 429", history: &servedHistory{history: long, fail: failing("compare", http.StatusTooManyRequests)},
			read: limited, pull: 1, list: 3, compare: 1, calls: 5},
		{name: "a pull request GitHub answers 429", history: &servedHistory{history: long, fail: failing("pull", http.StatusTooManyRequests)},
			read: limited, pull: 1, list: 3, calls: 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := row.history
			h.repo, h.number = "acme/widgets", number
			if h.base == "" {
				h.base = base
			}
			fake := newFakeGitHub(t)
			calls := serveHistory(t, fake, h)
			client := fake.newTestClient()
			var asks atomic.Int32
			token := func() (string, error) {
				asks.Add(1)
				return client.RepositoryToken(t.Context(), "acme", "widgets")
			}
			options := historyOptions{head: h.headSHA()}
			if row.known {
				var payload pullRequestPayload
				if err := json.Unmarshal(mustMarshal(t, h.pullJSON(false)), &payload); err != nil {
					t.Fatalf("decode the pull request the caller holds: %v", err)
				}
				pull := historyOf(payload)
				if pull.commits == nil {
					t.Fatal("the pull request the caller holds names no count of its commits")
				}
				options.pull = &pull
			}
			messages, read, err := fetchCommitMessagesWithToken(t.Context(), noPageWaits{}, client, token, "acme", "widgets", number, options)
			if !row.read(err) {
				t.Fatalf("the read answered %d messages and %v; not the end the row names", len(messages), err)
			}
			if err == nil {
				if want := messagesOfCommits(h.history); !slices.Equal(messages, want) {
					t.Fatalf("the read answered %d messages, want the %d of the whole history, oldest first", len(messages), len(want))
				}
				if got := commitTrailerKeys(messages); !slices.Equal(got, row.trailers) {
					t.Errorf("the history's commit trailers name %q, want %q", got, row.trailers)
				}
			} else {
				if messages != nil {
					t.Errorf("the read failed with %v and answered %d messages, want none", err, len(messages))
				}
				if got := commitReadRefusedForGood(err); got != row.refused {
					t.Errorf("commitReadRefusedForGood(%v) = %t, want %t", err, got, row.refused)
				}
			}
			if got := [3]int32{calls.pull.Load(), calls.list.Load(), calls.compare.Load()}; got != [3]int32{row.pull, row.list, row.compare} {
				t.Errorf("the fake served %d pull request reads, %d list pages and %d comparison pages; want %d, %d and %d",
					got[0], got[1], got[2], row.pull, row.list, row.compare)
			}
			if read != row.calls || int(asks.Load()) != row.calls {
				t.Errorf("the read counted %d calls and asked %d tokens; want %d of each, a token for each page", read, asks.Load(), row.calls)
			}
		})
	}
}

// capturedHistory is a history in the commits GitHub's comparison of cybermonklabs/legion#10593
// answered on its first and last pages, as testdata holds them: page 1, its 250 oldest commits,
// then page 10, its 42 newest, a history of 292 commits from the pull request's base to its head,
// whose page 1 is padded to the bytes GitHub's page 1 measured (1,055,087, over 1 MiB). Captured
// on 2026-12-20 with
//
//	gh api repos/cybermonklabs/legion/pulls/10593
//	gh api -i 'repos/cybermonklabs/legion/pulls/10593/commits?per_page=100&page=3'
//	gh api -i 'repos/cybermonklabs/legion/compare/<base.sha>...<head.sha>?per_page=250&page=1'
//	gh api -i 'repos/cybermonklabs/legion/compare/<base.sha>...<head.sha>?per_page=250&page=10'
//
// and cut to the fields the history read decodes, each commit message replaced by neutral text of
// its length; page 1's files are left out, their 37,549 bytes and the page's whole length kept as
// files_bytes and page_bytes. GitHub's list page 3 held 50 commits and named no next page, the
// last of them the pull request's head, which page 10's last commit is too.
func capturedHistory(t *testing.T) *servedHistory {
	t.Helper()
	type page struct {
		Status  string `json:"status"`
		Total   int    `json:"total_commits"`
		Commits []struct {
			SHA    string `json:"sha"`
			Commit struct {
				Message string `json:"message"`
			} `json:"commit"`
		} `json:"commits"`
		PageBytes int `json:"page_bytes"`
	}
	read := func(name string, into any) {
		t.Helper()
		raw, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatalf("read the capture: %v", err)
		}
		if err := json.Unmarshal(raw, into); err != nil {
			t.Fatalf("decode testdata/%s: %v", name, err)
		}
	}
	var first, last page
	var pull pullRequestPayload
	var list []struct {
		SHA string `json:"sha"`
	}
	read("compare-10593-page-1.json", &first)
	read("compare-10593-page-10.json", &last)
	read("pull-10593.json", &pull)
	read("pull-10593-commits-page-3.json", &list)
	h := &servedHistory{base: pull.Base.SHA, status: first.Status, pageBytes: []int{first.PageBytes}}
	for _, commit := range append(first.Commits, last.Commits...) {
		h.history = append(h.history, githubapp.Commit{SHA: commit.SHA, Message: commit.Commit.Message})
	}
	if pull.Commits == nil || *pull.Commits != first.Total || len(first.Commits) != 250 || len(list) != 50 ||
		h.headSHA() != pull.Head.SHA || list[len(list)-1].SHA != pull.Head.SHA || first.PageBytes <= 1<<20 {
		t.Fatalf("the captures no longer say what capturedHistory reads of them: a count of %v against a total of %d, a page 1 of %d commits and %d bytes, a list page of %d, and heads %s, %s and %s",
			pull.Commits, first.Total, len(first.Commits), first.PageBytes, len(list), h.headSHA(), list[len(list)-1].SHA, pull.Head.SHA)
	}
	return h
}

// TestSearchMergedPullRequestsAcrossInstallationAsksForATokenPerPage: the reconcile's merged-PR
// search (SearchMergedPullRequestsAcrossInstallation, through searchOneInstallation's
// client.Token) reconciles each window's pull requests between pages, so it asks for a token per
// page, and a page answered after the previous page's token expired is asked for with a new one.
func TestSearchMergedPullRequestsAcrossInstallationAsksForATokenPerPage(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	refuse, expired, outlive := expiringTokens(t, fake)
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		if refuse(w, r) {
			return
		}
		variables, ok := decodeGraphQLRequest(t, w, r)
		if !ok {
			return
		}
		if after, _ := variables["after"].(string); after == "" {
			outlive()
			mustEncode(t, w, searchResponseJSON(150, repeatSearchNodes(100, 1), true, "cursor-100"))
			return
		}
		mustEncode(t, w, searchResponseJSON(150, repeatSearchNodes(50, 101), false, ""))
	})
	results, err := searchAllInstallations(t.Context(), fake.newTestClient(), []string{"alice"},
		time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("SearchMergedPullRequestsAcrossInstallation across a token's expiry: %v", err)
	}
	if len(results) != 150 || expired.Load() != 0 {
		t.Fatalf("found %d pull requests, want 150; %d requests carried an expired token, want none", len(results), expired.Load())
	}
}

func repeatSearchNodes(n, startNumber int) []map[string]any {
	nodes := make([]map[string]any, n)
	for i := range n {
		number := startNumber + i
		nodes[i] = searchNodeJSON(number, "t", "alice", "2024-01-01T00:00:00Z", "2024-01-01T01:00:00Z")
	}
	return nodes
}

func TestSearchMergedPullRequestsHalvesOnOverflowWithoutGapOrOverlap(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	type window struct{ since, until string }
	var windows []window
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		variables, ok := decodeGraphQLRequest(t, w, r)
		if !ok {
			return
		}
		q, _ := variables["q"].(string)
		// q contains "merged:<since>..<until>"; extract it for the window assertion.
		const marker = "merged:"
		idx := strings.Index(q, marker)
		if idx < 0 {
			refuseRequest(t, w, "query %q has no merged: qualifier", q)
			return
		}
		rangeText := strings.Fields(q[idx+len(marker):])[0]
		parts := strings.SplitN(rangeText, "..", 2)
		if len(parts) != 2 {
			refuseRequest(t, w, "merged range %q is not a..b", rangeText)
			return
		}
		windows = append(windows, window{parts[0], parts[1]})

		if rangeText == "2024-01-01T00:00:00Z..2024-01-02T00:00:00Z" {
			// The original, full window: answer with an overflowing issueCount so the caller
			// halves and recurses instead of paginating past 1,000.
			mustEncode(t, w, searchResponseJSON(1001, repeatSearchNodes(100, 1), false, ""))
			return
		}
		// Either half answers a small, final result.
		mustEncode(t, w, searchResponseJSON(1, repeatSearchNodes(1, 1), false, ""))
	})
	client := fake.newTestClient()

	since := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	results, err := SearchMergedPullRequests(t.Context(), clock.Real(), client, "acme", "widgets", []string{"alice"}, since, until)
	if err != nil {
		t.Fatalf("SearchMergedPullRequests: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("len(results) = %d, want 2 (one per half)", len(results))
	}
	if len(windows) != 3 {
		t.Fatalf("requests made = %d, want 3 (original + two halves)", len(windows))
	}
	// GitHub's merged:A..B qualifier is inclusive on BOTH ends, so the second half must start one
	// second after the midpoint (GitHub's own query granularity), not at the midpoint itself --
	// otherwise a PR merged exactly at the midpoint would be counted in both halves.
	mid := since.Add(until.Sub(since) / 2)
	first, second := windows[1], windows[2]
	if first.since != since.UTC().Format(time.RFC3339) || first.until != mid.UTC().Format(time.RFC3339) {
		t.Fatalf("first half = %+v, want [%s, %s]", first, since.UTC().Format(time.RFC3339), mid.UTC().Format(time.RFC3339))
	}
	wantSecondSince := mid.Add(time.Second).UTC().Format(time.RFC3339)
	if second.since != wantSecondSince || second.until != until.UTC().Format(time.RFC3339) {
		t.Fatalf("second half = %+v, want [%s, %s]", second, wantSecondSince, until.UTC().Format(time.RFC3339))
	}
}

func assertPullRequestsEqual(t *testing.T, got, want FetchedPullRequest) {
	t.Helper()
	if got.Number != want.Number || got.Title != want.Title || got.URL != want.URL || got.Author != want.Author ||
		got.Body != want.Body || !got.CreatedAt.Equal(want.CreatedAt) {
		t.Fatalf("got = %+v, want = %+v", got, want)
	}
	if (got.MergedAt == nil) != (want.MergedAt == nil) || (got.MergedAt != nil && !got.MergedAt.Equal(*want.MergedAt)) {
		t.Fatalf("MergedAt = %v, want %v", got.MergedAt, want.MergedAt)
	}
	if (got.MergeCommitSHA == nil) != (want.MergeCommitSHA == nil) || (got.MergeCommitSHA != nil && *got.MergeCommitSHA != *want.MergeCommitSHA) {
		t.Fatalf("MergeCommitSHA = %v, want %v", got.MergeCommitSHA, want.MergeCommitSHA)
	}
	if (got.Additions == nil) != (want.Additions == nil) || (got.Additions != nil && *got.Additions != *want.Additions) {
		t.Fatalf("Additions = %v, want %v", got.Additions, want.Additions)
	}
	if (got.Deletions == nil) != (want.Deletions == nil) || (got.Deletions != nil && *got.Deletions != *want.Deletions) {
		t.Fatalf("Deletions = %v, want %v", got.Deletions, want.Deletions)
	}
	if (got.FirstCommitAt == nil) != (want.FirstCommitAt == nil) || (got.FirstCommitAt != nil && !got.FirstCommitAt.Equal(*want.FirstCommitAt)) {
		t.Fatalf("FirstCommitAt = %v, want %v", got.FirstCommitAt, want.FirstCommitAt)
	}
	if len(got.Labels) != len(want.Labels) {
		t.Fatalf("Labels = %v, want %v", got.Labels, want.Labels)
	}
	for i := range got.Labels {
		if got.Labels[i] != want.Labels[i] {
			t.Fatalf("Labels = %v, want %v", got.Labels, want.Labels)
		}
	}
}

func TestSearchMergedPullRequestsLeavesCompletingFieldsNil(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, searchResponseJSON(1, []map[string]any{searchNodeJSON(5, "t", "alice", "2024-01-01T00:00:00Z", "2024-01-01T01:00:00Z")}, false, ""))
	})
	client := fake.newTestClient()

	results, err := SearchMergedPullRequests(t.Context(), clock.Real(), client, "acme", "widgets", []string{"alice"},
		time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("SearchMergedPullRequests: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("len(results) = %d, want 1", len(results))
	}
	pr := results[0]
	if pr.FirstCommitAt != nil || pr.MergeCommitSHA != nil || pr.Additions != nil || pr.Deletions != nil {
		t.Fatalf("search result carries a completing-fetch-only field: %+v", pr)
	}
	if pr.MergedAt == nil {
		t.Fatal("search result MergedAt is nil, want the pull_request.merged_at value")
	}
}

// TestSearchMergedPullRequestsNormalizesABotAuthorToRESTForm proves the fix for a bot-authored
// population PR reconcile was deleting on every pass: GraphQL's author.login for a bot-created
// pull request is the bare account name ("sjawhar-agent"), carrying no "[bot]" suffix, while
// REST's identical pull_request.user.login for the same account is "sjawhar-agent[bot]" --
// IsPopulationPR and delivery_settings.population_authors are both written and compared in
// REST's form, so an un-normalized GraphQL result never matches and reconcile.reconcilePullRequest
// calls DeletePullRequest on every bot-authored population PR the search finds.
func TestSearchMergedPullRequestsNormalizesABotAuthorToRESTForm(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		node := map[string]any{
			"number":    60,
			"title":     "feat: agent-authored change",
			"url":       "https://github.com/acme/widgets/pull/60",
			"author":    map[string]any{"login": "acme-agent", "__typename": "Bot"},
			"createdAt": "2024-01-01T00:00:00Z",
			"mergedAt":  "2024-01-01T01:00:00Z",
			"labels":    map[string]any{"nodes": []any{}},
		}
		mustEncode(t, w, searchResponseJSON(1, []map[string]any{node}, false, ""))
	})
	client := fake.newTestClient()

	results, err := SearchMergedPullRequests(t.Context(), clock.Real(), client, "acme", "widgets", []string{"acme-agent[bot]"},
		time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("SearchMergedPullRequests: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("len(results) = %d, want 1", len(results))
	}
	if results[0].Author != "acme-agent[bot]" {
		t.Fatalf("Author = %q, want the REST form %q (GitHub's GraphQL login carries no [bot] suffix)", results[0].Author, "acme-agent[bot]")
	}
}

// searchAllInstallations is SearchMergedPullRequestsAcrossInstallation for a test that wants
// every result at once, from one window start, rather than per-installation windows with their
// own recorded progress (reconcile_test.go's subject), on the real clock: no caller of it answers
// a page with GitHub's own timeout.
func searchAllInstallations(ctx context.Context, client *githubapp.Client, authors []string, since, until time.Time) ([]FetchedPullRequest, error) {
	var mu sync.Mutex
	var found []FetchedPullRequest
	err := SearchMergedPullRequestsAcrossInstallation(ctx, clock.Real(), client, authors,
		func(int64) (time.Time, error) { return since, nil }, until, nil,
		func(_ githubapp.Installation, _ time.Time, prs []FetchedPullRequest) error {
			mu.Lock()
			defer mu.Unlock()
			found = append(found, prs...)
			return nil
		})
	if err != nil {
		return nil, err
	}
	return found, nil
}

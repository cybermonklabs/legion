package delivery

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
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

// decodeGraphQLRequest reads the variables of a POST /graphql request.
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

// TestFetchCommitMessagesAsksForATokenPerPage: a pull request's commit pages, up to
// maxCommitPages of them, each ask for a token, so a page answered after the previous page's
// token expired is asked for with a new one.
func TestFetchCommitMessagesAsksForATokenPerPage(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	refuse, expired, outlive := expiringTokens(t, fake)
	fake.handle("GET /repos/acme/widgets/pulls/7/commits", func(w http.ResponseWriter, r *http.Request) {
		if refuse(w, r) {
			return
		}
		count := 100
		if r.URL.Query().Get("page") == "1" {
			outlive()
			githubtest.LinkNextPage(w, r, 2)
		} else {
			count = 5
		}
		commits := make([]map[string]any, count)
		for i := range commits {
			commits[i] = map[string]any{"commit": map[string]any{"message": "feat: a step"}}
		}
		mustEncode(t, w, commits)
	})
	messages, err := fetchCommitMessages(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", 7)
	if err != nil {
		t.Fatalf("fetchCommitMessages across a token's expiry: %v", err)
	}
	if len(messages) != 105 || expired.Load() != 0 {
		t.Fatalf("read %d commit messages, want 105; %d requests carried an expired token, want none", len(messages), expired.Load())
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

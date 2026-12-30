package delivery

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type fakeInstallation struct {
	id        int64
	repos     []string
	suspended bool
}

type fakeGitHub struct {
	t                     *testing.T
	mux                   *http.ServeMux
	installID             int64
	tokenMints            atomic.Int64
	permissions           map[string]string
	installationRepos     []string
	installations         []fakeInstallation
	scopedRepositoryID    int64
	tokenLifetime         time.Duration
	tokenExpiry           sync.Map
	clock                 clock.Clock
	mu                    sync.Mutex
	installationStatus    map[string]int
	suspendedInstallation map[string]bool
}

func (f *fakeGitHub) suspendInstallation(repo string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.suspendedInstallation == nil {
		f.suspendedInstallation = map[string]bool{}
	}
	f.suspendedInstallation[repo] = true
}

func (f *fakeGitHub) installationSuspended(repo string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.suspendedInstallation[repo]
}

func (f *fakeGitHub) answerInstallation(repo string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.installationStatus == nil {
		f.installationStatus = map[string]int{}
	}
	f.installationStatus[repo] = status
}

func (f *fakeGitHub) installationAnswer(repo string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.installationStatus[repo]
}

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
		answer := map[string]any{"token": token, "expires_at": expires}
		if f.scopedRepositoryID > 0 {
			var request struct {
				Permissions   map[string]string `json:"permissions"`
				RepositoryIDs []int64           `json:"repository_ids"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil && err != io.EOF {
				f.t.Errorf("decode scoped mint request: %v", err)
			}
			if len(request.Permissions) != 0 && len(request.RepositoryIDs) == 1 && request.RepositoryIDs[0] == f.scopedRepositoryID {
				answer["permissions"] = request.Permissions
				answer["repositories"] = []map[string]any{{"id": f.scopedRepositoryID, "full_name": f.installationRepos[0]}}
				answer["repository_selection"] = "selected"
			}
		}
		w.WriteHeader(http.StatusCreated)
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			f.t.Errorf("encode token: %v", err)
		}
	})
	return f
}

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

func (f *fakeGitHub) newTestClient(options ...githubapp.Option) *githubapp.Client {
	f.t.Helper()
	return newAppClient(f.t, githubtest.Spec{Handle: f.mux.ServeHTTP}, options...)
}

var (
	fakePullPath        = regexp.MustCompile(`^/repos/([^/]+/[^/]+)/pulls/(\d+)$`)
	fakeCommitPullsPath = regexp.MustCompile(`^/repos/([^/]+/[^/]+)/commits/[^/]+/pulls$`)
)

// withPullIDs answers as next does, with GitHub's ids on each pull request that a pull request
// read (`GET /repos/{o}/{r}/pulls/{n}`) or a commit's pull request list
// (`GET /repos/{o}/{r}/commits/{sha}/pulls`) answered without them, as GitHub always gives them
// (fillPullIDs). Every other request is answered as next answers it.
func withPullIDs(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		pull := fakePullPath.FindStringSubmatch(r.URL.Path)
		list := fakeCommitPullsPath.FindStringSubmatch(r.URL.Path)
		if r.Method != http.MethodGet || (pull == nil && list == nil) {
			next(w, r)
			return
		}
		recorded := httptest.NewRecorder()
		next(recorded, r)
		if pull != nil {
			writePullWithIDs(w, recorded, pull[1], pull[2])
			return
		}
		writeCommitPullsWithIDs(w, recorded, list[1])
	}
}

func writePullWithIDs(w http.ResponseWriter, recorded *httptest.ResponseRecorder, path, numberText string) {
	number, _ := strconv.Atoi(numberText)
	var pull map[string]any
	writeFilledAnswer(w, recorded, &pull, func() { fillPullIDs(pull, path, number) })
}

func writeCommitPullsWithIDs(w http.ResponseWriter, recorded *httptest.ResponseRecorder, path string) {
	var pulls []any
	writeFilledAnswer(w, recorded, &pulls, func() {
		for _, entry := range pulls {
			pull, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			number, _ := pull["number"].(json.Number)
			n, _ := number.Int64()
			fillPullIDs(pull, path, int(n))
		}
	})
}

// writeFilledAnswer writes recorded's answer: a 200 whose JSON decodes into answer is written as
// fill leaves answer, and any other answer as recorded.
func writeFilledAnswer(w http.ResponseWriter, recorded *httptest.ResponseRecorder, answer any, fill func()) {
	body := recorded.Body.Bytes()
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if recorded.Code == http.StatusOK && decoder.Decode(answer) == nil {
		fill()
		if filled, err := json.Marshal(answer); err == nil {
			body = filled
		}
	}
	maps.Copy(w.Header(), recorded.Header())
	w.Header().Del("Content-Length")
	w.WriteHeader(recorded.Code)
	_, _ = w.Write(body)
}

// fillPullIDs gives pull, one pull request of GitHub's answer asked of the repository path, each
// of GitHub's ids it names none of, as GitHub always names them: its base repository's
// (testRepositoryID of the base repository's name, or of path where the answer names none) and
// its own (testPullRequestID). An id the answer names stays its own, and only ids are added: the
// base repository's name, the head repository and every other field stay as answered.
func fillPullIDs(pull map[string]any, path string, number int) {
	if pull == nil {
		return
	}
	base, _ := pull["base"].(map[string]any)
	if base == nil {
		base = map[string]any{}
		pull["base"] = base
	}
	repo, _ := base["repo"].(map[string]any)
	if repo == nil {
		repo = map[string]any{}
		base["repo"] = repo
	}
	name, named := repo["full_name"].(string)
	if !named {
		name = path
	}
	if repo["id"] == nil {
		repo["id"] = testRepositoryID(name)
	}
	if pull["id"] == nil {
		pull["id"] = testPullRequestID(name, number)
	}
}

func (f *fakeGitHub) newHoldingClient(options ...githubapp.Option) *githubapp.Client {
	f.t.Helper()
	return f.newTestClient(append(options, githubapp.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(f.t)))...)
}

var fixtureAppKey = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })

func newAppClient(t *testing.T, spec githubtest.Spec, options ...githubapp.Option) *githubapp.Client {
	t.Helper()
	key, err := fixtureAppKey()
	if err != nil {
		t.Fatalf("generate fixture key: %v", err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	if spec.Handle != nil {
		spec.Handle = withPullIDs(spec.Handle)
	}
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// TestAPullRequestHistoryReadAsksForATokenPerPage: a pull request's commit pages, up to
// maxCommitPages of them, each ask for a token, so a page answered after the previous page's
// token expired is asked for with a new one. A list of 105 commits that ends at the head is the
// whole history, and the read asks for no comparison.
func TestAPullRequestHistoryReadAsksForATokenPerPage(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	refuse, expired, outlive := expiringTokens(t, fake)
	fake.handle("GET /repos/acme/widgets/pulls/7/commits", func(w http.ResponseWriter, r *http.Request) {
		if refuse(w, r) {
			return
		}
		from, count := 0, 100
		if r.URL.Query().Get("page") == "1" {
			outlive()
			githubtest.LinkNextPage(w, r, 2)
		} else {
			from, count = 100, 5
		}
		commits := make([]map[string]any, count)
		for i := range commits {
			commits[i] = map[string]any{"sha": fmt.Sprintf("%040x", from+i+1), "commit": map[string]any{"message": "feat: a step"}}
		}
		mustEncode(t, w, commits)
	})
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		refuseRequest(t, w, "the read of a 105-commit history asked for a comparison")
	})
	client := fake.newTestClient()
	token := func() (string, error) { return client.RepositoryToken(t.Context(), "acme", "widgets") }
	messages, calls, err := readPullRequestHistory(t.Context(), clock.Real(), slog.New(slog.DiscardHandler), client, token, "acme", "widgets", 7,
		pullHistory{head: fmt.Sprintf("%040x", 105)}, nil)
	if err != nil {
		t.Fatalf("readPullRequestHistory across a token's expiry: %v", err)
	}
	if len(messages) != 105 || calls != 2 || expired.Load() != 0 {
		t.Fatalf("read %d commit messages in %d calls, want 105 in 2; %d requests carried an expired token, want none", len(messages), calls, expired.Load())
	}
}

// TestCommitMessageReadsAsksGitHubOnceForEachKey: a second attribution of one request takes the
// first's answer or its error, for a pull request's own list and for the comparison that readAt makes
// where that list is of another head.
func TestCommitMessageReadsAsksGitHubOnceForEachKey(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	var asks atomic.Int64
	commit := func(sha, message string) map[string]any {
		return map[string]any{"sha": sha, "commit": map[string]any{"message": message}}
	}
	fake.handle("GET /repos/acme/widgets/pulls/7/commits", func(w http.ResponseWriter, _ *http.Request) {
		asks.Add(1)
		mustEncode(t, w, []map[string]any{commit("moved", "feat: a later head")})
	})
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		asks.Add(1)
		mustEncode(t, w, map[string]any{"commits": []map[string]any{commit("head", "feat: this head")}})
	})
	fake.handle("GET /repos/acme/widgets/pulls/8/commits", func(w http.ResponseWriter, _ *http.Request) {
		asks.Add(1)
		w.WriteHeader(http.StatusNotFound)
	})
	client := fake.newTestClient()
	token := func() (string, error) { return client.RepositoryToken(t.Context(), "acme", "widgets") }
	var memo CommitMessageReads
	for _, row := range []struct {
		number  int
		want    []string
		refused bool
	}{
		{number: 7, want: []string{"feat: this head"}},
		{number: 8, refused: true},
	} {
		read := func() ([]string, error) {
			return memo.readAt(t.Context(), clock.Real(), client, token, "acme", "widgets", row.number,
				commitHead{sha: "head", base: "main", baseRead: true})
		}
		first, firstErr := read()
		if !slices.Equal(first, row.want) || (firstErr != nil) != row.refused {
			t.Fatalf("the first read of #%d = %q, %v; want %q, refused %v", row.number, first, firstErr, row.want, row.refused)
		}
		sent := asks.Load()
		again, againErr := read()
		if !slices.Equal(again, first) || !errors.Is(againErr, firstErr) {
			t.Errorf("the second read of #%d = %q, %v; want the first's %q, %v", row.number, again, againErr, first, firstErr)
		}
		if more := asks.Load() - sent; more != 0 {
			t.Errorf("the second read of #%d asked GitHub %d more times, want 0", row.number, more)
		}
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

// TestAPullRequestsWholeHistoryIsRead: the delivery steps' history read (readPullRequestHistory)
// answers a pull request's whole history, oldest first, or no history and a typed error, each row
// against a fake GitHub in the formats GitHub answered for #10593, with each request the fake served
// counted against the count the read answers, and a token asked for each page. GitHub lists a pull
// request's newest 250 commits at most and names no page after them, so a list of 250 is whole only
// where the pull request counts 250; past that GitHub's comparison of the base and the head is the
// history, whatever head the list ended at, accepted only where it adds up to the pull request's
// count, ends at its head and holds at most maxHistoryCommits. A comparison that counts other than
// the pull request ends after its page 1. GitHub failing to answer is the read's error, and a rate
// limit goes back as one.
func TestAPullRequestsWholeHistoryIsRead(t *testing.T) {
	t.Parallel()
	const number = 4205
	step := func(i int) string { return fmt.Sprintf("step %d", i) }
	trailed := func(older, newer string) []historyCommit {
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
	failingAll := func(what string, code int) func(http.ResponseWriter, *http.Request, string, int) bool {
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
		name          string
		history       *servedHistory
		read          func(error) bool
		trailers      []string
		refused       bool
		list, compare int32
		pages         int
	}{
		{name: "a list under 250 commits", history: &servedHistory{history: historyOfLength(number, 30, step)}, read: whole, list: 1},
		{name: "a list of 250 the pull request counts", history: &servedHistory{history: historyOfLength(number, 250, step)}, read: whole, list: 3},
		{name: "an older trailer and a newer one", history: &servedHistory{history: trailed("GDGT-11", "GDGT-12")},
			read: whole, trailers: []string{"GDGT-11", "GDGT-12"}, list: 3, compare: 2},
		{name: "a newer trailer alone", history: &servedHistory{history: trailed("", "GDGT-12")},
			read: whole, trailers: []string{"GDGT-12"}, list: 3, compare: 2},
		{name: "the 2,292 commits of #10593, whose comparison's page 1 passes 1 MiB", history: capturedHistory(t), read: whole, list: 3, compare: 10},
		{name: "a list whose head moved reads the comparison of the head", history: &servedHistory{history: long, list: long[49:299]}, read: whole, list: 3, compare: 2},
		{name: "a merged pull request the comparison counts otherwise", history: &servedHistory{history: long, merged: true, compared: long[1:]},
			read: incomplete(true), refused: true, list: 3, compare: 1},
		{name: "an open pull request whose head is behind its base", history: &servedHistory{history: long, compared: []historyCommit{}, status: "behind"},
			read: incomplete(false), list: 3, compare: 1},
		{name: "a comparison whose last commit is not the head", history: &servedHistory{history: long, compared: slices.Concat(long[:298], []historyCommit{long[299], long[298]})},
			read: incomplete(false), list: 3, compare: 2},
		{name: "a comparison past maxHistoryCommits", history: &servedHistory{history: long, merged: true, commits: count(maxHistoryCommits + 1), total: count(maxHistoryCommits + 1)},
			read: tooLong, refused: true, list: 3, compare: 1},
		{name: "a comparison GitHub answers 502 at every try", history: &servedHistory{history: long, fail: failingAll("compare", http.StatusBadGateway)},
			read: status(http.StatusBadGateway), list: 3, compare: githubPageAttempts, pages: 4},
		{name: "a comparison GitHub answers 429", history: &servedHistory{history: long, fail: failingAll("compare", http.StatusTooManyRequests)},
			read: limited, list: 3, compare: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := row.history
			h.repo, h.number = "acme/widgets", number
			if h.base == "" {
				h.base = fmt.Sprintf("%040d", 0)
			}
			fake := newFakeGitHub(t)
			calls := serveHistory(t, fake, h)
			client := fake.newTestClient()
			var asks atomic.Int32
			token := func() (string, error) {
				asks.Add(1)
				return client.RepositoryToken(t.Context(), "acme", "widgets")
			}
			var payload pullRequestPayload
			if err := json.Unmarshal(mustMarshal(t, h.pullJSON(false)), &payload); err != nil {
				t.Fatalf("decode the pull request the caller holds: %v", err)
			}
			messages, read, err := readPullRequestHistory(t.Context(), noPageWaits{}, slog.New(slog.DiscardHandler), client, token, "acme", "widgets", number, historyOf(payload), nil)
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
			if got := [3]int32{calls.pull.Load(), calls.list.Load(), calls.compare.Load()}; got != [3]int32{0, row.list, row.compare} {
				t.Errorf("the fake served %d pull request reads, %d list pages and %d comparison pages; want none, %d and %d",
					got[0], got[1], got[2], row.list, row.compare)
			}
			pages := cmp.Or(row.pages, int(row.list+row.compare))
			if read != pages || int(asks.Load()) != pages {
				t.Errorf("the read counted %d calls and asked %d tokens; want %d of each, a token for each page", read, asks.Load(), pages)
			}
		})
	}
}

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
	h := &servedHistory{base: pull.Base.SHA, status: first.Status, pageBytes: []int{first.PageBytes}, merged: true}
	for _, commit := range first.Commits {
		h.history = append(h.history, historyCommit{sha: commit.SHA, message: commit.Commit.Message})
	}
	between := first.Total - len(first.Commits) - len(last.Commits)
	for i := range between {
		h.history = append(h.history, historyCommit{sha: fmt.Sprintf("%040x", 0x10593000+i), message: fmt.Sprintf("a step between the captured pages, %d", i)})
	}
	for _, commit := range last.Commits {
		h.history = append(h.history, historyCommit{sha: commit.SHA, message: commit.Commit.Message})
	}
	if pull.Commits == nil || *pull.Commits != first.Total || len(h.history) != first.Total || len(first.Commits) != 250 || len(list) != 50 ||
		h.headSHA() != pull.Head.SHA || list[len(list)-1].SHA != pull.Head.SHA || first.PageBytes <= 1<<20 ||
		pull.Head.SHA != "fcd63539538be5fd8e2d42d49ef81eeaad0239a6" {
		t.Fatalf("the captures no longer say what capturedHistory reads of them: a count of %v against a total of %d and %d commits, a page 1 of %d commits and %d bytes, a list page of %d, and heads %s, %s and %s",
			pull.Commits, first.Total, len(h.history), len(first.Commits), first.PageBytes, len(list), h.headSHA(), list[len(list)-1].SHA, pull.Head.SHA)
	}
	return h
}

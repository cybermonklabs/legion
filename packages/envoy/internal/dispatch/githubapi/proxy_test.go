package githubapi

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type fakeGitHub struct {
	mu            sync.Mutex
	installations map[string]int64
	reads         []string
	lookups       int
	mint          http.HandlerFunc
	read          http.HandlerFunc
	expiresIn     time.Duration
	// permissions is what the installation grants; a mint grants what it asks of them.
	permissions map[string]string
}

type limitedAnswer struct {
	status int
	header http.Header
}

func (a *limitedAnswer) handle(w http.ResponseWriter, _ *http.Request) {
	if a.status == http.StatusForbidden && a.header.Get("X-RateLimit-Remaining") != "0" {
		githubtest.WriteSecondaryLimit(w, a.header.Get("Retry-After"))
		return
	}
	for name, values := range a.header {
		w.Header()[name] = values
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(a.status)
	fmt.Fprint(w, `{"message":"API rate limit exceeded for installation."}`)
}

func answering(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("X-GitHub-Request-Id", "req-1")
		fmt.Fprint(w, body)
	}
}

func (f *fakeGitHub) handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.lookups++
		f.mu.Unlock()
		id, ok := f.installations[r.PathValue("owner")+"/"+r.PathValue("repo")]
		if !ok {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "app_slug": "envoy", "permissions": f.permissions})
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		if f.mint != nil {
			f.mint(w, r)
			return
		}
		var asked struct {
			Permissions map[string]string `json:"permissions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&asked)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_installation_" + r.PathValue("id"), "expires_at": time.Now().Add(f.expiresIn), "permissions": asked.Permissions})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.reads = append(f.reads, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
		f.mu.Unlock()
		switch {
		case f.read != nil:
			f.read(w, r)
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			answering(`{"total_count":1,"workflow_runs":[{"id":5,"check_suite_id":6,"event":"push","name":"CI","path":".github/workflows/ci.yml"}]}`)(w, r)
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			answering(checkRunsAnswer)(w, r)
		default:
			answering(`{"state":"open","title":"Ship it"}`)(w, r)
		}
	})
	return mux
}

func (f *fakeGitHub) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reads...)
}

func (f *fakeGitHub) lookedUp() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lookups
}

func newProxyRig(t *testing.T, options ...githubapp.Option) (*githubapp.Client, *fakeGitHub) {
	t.Helper()
	fake := &fakeGitHub{installations: map[string]int64{"acme/web": 11}, expiresIn: time.Hour,
		permissions: map[string]string{"pull_requests": "read", "checks": "read", "actions": "read"}}
	base := githubtest.Server(t, githubtest.Spec{Handle: fake.handler(t).ServeHTTP})
	_, pemText := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.proxy", PEM: pemText}, base, options...)
	if err != nil {
		t.Fatalf("githubapp.New: %v", err)
	}
	return client, fake
}

func seesEveryRepository(string, string) (Gate, error) { return Gate{}, nil }

func proxy(client *githubapp.Client, method, target string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	ProxyREST(response, httptest.NewRequest(method, target, nil), client, nil, seesEveryRepository)
	return response
}

func errorCode(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	code, _ := errorBody(t, response)
	return code
}

func errorBody(t *testing.T, response *httptest.ResponseRecorder) (code, message string) {
	t.Helper()
	var body struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", response.Body.String(), err)
	}
	return body.Code, body.Error
}

const (
	checkRunsAnswer = `{"total_count":1,"check_runs":[{"id":3,"name":"build","node_id":"CR_3","head_sha":"` + headSHA + `",` +
		`"status":"completed","conclusion":"success","started_at":"2026-11-29T10:00:00Z","completed_at":"2026-11-29T10:05:00Z",` +
		`"html_url":"https://github.com/acme/web/runs/3","output":{"title":"Build","summary":"Built in 5 minutes","text":null,"annotations_count":0},` +
		`"check_suite":{"id":6},"app":{"id":15368,"slug":"github-actions","name":"GitHub Actions","owner":{"login":"github"}},"pull_requests":[]}]}`
	checkRunsTrimmed = `{"check_runs":[{"id":3,"name":"build","status":"completed","conclusion":"success","app":{"id":15368},"check_suite":{"id":6}}]}` + "\n"
)

const headSHA = "0123456789abcdef0123456789abcdef01234567"

func TestProxyReadsTheRepositoryAsItsAppInstallation(t *testing.T) {
	client, fake := newProxyRig(t)
	for _, path := range []string{
		"repos/acme/web/pulls/7",
		"repos/acme/web/issues/8",
		"repos/acme/web/commits/0123abcd/check-runs?per_page=100",
		"repos/acme/web/actions/runs?head_sha=" + headSHA,
		"repos/acme/web/actions/runs?head_sha=" + headSHA + "&per_page=100&page=2",
		"repos/acme/web/actions/runs?page=3&head_sha=" + headSHA,
	} {
		response := proxy(client, http.MethodGet, "/api/github/rest/"+path)
		wantBody, wantContentType := `{"state":"open","title":"Ship it"}`, "application/json; charset=utf-8"
		switch {
		case strings.Contains(path, "/actions/runs?"):
			wantBody, wantContentType = `{"total_count":1,"workflow_runs":[{"check_suite_id":6,"event":"push","path":".github/workflows/ci.yml"}]}`+"\n", "application/json"
		case strings.Contains(path, "/check-runs?"):
			wantBody, wantContentType = checkRunsTrimmed, "application/json"
		}
		if response.Code != http.StatusOK || response.Body.String() != wantBody {
			t.Fatalf("GET %s: status %d body %s, want GitHub's answer", path, response.Code, response.Body.String())
		}
		if contentType := response.Header().Get("Content-Type"); contentType != wantContentType {
			t.Errorf("GET %s: Content-Type %q, want %q", path, contentType, wantContentType)
		}
	}
	want := []string{
		"GET /repos/acme/web/pulls/7 Bearer ghs_installation_11",
		"GET /repos/acme/web/issues/8 Bearer ghs_installation_11",
		"GET /repos/acme/web/commits/0123abcd/check-runs?per_page=100 Bearer ghs_installation_11",
		"GET /repos/acme/web/actions/runs?head_sha=" + headSHA + " Bearer ghs_installation_11",
		"GET /repos/acme/web/actions/runs?head_sha=" + headSHA + "&per_page=100&page=2 Bearer ghs_installation_11",
		"GET /repos/acme/web/actions/runs?page=3&head_sha=" + headSHA + " Bearer ghs_installation_11",
	}
	if seen := fake.seen(); strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("GitHub saw:\n%s\nwant:\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
}

func TestProxyPassesOnOnlyTheWorkflowRunFieldsTheWebAppReads(t *testing.T) {
	client, fake := newProxyRig(t)
	fake.read = answering(`{"total_count":2,"workflow_runs":[` +
		`{"id":901,"check_suite_id":7001,"event":"pull_request","name":"CI","path":".github/workflows/ci.yml","status":"completed","conclusion":"success",` +
		`"head_sha":"` + headSHA + `","head_branch":"feature","html_url":"https://github.com/acme/web/actions/runs/901",` +
		`"head_commit":{"id":"` + headSHA + `","message":"Rotate the staging credentials","author":{"name":"Pat Doe","email":"pat.doe@example.com"}},` +
		`"repository":{"id":42,"full_name":"acme/web","private":true},"actor":{"login":"patdoe","id":77}},` +
		`{"id":902,"check_suite_id":7002,"event":"push","name":"Deploy","path":".github/workflows/deploy.yml","run_attempt":2,"workflow_id":31,` +
		`"head_commit":{"message":"Rotate the staging credentials","author":{"email":"pat.doe@example.com"}},` +
		`"repository":{"full_name":"acme/web"},"actor":{"login":"patdoe"}}]}`)

	response := proxy(client, http.MethodGet, "/api/github/rest/repos/acme/web/actions/runs?head_sha="+headSHA)
	want := `{"total_count":2,"workflow_runs":[{"check_suite_id":7001,"event":"pull_request","path":".github/workflows/ci.yml"},{"check_suite_id":7002,"event":"push","path":".github/workflows/deploy.yml"}]}` + "\n"
	if response.Code != http.StatusOK || response.Body.String() != want {
		t.Fatalf("workflow runs: status %d body %s, want only the fields the web app reads:\n%s", response.Code, response.Body.String(), want)
	}
	if contentType := response.Header().Get("Content-Type"); contentType != "application/json" {
		t.Errorf("workflow runs: Content-Type %q, want application/json", contentType)
	}
	for _, extra := range []string{"pat.doe@example.com", "Rotate the staging credentials", "head_commit", "repository", "actor", "patdoe", "html_url", "901"} {
		if strings.Contains(response.Body.String(), extra) {
			t.Errorf("workflow runs: body %s carries %q", response.Body.String(), extra)
		}
	}
}

func TestProxyRejectsAResponseLargerThanTheGitHubLimit(t *testing.T) {
	client, fake := newProxyRig(t)
	fake.read = answering(strings.Repeat("x", 1<<20+1))

	response := proxy(client, http.MethodGet, "/api/github/rest/repos/acme/web/pulls/7")
	if response.Code != http.StatusBadGateway || errorCode(t, response) != "GITHUB_UPSTREAM" ||
		!strings.Contains(response.Body.String(), "1048576-byte limit") {
		t.Fatalf("oversized GitHub response: status %d body %s, want 502 naming the response limit", response.Code, response.Body.String())
	}
}

func TestProxyTrimsAPageOfWorkflowRunsLargerThanTheGeneralLimit(t *testing.T) {
	client, fake := newProxyRig(t)
	padding := strings.Repeat("p", 12800)
	runs := make([]string, 100)
	for i := range runs {
		runs[i] = fmt.Sprintf(`{"check_suite_id":%d,"event":"pull_request","name":"CI","path":".github/workflows/ci.yml","head_commit":{"message":%q}}`, 7000+i, padding)
	}
	body := `{"total_count":100,"workflow_runs":[` + strings.Join(runs, ",") + `]}`
	if len(body) <= 1<<20 {
		t.Fatalf("fixture is %d bytes, want more than 1 MiB", len(body))
	}
	fake.read = answering(body)

	response := proxy(client, http.MethodGet, "/api/github/rest/repos/acme/web/actions/runs?head_sha="+headSHA+"&per_page=100&page=1")
	var got struct {
		TotalCount   int              `json:"total_count"`
		WorkflowRuns []map[string]any `json:"workflow_runs"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &got) != nil {
		t.Fatalf("a workflow-runs page over 1 MiB: status %d body %.200s, want 200 and the trimmed runs", response.Code, response.Body.String())
	}
	if got.TotalCount != 100 || len(got.WorkflowRuns) != 100 || response.Body.Len() > 10_000 {
		t.Fatalf("trimmed page: total %d, %d runs, %d bytes; want 100, 100 and a few KB", got.TotalCount, len(got.WorkflowRuns), response.Body.Len())
	}
}

func TestProxyRefusesEveryMethodButGET(t *testing.T) {
	client, fake := newProxyRig(t)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead} {
		response := proxy(client, method, "/api/github/rest/repos/acme/web/pulls/7")
		if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != http.MethodGet {
			t.Errorf("%s: status %d Allow %q, want 405 Allow GET", method, response.Code, response.Header().Get("Allow"))
		}
	}
	if seen := fake.seen(); len(seen) != 0 {
		t.Fatalf("a refused method reached GitHub: %q", seen)
	}
}

func TestProxyRefusesAPathTheWebAppDoesNotRead(t *testing.T) {
	client, fake := newProxyRig(t)
	for _, path := range []string{
		"user",
		"repos/acme/web",
		"repos/acme/web/contents/.env",
		"repos/acme/web/pulls/7/files",
		"repos/acme/web/pulls/x",
		"repos/acme/web/pulls/7/../../contents/.env",
		"repos/acme/../other/pulls/7",
		"graphql",
		"repos/acme/web/pulls/7?per_page=100",
		"repos/acme/web/issues/8?state=all",
		"repos/acme/web/commits/0123abcd/check-runs?filter=all",
		"repos/acme/web/commits/0123abcd/check-runs?page=1&page=2",
		"repos/acme/web/commits/0123abcd/check-runs?per_page=100&head_sha=" + headSHA,
		"repos/acme/web/actions/runs",
		"repos/acme/web/actions/runs?per_page=100",
		"repos/acme/web/actions/runs?branch=main",
		"repos/acme/web/actions/runs?head_sha=0123abcd",
		"repos/acme/web/actions/runs?head_sha=" + headSHA + "0",
		"repos/acme/web/actions/runs?head_sha=" + headSHA + "&status=failure",
		"repos/acme/web/actions/runs?head_sha=" + headSHA + "&event=pull_request",
		"repos/acme/web/actions/runs?head_sha=" + headSHA + "&head_sha=" + headSHA,
		"repos/acme/web/actions/runs?head_sha=" + headSHA + "&page=1&page=2",
		"repos/acme/web/actions/runs?head_sha=" + headSHA + "&per_page=all",
		"repos/acme/web/actions/runs?head_sha=" + headSHA + "&&page=1",
		"repos/acme/web/actions/runs?head_sha=" + headSHA + "&",
		"repos/acme/web/actions/runs?head_sha=" + headSHA + "%26status=failure",
		"repos/acme/web/actions/runs/123",
		"repos/acme/web/actions/runs/123?head_sha=" + headSHA,
		"repos/acme/web/actions/runs/123/jobs",
		"repos/acme/web/actions/runs/123/logs",
		"repos/acme/web/actions/workflows",
		"repos/acme/web/actions/artifacts",
	} {
		response := proxy(client, http.MethodGet, "/api/github/rest/"+path)
		if response.Code != http.StatusNotFound || errorCode(t, response) != "GITHUB_PATH_REFUSED" {
			t.Errorf("GET %s: status %d body %s, want 404 GITHUB_PATH_REFUSED", path, response.Code, response.Body.String())
		}
	}
	if seen := fake.seen(); len(seen) != 0 {
		t.Fatalf("a refused path reached GitHub: %q", seen)
	}
}

func TestProxyWithoutTheAppIsUnavailable(t *testing.T) {
	client, _ := newProxyRig(t)
	response := proxy(client, http.MethodGet, "/api/github/rest/repos/acme/elsewhere/pulls/1")
	if response.Code != http.StatusNotFound || errorCode(t, response) != "GITHUB_APP_NOT_INSTALLED" {
		t.Fatalf("uninstalled repository: status %d body %s, want 404 GITHUB_APP_NOT_INSTALLED", response.Code, response.Body.String())
	}
	response = proxy(nil, http.MethodGet, "/api/github/rest/repos/acme/web/pulls/1")
	if response.Code != http.StatusServiceUnavailable || errorCode(t, response) != "GITHUB_TOKEN_UNAVAILABLE" {
		t.Fatalf("no App key: status %d body %s, want 503 GITHUB_TOKEN_UNAVAILABLE", response.Code, response.Body.String())
	}
}

func TestProxyAnswersARateLimitWithRetryAfter(t *testing.T) {
	now := time.Date(2026, 11, 14, 12, 0, 0, 250_000_000, time.UTC)
	for _, tc := range []struct {
		name       string
		mint, read *limitedAnswer
		retryAfter string
		waitText   string
	}{
		{"the read answered 403 with no requests remaining", nil, &limitedAnswer{http.StatusForbidden, http.Header{
			"X-Ratelimit-Remaining": {"0"}, "Retry-After": {"30"},
		}}, "30", "30s"},
		{"the read answered 429", nil, &limitedAnswer{http.StatusTooManyRequests, http.Header{"Retry-After": {"7"}}}, "7", "7s"},
		{"the read answered with no wait", nil, &limitedAnswer{http.StatusTooManyRequests, http.Header{"Retry-After": {"0"}}}, "1", "1s"},
		{"the token mint reset is 74.75 seconds away", &limitedAnswer{http.StatusForbidden, http.Header{
			"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(now.Add(75*time.Second).Unix(), 10)},
		}}, nil, "75", "75s"},
		{"the token mint reset is beyond the largest wait", &limitedAnswer{http.StatusForbidden, http.Header{
			"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(now.AddDate(300, 0, 0).Unix(), 10)},
		}}, nil, "9223372036", "9223372036s"},
		{"the read asked for more than the largest wait", nil, &limitedAnswer{http.StatusTooManyRequests, http.Header{"Retry-After": {"9999999999"}}}, "9223372036", "9223372036s"},
		{"the token mint answered 429", &limitedAnswer{http.StatusTooManyRequests, http.Header{"Retry-After": {"45"}}}, nil, "45", "45s"},
		{"the token mint answered 403 with a secondary limit and Retry-After", &limitedAnswer{http.StatusForbidden, http.Header{"Retry-After": {"45"}}}, nil, "45", "45s"},
		{"the token mint answered 403 naming a secondary limit", &limitedAnswer{http.StatusForbidden, nil}, nil, "60", "60s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, fake := newProxyRig(t, githubapp.WithRateLimitClock(clocktest.New(now)))
			if tc.mint != nil {
				fake.mint = tc.mint.handle
			}
			if tc.read != nil {
				fake.read = tc.read.handle
			}
			response := proxy(client, http.MethodGet, "/api/github/rest/repos/acme/web/pulls/7")
			if response.Code != http.StatusServiceUnavailable || errorCode(t, response) != "GITHUB_RATE_LIMITED" {
				t.Fatalf("status %d body %s, want 503 GITHUB_RATE_LIMITED", response.Code, response.Body.String())
			}
			if got := response.Header().Get("Retry-After"); got != tc.retryAfter {
				t.Fatalf("Retry-After %q, want %q", got, tc.retryAfter)
			}
			_, message := errorBody(t, response)
			if want := "GitHub rate-limited the App; retry after " + tc.waitText; message != want {
				t.Errorf("error message = %q, want %q", message, want)
			}
		})
	}
}

const closedByClientLine = `level=DEBUG msg="dispatch: request closed by its client"`

func captureProxyLog(t *testing.T) *logtest.Buffer {
	t.Helper()
	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return logged
}

func behindTheAccessLog(client *githubapp.Client) http.HandlerFunc {
	cache := newResponseCache()
	return accesslog.HandlerFunc(Prefix, func(w http.ResponseWriter, r *http.Request) {
		proxyREST(w, r, client, nil, seesEveryRepository, cache)
	}, nil)
}

func accessLine(t *testing.T, logged *logtest.Buffer) string {
	t.Helper()
	lines := accesslogtest.Lines(logged.String())
	if len(lines) != 1 {
		t.Fatalf("want one access-log line, got %d:\n%s", len(lines), logged.String())
	}
	return lines[0]
}

//nolint:paralleltest // it swaps the default logger (captureProxyLog, logtest.SetDefault).
func TestProxyLogsAReaderThatLeftAs499WithNoWarning(t *testing.T) {
	for _, stage := range []string{"token mint", "read"} {
		t.Run(stage, func(t *testing.T) {
			client, fake := newProxyRig(t)
			entered, release := make(chan struct{}), make(chan struct{})
			defer close(release)
			hold := func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				<-release
				http.Error(w, `{"message":"released after the reader left"}`, http.StatusInternalServerError)
			}
			if stage == "token mint" {
				fake.mint = hold
			} else {
				if _, err := client.RepositoryToken(context.Background(), "acme", "web"); err != nil {
					t.Fatal(err)
				}
				fake.read = hold
			}
			logged := captureProxyLog(t)
			ctx, closeClient := context.WithCancel(context.Background())
			defer closeClient()
			response := httptest.NewRecorder()
			served := make(chan struct{})
			go func() {
				defer close(served)
				behindTheAccessLog(client).ServeHTTP(response, httptest.NewRequest(http.MethodGet, Prefix+"repos/acme/web/pulls/710", nil).WithContext(ctx))
			}()
			testwait.Receive(t, "GitHub to be asked", entered)
			closeClient()
			testwait.Receive(t, "the closed request's handler to return", served)

			if line := accessLine(t, logged); !strings.Contains(line, fmt.Sprintf(" status=%d ", accesslog.StatusClientClosed)) {
				t.Errorf("access-log line %s, want status=%d", line, accesslog.StatusClientClosed)
			}
			if warned := logged.Lines("level=WARN"); warned != "" {
				t.Errorf("a reader that left was logged at WARN:\n%s", warned)
			}
			if left := logged.Lines(closedByClientLine); strings.Count(left, "\n") != 1 {
				t.Errorf("debug lines for the reader that left: %q, want one %s", left, closedByClientLine)
			}
			if response.Code != http.StatusBadGateway || errorCode(t, response) != codeUpstream {
				t.Errorf("answer to the reader that left: status %d body %s, want 502 %s", response.Code, response.Body.String(), codeUpstream)
			}
		})
	}
}

//nolint:paralleltest // it swaps the default logger (captureProxyLog, logtest.SetDefault).
func TestProxyWarnsOfAGitHubFailureForAConnectedReader(t *testing.T) {
	for _, tc := range []struct {
		stage, path, warning string
		cause, answered      string
	}{
		{stage: "token mint", path: "repos/acme/web/pulls/711", warning: `level=WARN msg="dispatch: GitHub proxy could not mint an installation token"`},
		{
			stage: "workflow runs read", path: "repos/acme/web/actions/runs?head_sha=" + headSHA,
			warning: `level=WARN msg="dispatch: GitHub proxy read failed"`,
			cause:   "unexpected end of JSON input", answered: "GitHub answered the workflow runs with a body that does not decode",
		},
		{
			stage: "check runs read", path: "repos/acme/web/commits/" + headSHA + "/check-runs?per_page=100&page=1",
			warning: `level=WARN msg="dispatch: GitHub proxy read failed"`,
			cause:   "unexpected end of JSON input", answered: "GitHub answered the check runs with a body that does not decode",
		},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			client, fake := newProxyRig(t)
			if tc.stage == "token mint" {
				fake.mint = func(w http.ResponseWriter, r *http.Request) {
					http.Error(w, `{"message":"Server Error"}`, http.StatusInternalServerError)
				}
			} else {
				fake.read = answering(`{`)
			}
			logged := captureProxyLog(t)
			response := httptest.NewRecorder()
			behindTheAccessLog(client).ServeHTTP(response, httptest.NewRequest(http.MethodGet, Prefix+tc.path, nil))

			if response.Code != http.StatusBadGateway || errorCode(t, response) != codeUpstream {
				t.Errorf("answer: status %d body %s, want 502 %s", response.Code, response.Body.String(), codeUpstream)
			}
			if line := accessLine(t, logged); !strings.Contains(line, " status=502 ") {
				t.Errorf("access-log line %s, want status=502", line)
			}
			if warned := logged.Lines(tc.warning); strings.Count(warned, "\n") != 1 || !strings.Contains(warned, tc.cause) {
				t.Errorf("WARN lines %q, want one %s saying %q", warned, tc.warning, tc.cause)
			}
			if _, message := errorBody(t, response); tc.answered != "" && message != tc.answered {
				t.Errorf("answered %q, want %q", message, tc.answered)
			}
			if left := logged.Lines(closedByClientLine); left != "" {
				t.Errorf("a connected reader was logged as one that left: %q", left)
			}
		})
	}
}

func TestProxyRemembersARepositoryWithNoInstallation(t *testing.T) {
	client, fake := newProxyRig(t)
	now := time.Now()
	cache := clockedCache(&now)
	absent := func(read string) {
		t.Helper()
		if got := cacheRequest(client, cache, "repos/acme/elsewhere/pulls/1"); got.Code != http.StatusNotFound || errorCode(t, got) != codeAppNotInstalled {
			t.Fatalf("%s: status %d body %s, want 404 %s", read, got.Code, got.Body.String(), codeAppNotInstalled)
		}
	}
	absent("first read")
	if got := fake.lookedUp(); got != 1 {
		t.Fatalf("first read made %d installation lookups, want 1", got)
	}
	for range 3 {
		now = now.Add(proxyAbsentWindow / 4)
		absent("a read inside the window")
	}
	if got := fake.lookedUp(); got != 1 {
		t.Fatalf("reads inside the window made %d installation lookups in all, want 1", got)
	}
	now = now.Add(proxyAbsentWindow / 4)
	absent("the read after the window")
	if got := fake.lookedUp(); got != 2 {
		t.Fatalf("the read after the window made %d installation lookups in all, want 2", got)
	}
	if got := cacheRequest(client, cache, "repos/acme/web/pulls/1"); got.Code != http.StatusOK {
		t.Fatalf("installed repository beside it: status %d body %s, want 200", got.Code, got.Body.String())
	}
}

func TestProxyHeldReadTakesNoAnswerARedirectedReadKept(t *testing.T) {
	client, fake := newProxyRig(t)
	fake.read = func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/repos/acme/web/") {
			http.Redirect(w, r, githubtest.URL(r, "/repos/acme/hidden/pulls/1"), http.StatusMovedPermanently)
			return
		}
		answering(`{"state":"open","title":"hidden redirected answer"}`)(w, r)
	}
	cache := newResponseCache()
	read := func(gate func(string, string) (Gate, error)) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		proxyREST(response, httptest.NewRequest(http.MethodGet, Prefix+"repos/acme/web/pulls/1", nil), client, nil, gate, cache)
		return response
	}
	if response := read(seesEveryRepository); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "hidden redirected answer") {
		t.Fatalf("unheld redirect control: %d %s", response.Code, response.Body.String())
	}
	before := len(fake.seen())
	response := read(func(string, string) (Gate, error) { return Gate{Held: true}, nil })
	if response.Code != http.StatusNotFound || errorCode(t, response) != codeAppNotInstalled ||
		strings.Contains(response.Body.String(), "hidden") || response.Header().Get("Location") != "" {
		t.Fatalf("held redirect: %d %s %v", response.Code, response.Body.String(), response.Header())
	}
	if got := fake.seen()[before:]; len(got) != 1 || !strings.HasPrefix(got[0], "GET /repos/acme/web/pulls/1 ") {
		t.Fatalf("held read sent %q, want only the original repository and no redirected request", got)
	}
}

func TestProxyHoldsInstallationRedirectBeforeAnyRepositoryRequest(t *testing.T) {
	var calls atomic.Int64
	base := githubtest.Server(t, githubtest.Spec{Record: func(*http.Request) { calls.Add(1) }, Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/old/installation" {
			http.Redirect(w, r, githubtest.URL(r, "/repos/acme/hidden/installation"), http.StatusMovedPermanently)
			return
		}
		t.Errorf("redirect sent a request to %s", r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}})
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.held-installation", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	ProxyREST(response, httptest.NewRequest(http.MethodGet, Prefix+"repos/acme/old/pulls/1", nil), client, nil,
		func(string, string) (Gate, error) { return Gate{Held: true}, nil })
	if response.Code != http.StatusNotFound || errorCode(t, response) != codeAppNotInstalled || calls.Load() != 1 ||
		strings.Contains(response.Body.String(), "hidden") || response.Header().Get("Location") != "" {
		t.Fatalf("held installation redirect: %d %s, calls %d", response.Code, response.Body.String(), calls.Load())
	}
}

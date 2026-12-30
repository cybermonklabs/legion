package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type pollRequest struct {
	method      string
	path        string
	query       string
	ifNoneMatch string
	sent        bool
}

type pollGitHub struct {
	mu       sync.Mutex
	requests []pollRequest
	answer   http.HandlerFunc
}

func startPollGitHub(t *testing.T, answer http.HandlerFunc) (*Client, *pollGitHub) {
	t.Helper()
	fake := &pollGitHub{answer: answer}
	client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
		values, sent := r.Header["If-None-Match"]
		fake.mu.Lock()
		fake.requests = append(fake.requests, pollRequest{
			method:      r.Method,
			path:        r.URL.Path,
			query:       r.URL.RawQuery,
			ifNoneMatch: strings.Join(values, ","),
			sent:        sent,
		})
		fake.mu.Unlock()
		fake.answer(w, r)
	})
	return client, fake
}

func (f *pollGitHub) last(t *testing.T) pollRequest {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) == 0 {
		t.Fatal("GitHub was sent no request")
	}
	return f.requests[len(f.requests)-1]
}

func checkObjects(field string, objects []map[string]any) string {
	body, err := json.Marshal(map[string]any{"total_count": len(objects), field: objects})
	if err != nil {
		panic(err)
	}
	return string(body)
}

func manyObjects(n int) []map[string]any {
	objects := make([]map[string]any, n)
	for i := range objects {
		objects[i] = map[string]any{"id": float64(i + 1), "name": "check-" + strconv.Itoa(i+1), "status": "completed"}
	}
	return objects
}

func commitStatusPage(n, describe int) string {
	statuses := make([]map[string]any, n)
	for i := range statuses {
		statuses[i] = map[string]any{"id": i + 1, "context": "ci/check-" + strconv.Itoa(i+1), "state": "success",
			"description": strings.Repeat("y", describe)}
	}
	body, err := json.Marshal(statuses)
	if err != nil {
		panic(err)
	}
	return string(body)
}

func TestReadConditionalWithinSendsTheETagAndReadsA304(t *testing.T) {
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		fmt.Fprint(w, `{"full_name":"acme/web"}`)
	})
	ctx := context.Background()

	body, status, header, err := client.ReadConditionalWithin(ctx, "installation-token", "/repos/acme/web", `"v1"`, PollResponseLimit)
	if err != nil {
		t.Fatalf("conditional read with the ETag: %v", err)
	}
	if status != http.StatusNotModified || len(body) != 0 {
		t.Fatalf("conditional read with the ETag: status=%d body=%q, want 304 and no body", status, body)
	}
	if got := header.Get("ETag"); got != `"v1"` {
		t.Fatalf("the 304's ETag = %q, want %q", got, `"v1"`)
	}
	if sent := fake.last(t); !sent.sent || sent.ifNoneMatch != `"v1"` {
		t.Fatalf("If-None-Match sent = %q (present=%v), want %q", sent.ifNoneMatch, sent.sent, `"v1"`)
	}

	body, status, _, err = client.ReadConditionalWithin(ctx, "installation-token", "/repos/acme/web", "", PollResponseLimit)
	if err != nil || status != http.StatusOK || string(body) != `{"full_name":"acme/web"}` {
		t.Fatalf("unconditional read: status=%d body=%q err=%v, want GitHub's whole 200", status, body, err)
	}
	if sent := fake.last(t); sent.sent {
		t.Fatalf("an empty ETag sent If-None-Match: %q", sent.ifNoneMatch)
	}
}

func TestReadConditionalKeepsItsValidatorOnTheOriginalURL(t *testing.T) {
	t.Parallel()
	const original, moved, etag = "/repos/acme/web/pulls/7", "/repositories/100/pulls/7", `"pull-7"`
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == original {
			http.Redirect(w, r, githubtest.URL(r, moved), http.StatusMovedPermanently)
			return
		}
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = fmt.Fprint(w, `{"number":7,"state":"closed"}`)
	})

	for _, validator := range []string{"", etag} {
		body, status, headers, err := client.ReadConditional(t.Context(), "installation-token", original, validator)
		if err != nil || status != http.StatusOK || string(body) != `{"number":7,"state":"closed"}` {
			t.Errorf("redirect with validator %q returned HTTP %d, %q, %v", validator, status, body, err)
		}
		if sent := fake.last(t); sent.path != moved || sent.sent {
			t.Errorf("redirect with validator %q sent %+v, want the new URL without a validator", validator, sent)
		}
		if got := headers.Get("ETag"); got != "" {
			t.Errorf("redirect with validator %q returned ETag %q from the new URL", validator, got)
		}
	}
}

func TestReadConditionalAcceptsOnlyOneEntityTag(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		fields []string
		want   string
	}{
		{name: "strong", fields: []string{`"tag"`}, want: `"tag"`},
		{name: "weak with comma", fields: []string{`W/"a,b"`}, want: `W/"a,b"`},
		{name: "empty opaque tag", fields: []string{`""`}, want: `""`},
		{name: "wildcard", fields: []string{"*"}},
		{name: "unquoted", fields: []string{"tag"}},
		{name: "list", fields: []string{`"one", W/"two"`}},
		{name: "multiple fields", fields: []string{`"one"`, `"two"`}},
		{name: "space inside quotes", fields: []string{`"two words"`}},
		{name: "embedded quote", fields: []string{`"a"b"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
				for _, value := range tc.fields {
					w.Header().Add("ETag", value)
				}
				_, _ = fmt.Fprint(w, `{"number":7}`)
			})
			const path = "/repos/acme/web/pulls/7"
			_, status, headers, err := client.ReadConditional(t.Context(), "installation-token", path, "")
			if err != nil || status != http.StatusOK {
				t.Fatalf("initial read = HTTP %d, %v, want 200", status, err)
			}
			if got := headers.Get("ETag"); got != tc.want {
				t.Errorf("returned ETag = %q, want %q", got, tc.want)
			}
			if len(tc.fields) == 1 {
				_, status, _, err := client.ReadConditional(t.Context(), "installation-token", path, tc.fields[0])
				if sent := fake.last(t); err != nil || status != http.StatusOK || sent.ifNoneMatch != tc.want || sent.sent != (tc.want != "") {
					t.Errorf("next read = HTTP %d, %v, If-None-Match %q (present %v), want 200 and %q", status, err, sent.ifNoneMatch, sent.sent, tc.want)
				}
			}
		})
	}
}

func TestReadConditionalRejectsAnUnsolicited304(t *testing.T) {
	t.Parallel()
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	})
	_, status, _, err := client.ReadConditional(t.Context(), "installation-token", "/repos/acme/web/pulls/7", "*")
	if sent := fake.last(t); status != http.StatusNotModified || err == nil || sent.sent {
		t.Fatalf("read = HTTP %d, %v, If-None-Match present %v, want an error for an unconditional 304", status, err, sent.sent)
	}
}

func TestReadConditionalAcceptsASolicited304WithNoETag(t *testing.T) {
	t.Parallel()
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	})
	const etag = `"tag"`
	_, status, _, err := client.ReadConditional(t.Context(), "installation-token", "/repos/acme/web/pulls/7", etag)
	if sent := fake.last(t); status != http.StatusNotModified || err != nil || sent.ifNoneMatch != etag {
		t.Fatalf("read = HTTP %d, %v, If-None-Match %q, want 304 with the request's ETag", status, err, sent.ifNoneMatch)
	}
}

func TestCommitCheckRunsReadsEveryAttemptUnconditionally(t *testing.T) {
	t.Parallel()
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, checkObjects("check_runs", []map[string]any{
			{"id": 11, "name": "unit", "status": "completed", "conclusion": "success"},
			{"id": 12, "name": "lint", "status": "completed", "conclusion": "failure"},
		}))
	})
	runs, err := client.CommitCheckRuns(t.Context(), "installation-token", "acme", "web", "c0ffee", 100, nil)
	if err != nil {
		t.Fatalf("CommitCheckRuns: %v", err)
	}
	sent := fake.last(t)
	if sent.path != "/repos/acme/web/commits/c0ffee/check-runs" || sent.query != "filter=all&page=1&per_page=100" || sent.sent {
		t.Fatalf("CommitCheckRuns request = %+v, want filter=all, 100 a page, page 1 and no ETag", sent)
	}
	if len(runs) != 2 || runs[1].GetName() != "lint" || runs[1].GetConclusion() != "failure" {
		t.Fatalf("CommitCheckRuns = %+v, want two typed runs including failed lint", runs)
	}
}

func TestCommitCheckRunsAFullPageWithoutALinkIsLast(t *testing.T) {
	t.Parallel()
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, checkObjects("check_runs", manyObjects(objectsPerPage)))
	})
	runs, err := client.CommitCheckRuns(t.Context(), "installation-token", "acme", "web", "c0ffee", 100, nil)
	if err != nil {
		t.Fatalf("CommitCheckRuns: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(runs) != objectsPerPage || len(fake.requests) != 1 {
		t.Fatalf("got %d runs over %d requests, want %d runs in one page without Link", len(runs), len(fake.requests), objectsPerPage)
	}
}

func TestCommitCheckSuitesReadsTheListingUnconditionally(t *testing.T) {
	t.Parallel()
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, checkObjects("check_suites", []map[string]any{
			{"id": 21, "status": "completed", "conclusion": "success", "app": map[string]any{"slug": "github-actions"}},
		}))
	})
	suites, err := client.CommitCheckSuites(t.Context(), "installation-token", "acme", "web", "c0ffee", 100, nil)
	if err != nil {
		t.Fatalf("CommitCheckSuites: %v", err)
	}
	sent := fake.last(t)
	if sent.path != "/repos/acme/web/commits/c0ffee/check-suites" || sent.query != "page=1&per_page=100" || sent.sent {
		t.Fatalf("CommitCheckSuites request = %+v, want 100 a page, page 1 and no ETag", sent)
	}
	if len(suites) != 1 || suites[0].GetID() != 21 || suites[0].App.GetSlug() != "github-actions" {
		t.Fatalf("CommitCheckSuites = %+v, want one typed suite with id 21 and the App slug", suites)
	}
}

func TestCommitStatusesReadsTheListingUnconditionally(t *testing.T) {
	t.Parallel()
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"state":"failure","sha":"c0ffee","total_count":2,"statuses":[`+
			`{"id":1,"context":"ci/build","state":"success","created_at":"2026-11-17T05:00:00Z","target_url":"https://ci.example.com/1","description":"built"},`+
			`{"id":2,"context":"ci/lint","state":"failure","created_at":"2026-11-17T05:01:00Z","target_url":null,"description":null}]}`)
	})
	ctx := context.Background()

	statuses, err := client.CommitStatuses(ctx, "installation-token", "acme", "web", "c0ffee", 100, nil)
	if err != nil {
		t.Fatalf("CommitStatuses: %v", err)
	}
	sent := fake.last(t)
	if sent.path != "/repos/acme/web/commits/c0ffee/status" || sent.query != "page=1&per_page=100" || sent.sent {
		t.Fatalf("CommitStatuses request = %+v, want 100 a page, page 1 and no ETag", sent)
	}
	if len(statuses) != 2 || statuses[1].GetContext() != "ci/lint" || statuses[1].GetState() != "failure" || statuses[1].TargetURL != nil {
		t.Fatalf("CommitStatuses decoded %+v, want two typed statuses with the last target URL null", statuses)
	}

	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		refusing, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
		})
		if _, err := refusing.CommitStatuses(ctx, "installation-token", "acme", "web", "c0ffee", 100, nil); !errors.Is(err, ErrRepositoryUnreadable) {
			t.Fatalf("a status read GitHub answered %d: %v, want ErrRepositoryUnreadable", status, err)
		}
	}

	var none *Client
	if _, err := none.CommitStatuses(ctx, "installation-token", "acme", "web", "c0ffee", 100, nil); !errors.Is(err, ErrNoAppKey) {
		t.Fatalf("CommitStatuses without a client: %v, want ErrNoAppKey", err)
	}
}

func TestHeadWorkflowRunsReadsTheHeadsRuns(t *testing.T) {
	t.Parallel()
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, checkObjects("workflow_runs", []map[string]any{
			{"id": 48668131083, "name": "Pull request", "check_suite_id": 131569176232, "event": "pull_request", "status": "completed",
				"conclusion": "success", "head_sha": "c0ffee", "path": ".github/workflows/pull-request.yaml", "run_attempt": 1,
				"run_number": 562, "run_started_at": "2026-12-11T05:00:00Z", "workflow_id": 159038},
			{"id": 48668178799, "name": "Run required jobs", "check_suite_id": 131569297724, "event": "workflow_dispatch", "status": "in_progress",
				"conclusion": nil, "head_sha": "c0ffee", "path": ".github/workflows/run-required-jobs.yaml", "run_attempt": 2,
				"run_number": 77, "run_started_at": "2026-12-11T06:30:00Z", "workflow_id": 159040},
		}))
	})

	runs, err := client.HeadWorkflowRuns(t.Context(), "installation-token", "acme", "widgets", "c0ffee", 10, nil)
	if err != nil {
		t.Fatalf("HeadWorkflowRuns: %v", err)
	}
	sent := fake.last(t)
	if sent.method != http.MethodGet || sent.path != "/repos/acme/widgets/actions/runs" || sent.query != "head_sha=c0ffee&page=1&per_page=100" || sent.sent {
		t.Fatalf("HeadWorkflowRuns request = %+v, want GET of the repository's runs at head c0ffee, 100 a page, page 1 and no ETag", sent)
	}
	want := []HeadWorkflowRun{
		{ID: 48668131083, CheckSuiteID: 131569176232, Event: "pull_request", Path: ".github/workflows/pull-request.yaml", RunAttempt: 1, RunStartedAt: "2026-12-11T05:00:00Z"},
		{ID: 48668178799, CheckSuiteID: 131569297724, Event: "workflow_dispatch", Path: ".github/workflows/run-required-jobs.yaml", RunAttempt: 2, RunStartedAt: "2026-12-11T06:30:00Z"},
	}
	if !slices.Equal(runs, want) {
		t.Fatalf("HeadWorkflowRuns = %+v, want %+v", runs, want)
	}

	refusing, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
	})
	if _, err := refusing.HeadWorkflowRuns(t.Context(), "installation-token", "acme", "widgets", "c0ffee", 10, nil); !errors.Is(err, ErrRepositoryUnreadable) {
		t.Fatalf("a listing GitHub answered 403: %v, want ErrRepositoryUnreadable", err)
	}
}

func TestAPolledReadPastTheBoundIsTooLarge(t *testing.T) {
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, strings.Repeat("x", PollResponseLimit+1))
	})

	_, _, err := client.CommitStatusList(context.Background(), "installation-token", "acme", "web", "c0ffee", nil, 10, nil)
	var tooLarge *ResponseTooLargeError
	if !errors.As(err, &tooLarge) || tooLarge.Limit != PollResponseLimit {
		t.Fatalf("a status list answer past the bound: %v, want a *ResponseTooLargeError at %d", err, int64(PollResponseLimit))
	}
}

func TestAPolledReadReadsPastTheGenericLimit(t *testing.T) {
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, commitStatusPage(10, 1<<17))
	})

	statuses, _, err := client.CommitStatusList(context.Background(), "installation-token", "acme", "web", "c0ffee", nil, 10, nil)
	if err != nil {
		t.Fatalf("the status list of a commit with long statuses: %v", err)
	}
	if len(statuses) != 10 {
		t.Fatalf("read %d statuses, want 10", len(statuses))
	}
}

func TestAPolledReadsRateLimitIsRecorded(t *testing.T) {
	fake := startLimitGitHub(t)
	database := storetest.Open(t)
	limits := ratelimit.New(database.Pool)
	client := fake.newClient(t, WithLimits(limits))
	ctx := context.Background()
	token, err := client.RepositoryToken(ctx, "acme", "web")
	if err != nil {
		t.Fatalf("mint a token: %v", err)
	}
	fake.limit("/repos/acme/web/commits/c0ffee/statuses")

	_, _, err = client.CommitStatusList(ctx, token, "acme", "web", "c0ffee", nil, 10, nil)
	var limited *RateLimitError
	if !errors.As(err, &limited) {
		t.Fatalf("a rate-limited status list read: %v, want a *RateLimitError", err)
	}
	if limited.Held || limited.Status != http.StatusForbidden {
		t.Fatalf("the limit = %+v, want GitHub's own 403, not one held before the request", limited)
	}
	wait, _, err := limits.Wait(ctx, InstallationScope(7))
	if err != nil {
		t.Fatalf("read the recorded limit: %v", err)
	}
	if wait <= 0 {
		t.Fatalf("the recorded limit has %s left, want GitHub's own wait", wait)
	}
}

func TestInstallationScopeNamesTheInstallationATokenWasMintedFor(t *testing.T) {
	if got := InstallationScope(7); got != "installation:7" {
		t.Fatalf("InstallationScope(7) = %q, want %q", got, "installation:7")
	}
	fake := startLimitGitHub(t)
	client := fake.newClient(t)
	token, err := client.RepositoryToken(context.Background(), "acme", "web")
	if err != nil {
		t.Fatalf("mint a token: %v", err)
	}
	if got := client.TokenScope(token); got != InstallationScope(7) {
		t.Fatalf("TokenScope of a minted token = %q, want %q", got, InstallationScope(7))
	}
	if got := client.TokenScope("ghs_someone_elses"); got != "" {
		t.Fatalf("TokenScope of a token this client never minted = %q, want none", got)
	}
}

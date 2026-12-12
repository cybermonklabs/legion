package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// pollRequest is one request the conditional reads sent, as the stand-in GitHub saw it: sent
// says whether an If-None-Match header was there at all, which is not the same as an empty one.
type pollRequest struct {
	method      string
	path        string
	query       string
	ifNoneMatch string
	sent        bool
}

// pollGitHub is a GitHub API stand-in that records every request the conditional reads send and
// answers each from the handler the test gave it.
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

// last is the request GitHub was sent most recently.
func (f *pollGitHub) last(t *testing.T) pollRequest {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) == 0 {
		t.Fatal("GitHub was sent no request")
	}
	return f.requests[len(f.requests)-1]
}

// checkObjects is a page of check objects as GitHub answers it, under the key its endpoint
// carries them under.
func checkObjects(field string, objects []map[string]any) string {
	body, err := json.Marshal(map[string]any{"total_count": len(objects), field: objects})
	if err != nil {
		panic(err)
	}
	return string(body)
}

// manyObjects is a page of exactly n check objects, enough of each for the page to be decoded.
func manyObjects(n int) []map[string]any {
	objects := make([]map[string]any, n)
	for i := range objects {
		objects[i] = map[string]any{"id": float64(i + 1), "name": "check-" + strconv.Itoa(i+1), "status": "completed"}
	}
	return objects
}

// A conditional read sends the caller's ETag as If-None-Match and hands GitHub's 304 back as
// that status, with no body and no error; the same read with no ETag sends no such header, so
// GitHub answers the whole thing.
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

// CommitCheckRuns asks for every run of the commit, a hundred to a page, and answers the objects
// GitHub listed with the answer's own ETag. A page short of a hundred is not full.
func TestCommitCheckRunsReadsThePageWithItsETag(t *testing.T) {
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"runs-1"`)
		fmt.Fprint(w, checkObjects("check_runs", []map[string]any{
			{"id": float64(11), "name": "unit", "conclusion": "success"},
			{"id": float64(12), "name": "lint", "conclusion": "failure"},
		}))
	})

	page, err := client.CommitCheckRuns(context.Background(), "installation-token", "acme", "web", "c0ffee", 2, `"runs-0"`)
	if err != nil {
		t.Fatalf("CommitCheckRuns: %v", err)
	}
	sent := fake.last(t)
	if sent.path != "/repos/acme/web/commits/c0ffee/check-runs" || sent.query != "filter=all&per_page=100&page=2" {
		t.Fatalf("CommitCheckRuns asked for %s?%s, want the commit's check runs, filter=all, 100 a page, page 2", sent.path, sent.query)
	}
	if sent.ifNoneMatch != `"runs-0"` {
		t.Fatalf("If-None-Match sent = %q, want %q", sent.ifNoneMatch, `"runs-0"`)
	}
	if page.NotModified || page.Full || page.ETag != `"runs-1"` || len(page.Objects) != 2 {
		t.Fatalf("CommitCheckRuns = %+v, want two runs, ETag \"runs-1\", neither 304 nor full", page)
	}
	if page.Objects[1]["name"] != "lint" || page.Objects[1]["conclusion"] != "failure" {
		t.Fatalf("the second run decoded as %+v, want GitHub's own object", page.Objects[1])
	}
}

// A page of exactly a hundred runs is full: another page may follow it.
func TestCommitCheckRunsAFullPageIsFull(t *testing.T) {
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, checkObjects("check_runs", manyObjects(objectsPerPage)))
	})

	page, err := client.CommitCheckRuns(context.Background(), "installation-token", "acme", "web", "c0ffee", 1, "")
	if err != nil {
		t.Fatalf("CommitCheckRuns: %v", err)
	}
	if !page.Full || len(page.Objects) != objectsPerPage {
		t.Fatalf("a page of %d runs: Full=%v, want a full page of %d", len(page.Objects), page.Full, objectsPerPage)
	}
}

// CommitCheckSuites reads the commit's suites a hundred to a page, and GitHub's 304 is the page
// NotModified, with the ETag GitHub repeated and no objects.
func TestCommitCheckSuitesReadsThePageAndA304(t *testing.T) {
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"suites-1"`)
		if r.Header.Get("If-None-Match") == `"suites-1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		fmt.Fprint(w, checkObjects("check_suites", []map[string]any{
			{"id": float64(21), "conclusion": "success", "app": map[string]any{"slug": "github-actions"}},
		}))
	})
	ctx := context.Background()

	page, err := client.CommitCheckSuites(ctx, "installation-token", "acme", "web", "c0ffee", 1, "")
	if err != nil {
		t.Fatalf("CommitCheckSuites: %v", err)
	}
	sent := fake.last(t)
	if sent.path != "/repos/acme/web/commits/c0ffee/check-suites" || sent.query != "per_page=100&page=1" {
		t.Fatalf("CommitCheckSuites asked for %s?%s, want the commit's check suites, 100 a page, page 1", sent.path, sent.query)
	}
	if len(page.Objects) != 1 || page.Objects[0]["id"] != float64(21) || page.ETag != `"suites-1"` || page.NotModified || page.Full {
		t.Fatalf("CommitCheckSuites = %+v, want one suite with ETag \"suites-1\"", page)
	}

	unchanged, err := client.CommitCheckSuites(ctx, "installation-token", "acme", "web", "c0ffee", 1, page.ETag)
	if err != nil {
		t.Fatalf("CommitCheckSuites again: %v", err)
	}
	if !unchanged.NotModified || len(unchanged.Objects) != 0 || unchanged.ETag != `"suites-1"` {
		t.Fatalf("the unchanged read = %+v, want 304 with no objects and the same ETag", unchanged)
	}
}

// CommitStatuses reads the commit's statuses list a hundred statuses to a page, conditional on the
// ETag, and answers every status GitHub listed, newest first, with its id and creator and a context
// posted twice listed twice, with the answer's own ETag. GitHub's 304 is the page NotModified. A
// 403, which is GitHub's answer to a token without Commit statuses, and a 404 are
// ErrRepositoryUnreadable, each naming GitHub's status, and a client with no App key reads nothing.
func TestCommitStatusesReadsThePageWithItsETag(t *testing.T) {
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"statuses-1"`)
		if r.Header.Get("If-None-Match") == `"statuses-1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		fmt.Fprint(w, `[`+
			`{"id":3,"context":"ci/build","state":"pending","created_at":"2026-11-17T05:02:00Z","target_url":null,"description":null,"creator":{"login":"ci-bot","id":7}},`+
			`{"id":2,"context":"ci/lint","state":"failure","created_at":"2026-11-17T05:01:00Z","target_url":null,"description":null,"creator":{"login":"ci-bot","id":7}},`+
			`{"id":1,"context":"ci/build","state":"success","created_at":"2026-11-17T05:00:00Z","target_url":"https://ci.example.com/1","description":"built","creator":{"login":"ci-bot","id":7}}]`)
	})
	ctx := context.Background()

	page, err := client.CommitStatuses(ctx, "installation-token", "acme", "web", "c0ffee", 2, `"statuses-0"`)
	if err != nil {
		t.Fatalf("CommitStatuses: %v", err)
	}
	sent := fake.last(t)
	if sent.path != "/repos/acme/web/commits/c0ffee/statuses" || sent.query != "per_page=100&page=2" {
		t.Fatalf("CommitStatuses asked for %s?%s, want the commit's statuses list, 100 a page, page 2", sent.path, sent.query)
	}
	if sent.ifNoneMatch != `"statuses-0"` {
		t.Fatalf("If-None-Match sent = %q, want %q", sent.ifNoneMatch, `"statuses-0"`)
	}
	if page.NotModified || page.Full || page.ETag != `"statuses-1"` || len(page.Objects) != 3 {
		t.Fatalf("CommitStatuses = %+v, want three statuses, ETag \"statuses-1\", neither 304 nor full", page)
	}
	if first, last := page.Objects[0], page.Objects[2]; first["state"] != "pending" || last["context"] != first["context"] ||
		last["state"] != "success" || first["creator"].(map[string]any)["login"] != "ci-bot" {
		t.Fatalf("the statuses decoded as %+v, want GitHub's own objects, the pending one before the success of its context", page.Objects)
	}

	unchanged, err := client.CommitStatuses(ctx, "installation-token", "acme", "web", "c0ffee", 1, page.ETag)
	if err != nil {
		t.Fatalf("CommitStatuses again: %v", err)
	}
	if !unchanged.NotModified || len(unchanged.Objects) != 0 || unchanged.ETag != `"statuses-1"` {
		t.Fatalf("the unchanged read = %+v, want 304 with no objects and the same ETag", unchanged)
	}

	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		refusing, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
		})
		_, err := refusing.CommitStatuses(ctx, "installation-token", "acme", "web", "c0ffee", 1, "")
		if !errors.Is(err, ErrRepositoryUnreadable) || !strings.Contains(err.Error(), fmt.Sprintf("GitHub answered %d", status)) {
			t.Fatalf("a status read GitHub answered %d: %v, want ErrRepositoryUnreadable naming GitHub's status", status, err)
		}
	}

	var none *Client
	if _, err := none.CommitStatuses(ctx, "installation-token", "acme", "web", "c0ffee", 1, ""); !errors.Is(err, ErrNoAppKey) {
		t.Fatalf("CommitStatuses without a client: %v, want ErrNoAppKey", err)
	}
}

// CommitWorkflowRuns lists the workflow runs of one head commit, a hundred to a page, and answers
// each run GitHub listed, with its check suite and event. A 404 is ErrRepositoryUnreadable naming
// GitHub's status, and a client with no App key reads nothing.
func TestCommitWorkflowRunsReadsThePageOfTheHead(t *testing.T) {
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, checkObjects("workflow_runs", []map[string]any{
			{"id": float64(31), "check_suite_id": float64(41), "event": "pull_request", "head_sha": "c0ffee"},
		}))
	})
	ctx := context.Background()

	page, err := client.CommitWorkflowRuns(ctx, "installation-token", "acme", "web", "c0ffee", 3, "")
	if err != nil {
		t.Fatalf("CommitWorkflowRuns: %v", err)
	}
	sent := fake.last(t)
	if sent.path != "/repos/acme/web/actions/runs" || sent.query != "head_sha=c0ffee&per_page=100&page=3" {
		t.Fatalf("CommitWorkflowRuns asked for %s?%s, want the repository's workflow runs of the head, 100 a page, page 3", sent.path, sent.query)
	}
	if len(page.Objects) != 1 || page.Objects[0]["check_suite_id"] != float64(41) || page.Objects[0]["event"] != "pull_request" || page.Full {
		t.Fatalf("CommitWorkflowRuns = %+v, want the one run with its suite and event", page)
	}

	refusing, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	if _, err := refusing.CommitWorkflowRuns(ctx, "installation-token", "acme", "web", "c0ffee", 1, ""); !errors.Is(err, ErrRepositoryUnreadable) ||
		!strings.Contains(err.Error(), "GitHub answered 404") {
		t.Fatalf("a workflow runs read GitHub answered 404: %v, want ErrRepositoryUnreadable naming GitHub's status", err)
	}
	var none *Client
	if _, err := none.CommitWorkflowRuns(ctx, "installation-token", "acme", "web", "c0ffee", 1, ""); !errors.Is(err, ErrNoAppKey) {
		t.Fatalf("CommitWorkflowRuns without a client: %v, want ErrNoAppKey", err)
	}
}

// CommitPullRequests lists the pull requests GitHub names for one commit, a hundred to a page, as
// the bare array GitHub answers, and a commit no pull request names is an empty page. A client with
// no App key reads nothing.
func TestCommitPullRequestsReadsThePageOfTheHead(t *testing.T) {
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/c0ffee/") {
			fmt.Fprint(w, `[{"number":2934,"state":"closed","merged_at":"2026-11-07T13:31:42Z"}]`)
			return
		}
		fmt.Fprint(w, `[]`)
	})
	ctx := context.Background()

	page, err := client.CommitPullRequests(ctx, "installation-token", "acme", "web", "c0ffee", 1, "")
	if err != nil {
		t.Fatalf("CommitPullRequests: %v", err)
	}
	sent := fake.last(t)
	if sent.path != "/repos/acme/web/commits/c0ffee/pulls" || sent.query != "per_page=100&page=1" {
		t.Fatalf("CommitPullRequests asked for %s?%s, want the commit's pull requests, 100 a page, page 1", sent.path, sent.query)
	}
	if len(page.Objects) != 1 || page.Objects[0]["number"] != float64(2934) || page.Objects[0]["merged_at"] != "2026-11-07T13:31:42Z" {
		t.Fatalf("CommitPullRequests = %+v, want the merged pull request as GitHub listed it", page)
	}

	if page, err := client.CommitPullRequests(ctx, "installation-token", "acme", "web", "deadbeef", 1, ""); err != nil || len(page.Objects) != 0 || page.Full {
		t.Fatalf("CommitPullRequests of a commit no pull request names = %+v, %v, want an empty page", page, err)
	}
	var none *Client
	if _, err := none.CommitPullRequests(ctx, "installation-token", "acme", "web", "c0ffee", 1, ""); !errors.Is(err, ErrNoAppKey) {
		t.Fatalf("CommitPullRequests without a client: %v, want ErrNoAppKey", err)
	}
}

// The polled reads are bounded by PollResponseLimit, not by responseLimit: an answer past it is
// the typed error, never a partial page.
func TestAPolledReadPastTheBoundIsTooLarge(t *testing.T) {
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, strings.Repeat("x", PollResponseLimit+1))
	})

	_, err := client.CommitCheckRuns(context.Background(), "installation-token", "acme", "web", "c0ffee", 1, "")
	var tooLarge *ResponseTooLargeError
	if !errors.As(err, &tooLarge) || tooLarge.Limit != PollResponseLimit {
		t.Fatalf("a check-runs answer past the bound: %v, want a *ResponseTooLargeError at %d", err, int64(PollResponseLimit))
	}
}

// An answer of a megabyte, which responseLimit would refuse, is read whole: a head with many
// check runs is what this bound exists for.
func TestAPolledReadReadsPastTheGenericLimit(t *testing.T) {
	objects := manyObjects(10)
	for _, object := range objects {
		object["output"] = map[string]any{"text": strings.Repeat("y", 1<<17)}
	}
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, checkObjects("check_runs", objects))
	})

	page, err := client.CommitCheckRuns(context.Background(), "installation-token", "acme", "web", "c0ffee", 1, "")
	if err != nil {
		t.Fatalf("CommitCheckRuns of a commit with large outputs: %v", err)
	}
	if len(page.Objects) != len(objects) {
		t.Fatalf("read %d runs, want %d", len(page.Objects), len(objects))
	}
}

// A rate limit GitHub answers one of these reads with is the typed *RateLimitError, and is
// recorded under the token's installation in the limits every process shares, so no process asks
// GitHub again inside it.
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
	fake.limit("/repos/acme/web/commits/c0ffee/check-runs")

	_, err = client.CommitCheckRuns(ctx, token, "acme", "web", "c0ffee", 1, "")
	var limited *RateLimitError
	if !errors.As(err, &limited) {
		t.Fatalf("a rate-limited check-runs read: %v, want a *RateLimitError", err)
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

// A call's shared rate-limit scope is its installation's when this client minted the token, and
// none when it did not: nothing then says whose budget the call spends.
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

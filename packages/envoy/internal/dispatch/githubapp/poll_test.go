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
	"sync/atomic"
	"testing"
	"time"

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

// pollToken is a token the client minted for installation 7, so its reads carry that
// installation's scope and are conditional on the answers the client keeps (ConditionalReads).
func pollToken(t *testing.T, client *Client) string {
	t.Helper()
	token, err := client.Token(t.Context(), 7)
	if err != nil {
		t.Fatalf("mint a token: %v", err)
	}
	return token
}

// revalidating answers installation 7's lookup and token mint, so a test reads with a token the
// client minted (pollToken), and answers every other request body under the ETag pollETag, and
// 304 with no body to a request naming it, which notModified counts.
type revalidating struct {
	body        string
	notModified atomic.Int32
}

const pollETag = `"poll-1"`

func (a *revalidating) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/app/installations/7":
		_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"checks":"read","statuses":"read","metadata":"read"}}`)
		return
	case r.Method == http.MethodPost && r.URL.Path == "/app/installations/7/access_tokens":
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_poll_7","expires_at":%q,"permissions":{"checks":"read","statuses":"read","metadata":"read"}}`,
			time.Now().Add(time.Hour).Format(time.RFC3339))
		return
	}
	w.Header().Set("ETag", pollETag)
	if r.Header.Get("If-None-Match") == pollETag {
		a.notModified.Add(1)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = fmt.Fprint(w, a.body)
}

// readTwice fails t unless GitHub was sent two repository requests at path with query, the first
// with no If-None-Match and the second with the first answer's ETag, and answered the second 304.
// The token's mint (pollToken) is under /app/, so it is not one of them.
func (f *pollGitHub) readTwice(t *testing.T, answer *revalidating, path, query string) {
	t.Helper()
	f.mu.Lock()
	var requests []pollRequest
	for _, request := range f.requests {
		if strings.HasPrefix(request.path, "/repos/") {
			requests = append(requests, request)
		}
	}
	f.mu.Unlock()
	want := []pollRequest{
		{method: http.MethodGet, path: path, query: query},
		{method: http.MethodGet, path: path, query: query, ifNoneMatch: pollETag, sent: true},
	}
	if !slices.Equal(requests, want) || answer.notModified.Load() != 1 {
		t.Fatalf("GitHub was sent %+v and answered %d of them 304, want %+v and the second answered 304", requests, answer.notModified.Load(), want)
	}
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

// The listing asks for every attempt of each run (filter=all, not GitHub's default of the latest
// only), 100 to a page from page 1, and passes no ETag of its own. Its second read of an unchanged
// commit is conditional on the answer the client kept (ConditionalReads): GitHub answers it 304
// and the read gives the same typed runs.
func TestCommitCheckRunsReadsEveryAttemptAndRevalidatesItsSecondRead(t *testing.T) {
	t.Parallel()
	answer := &revalidating{body: checkObjects("check_runs", []map[string]any{
		{"id": 11, "name": "unit", "status": "completed", "conclusion": "success"},
		{"id": 12, "name": "lint", "status": "completed", "conclusion": "failure"},
	})}
	client, fake := startPollGitHub(t, answer.serve)
	token := pollToken(t, client)
	for i := range 2 {
		runs, err := client.CommitCheckRuns(t.Context(), token, "acme", "web", "c0ffee", 100, nil)
		if err != nil {
			t.Fatalf("CommitCheckRuns %d: %v", i+1, err)
		}
		if len(runs) != 2 || runs[1].GetName() != "lint" || runs[1].GetConclusion() != "failure" {
			t.Fatalf("CommitCheckRuns %d = %+v, want two typed runs including failed lint", i+1, runs)
		}
	}
	fake.readTwice(t, answer, "/repos/acme/web/commits/c0ffee/check-runs", "filter=all&page=1&per_page=100")
}

func TestCommitCheckRunsAFullPageWithoutALinkIsLast(t *testing.T) {
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, checkObjects("check_runs", manyObjects(objectsPerPage)))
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

// The check suites listing asks for 100 to a page from page 1 and passes no ETag of its own. Its
// second read of an unchanged commit is conditional on the answer the client kept
// (ConditionalReads): GitHub answers it 304 and the read gives the same typed suite.
func TestCommitCheckSuitesReadsTheListingAndRevalidatesItsSecondRead(t *testing.T) {
	t.Parallel()
	answer := &revalidating{body: checkObjects("check_suites", []map[string]any{
		{"id": 21, "status": "completed", "conclusion": "success", "app": map[string]any{"slug": "github-actions"}},
	})}
	client, fake := startPollGitHub(t, answer.serve)
	token := pollToken(t, client)
	for i := range 2 {
		suites, err := client.CommitCheckSuites(t.Context(), token, "acme", "web", "c0ffee", 100, nil)
		if err != nil {
			t.Fatalf("CommitCheckSuites %d: %v", i+1, err)
		}
		if len(suites) != 1 || suites[0].GetID() != 21 || suites[0].App.GetSlug() != "github-actions" {
			t.Fatalf("CommitCheckSuites %d = %+v, want one typed suite with id 21 and the App slug", i+1, suites)
		}
	}
	fake.readTwice(t, answer, "/repos/acme/web/commits/c0ffee/check-suites", "page=1&per_page=100")
}

// CommitStatuses reads the statuses, not the combined state, 100 to a page from page 1, and passes
// no ETag of its own: its second read of an unchanged commit is conditional on the answer the
// client kept (ConditionalReads), GitHub answers it 304, and the read gives the same statuses. It
// keeps the repository refusal and missing-key errors.
func TestCommitStatusesReadsTheListingAndRevalidatesItsSecondRead(t *testing.T) {
	t.Parallel()
	answer := &revalidating{body: `{"state":"failure","sha":"c0ffee","total_count":2,"statuses":[` +
		`{"id":1,"context":"ci/build","state":"success","created_at":"2026-11-17T05:00:00Z","target_url":"https://ci.example.com/1","description":"built"},` +
		`{"id":2,"context":"ci/lint","state":"failure","created_at":"2026-11-17T05:01:00Z","target_url":null,"description":null}]}`}
	client, fake := startPollGitHub(t, answer.serve)
	ctx := context.Background()
	token := pollToken(t, client)
	for i := range 2 {
		statuses, err := client.CommitStatuses(ctx, token, "acme", "web", "c0ffee", 100, nil)
		if err != nil {
			t.Fatalf("CommitStatuses %d: %v", i+1, err)
		}
		if len(statuses) != 2 || statuses[1].GetContext() != "ci/lint" || statuses[1].GetState() != "failure" || statuses[1].TargetURL != nil {
			t.Fatalf("CommitStatuses %d decoded %+v, want two typed statuses with the last target URL null", i+1, statuses)
		}
	}
	fake.readTwice(t, answer, "/repos/acme/web/commits/c0ffee/status", "page=1&per_page=100")

	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		refusing, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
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

// The polled reads are bounded by PollResponseLimit, not by responseLimit: an answer past it is
// the typed error, never a partial page.
func TestAPolledReadPastTheBoundIsTooLarge(t *testing.T) {
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, strings.Repeat("x", PollResponseLimit+1))
	})

	_, err := client.CommitCheckRuns(context.Background(), "installation-token", "acme", "web", "c0ffee", 100, nil)
	var tooLarge *ResponseTooLargeError
	if !errors.As(err, &tooLarge) || tooLarge.Limit != PollResponseLimit {
		t.Fatalf("a check-runs answer past the bound: %v, want a *ResponseTooLargeError at %d", err, int64(PollResponseLimit))
	}
}

// An answer of a megabyte, which responseLimit would refuse, is read whole: a head with many
// check runs is what this bound exists for.
func TestAPolledReadReadsPastTheGenericLimit(t *testing.T) {
	objects := manyObjects(10)
	for _, run := range objects {
		run["output"] = map[string]any{"text": strings.Repeat("y", 1<<17)}
	}
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, checkObjects("check_runs", objects))
	})

	runs, err := client.CommitCheckRuns(context.Background(), "installation-token", "acme", "web", "c0ffee", 100, nil)
	if err != nil {
		t.Fatalf("CommitCheckRuns of a commit with large outputs: %v", err)
	}
	if len(runs) != len(objects) {
		t.Fatalf("read %d runs, want %d", len(runs), len(objects))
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

	_, err = client.CommitCheckRuns(ctx, token, "acme", "web", "c0ffee", 100, nil)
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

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

// Conditional page reads keep the body and ETag GitHub supplied through the raw API.
// The typed listings below remain unconditional and follow Link rather than page fullness.
func TestConditionalPollReadsKeepThePageAndItsETag(t *testing.T) {
	for _, row := range []struct {
		name, path, previous, etag, body string
	}{
		{
			name:     "check runs",
			path:     "/repos/acme/web/commits/c0ffee/check-runs?filter=all&per_page=100&page=2",
			previous: `"runs-0"`, etag: `"runs-1"`,
			body: checkObjects("check_runs", []map[string]any{
				{"id": 11, "name": "unit", "conclusion": "success"},
				{"id": 12, "name": "lint", "conclusion": "failure"},
			}),
		},
		{
			name: "check suites",
			path: "/repos/acme/web/commits/c0ffee/check-suites?per_page=100&page=1",
			etag: `"suites-1"`,
			body: checkObjects("check_suites", []map[string]any{
				{"id": 21, "conclusion": "success", "app": map[string]any{"slug": "github-actions"}},
			}),
		},
		{
			name:     "commit statuses",
			path:     "/repos/acme/web/commits/c0ffee/status?per_page=100&page=2",
			previous: `"statuses-0"`, etag: `"statuses-1"`,
			body: `{"state":"failure","sha":"c0ffee","total_count":2,"statuses":[` +
				`{"id":1,"context":"ci/build","state":"success","created_at":"2026-11-17T05:00:00Z","target_url":"https://ci.example.com/1","description":"built"},` +
				`{"id":2,"context":"ci/lint","state":"failure","created_at":"2026-11-17T05:01:00Z","target_url":null,"description":null}]}`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("ETag", row.etag)
				if r.Header.Get("If-None-Match") == row.etag {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				_, _ = fmt.Fprint(w, row.body)
			})
			body, status, header, err := client.ReadConditionalWithin(t.Context(), "installation-token", row.path, row.previous, PollResponseLimit)
			if err != nil || status != http.StatusOK || string(body) != row.body || header.Get("ETag") != row.etag || header.Get("Link") != "" {
				t.Fatalf("page: status %d, body %q, header %v, error %v", status, body, header, err)
			}
			path, query, _ := strings.Cut(row.path, "?")
			if sent := fake.last(t); sent.path != path || sent.query != query ||
				sent.ifNoneMatch != row.previous || sent.sent != (row.previous != "") {
				t.Fatalf("page request = %+v, want %s with If-None-Match %q", sent, row.path, row.previous)
			}
			body, status, header, err = client.ReadConditionalWithin(t.Context(), "installation-token", row.path, row.etag, PollResponseLimit)
			if err != nil || status != http.StatusNotModified || len(body) != 0 || header.Get("ETag") != row.etag {
				t.Fatalf("unchanged page: status %d, body %q, header %v, error %v", status, body, header, err)
			}
			if sent := fake.last(t); !sent.sent || sent.ifNoneMatch != row.etag {
				t.Fatalf("unchanged page request = %+v, want If-None-Match %q", sent, row.etag)
			}
		})
	}
}

// The listing asks for all attempts (not just GitHub's default latest) and
// reads typed runs unconditionally. The raw read above still supports ETags.
func TestCommitCheckRunsReadsEveryAttemptUnconditionally(t *testing.T) {
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, checkObjects("check_runs", []map[string]any{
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

func TestCommitCheckSuitesReadsTheListingUnconditionally(t *testing.T) {
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, checkObjects("check_suites", []map[string]any{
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

// CommitStatuses reads the statuses, not the combined state. It reads
// unconditionally and preserves the repository refusal and missing-key errors.
func TestCommitStatusesReadsTheListingUnconditionally(t *testing.T) {
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"state":"failure","sha":"c0ffee","total_count":2,"statuses":[`+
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

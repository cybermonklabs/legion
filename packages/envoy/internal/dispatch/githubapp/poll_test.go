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

// CommitStatuses reads the commit's combined status a hundred statuses to a page, conditional on
// the ETag, and answers the statuses GitHub listed with the answer's own ETag and the repository's
// name in GitHub's own spelling, which the combined state beside them is not. GitHub's 304 is the
// page NotModified, and a page of a hundred statuses is full. A 403, which is GitHub's answer to a
// token without Commit statuses, and a 404 are ErrRepositoryUnreadable, and a client with no App
// key reads nothing.
func TestCommitStatusesReadsThePageWithItsETag(t *testing.T) {
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"statuses-1"`)
		if r.Header.Get("If-None-Match") == `"statuses-1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		fmt.Fprint(w, `{"state":"failure","sha":"c0ffee","total_count":2,"statuses":[`+
			`{"id":1,"context":"ci/build","state":"success","created_at":"2026-11-17T05:00:00Z","target_url":"https://ci.example.com/1","description":"built"},`+
			`{"id":2,"context":"ci/lint","state":"failure","created_at":"2026-11-17T05:01:00Z","target_url":null,"description":null}],`+
			`"repository":{"id":7,"full_name":"Acme/Web"}}`)
	})
	ctx := context.Background()

	page, err := client.CommitStatuses(ctx, "installation-token", "acme", "web", "c0ffee", 2, `"statuses-0"`)
	if err != nil {
		t.Fatalf("CommitStatuses: %v", err)
	}
	sent := fake.last(t)
	if sent.path != "/repos/acme/web/commits/c0ffee/status" || sent.query != "per_page=100&page=2" {
		t.Fatalf("CommitStatuses asked for %s?%s, want the commit's combined status, 100 a page, page 2", sent.path, sent.query)
	}
	if sent.ifNoneMatch != `"statuses-0"` {
		t.Fatalf("If-None-Match sent = %q, want %q", sent.ifNoneMatch, `"statuses-0"`)
	}
	if page.NotModified || page.Full || page.ETag != `"statuses-1"` || len(page.Objects) != 2 || page.Repository != "Acme/Web" {
		t.Fatalf("CommitStatuses = %+v, want two statuses of Acme/Web, ETag \"statuses-1\", neither 304 nor full", page)
	}
	if page.Objects[1]["context"] != "ci/lint" || page.Objects[1]["state"] != "failure" || page.Objects[1]["target_url"] != nil {
		t.Fatalf("the second status decoded as %+v, want GitHub's own object", page.Objects[1])
	}

	unchanged, err := client.CommitStatuses(ctx, "installation-token", "acme", "web", "c0ffee", 1, page.ETag)
	if err != nil {
		t.Fatalf("CommitStatuses again: %v", err)
	}
	if !unchanged.NotModified || len(unchanged.Objects) != 0 || unchanged.ETag != `"statuses-1"` {
		t.Fatalf("the unchanged read = %+v, want 304 with no objects and the same ETag", unchanged)
	}

	full, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, checkObjects("statuses", manyObjects(objectsPerPage)))
	})
	if page, err := full.CommitStatuses(ctx, "installation-token", "acme", "web", "c0ffee", 1, ""); err != nil || !page.Full || page.Repository != "" {
		t.Fatalf("a page of %d statuses naming no repository = %+v, %v; want a full page and no name", objectsPerPage, page, err)
	}

	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		refusing, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
		})
		if _, err := refusing.CommitStatuses(ctx, "installation-token", "acme", "web", "c0ffee", 1, ""); !errors.Is(err, ErrRepositoryUnreadable) {
			t.Fatalf("a status read GitHub answered %d: %v, want ErrRepositoryUnreadable", status, err)
		}
	}

	var none *Client
	if _, err := none.CommitStatuses(ctx, "installation-token", "acme", "web", "c0ffee", 1, ""); !errors.Is(err, ErrNoAppKey) {
		t.Fatalf("CommitStatuses without a client: %v, want ErrNoAppKey", err)
	}
}

// checkRunsPath is a commit's check runs, the polled read the merge window's evaluator makes
// within PollResponseLimit (mergewindow's ReadWithin of a head's check runs).
const checkRunsPath = "/repos/acme/web/commits/c0ffee/check-runs?filter=all&per_page=100"

// The polled reads are bounded by PollResponseLimit, not by responseLimit: an answer past it is
// the typed error, never a partial page.
func TestAPolledReadPastTheBoundIsTooLarge(t *testing.T) {
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, strings.Repeat("x", PollResponseLimit+1))
	})

	_, _, _, err := client.ReadWithin(context.Background(), "installation-token", checkRunsPath, PollResponseLimit)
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
	answer := checkObjects("check_runs", objects)
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, answer)
	})

	body, status, _, err := client.ReadWithin(context.Background(), "installation-token", checkRunsPath, PollResponseLimit)
	if err != nil || status != http.StatusOK {
		t.Fatalf("the check runs of a commit with large outputs: status %d, %v", status, err)
	}
	if len(body) != len(answer) {
		t.Fatalf("read %d bytes, want the whole %d-byte answer", len(body), len(answer))
	}
}

// A rate limit GitHub answers one of these reads with is recorded under the token's installation
// in the limits every process shares, so no process asks GitHub again inside it: the next read is
// held with no request sent.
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

	if _, status, _, err := client.ReadWithin(ctx, token, checkRunsPath, PollResponseLimit); err != nil || status != http.StatusForbidden {
		t.Fatalf("a rate-limited check-runs read: status %d, %v; want GitHub's own 403", status, err)
	}
	wait, _, err := limits.Wait(ctx, InstallationScope(7))
	if err != nil {
		t.Fatalf("read the recorded limit: %v", err)
	}
	if wait <= 0 {
		t.Fatalf("the recorded limit has %s left, want GitHub's own wait", wait)
	}
	_, _, _, err = client.ReadWithin(ctx, token, checkRunsPath, PollResponseLimit)
	if limited, ok := AsRateLimit(err); !ok || !limited.Held {
		t.Fatalf("a read inside the recorded limit: %v, want the limit held with no request sent", err)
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

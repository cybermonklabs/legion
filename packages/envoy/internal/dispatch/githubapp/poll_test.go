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

// CommitStatuses reads the commit's combined status a hundred statuses to a page, conditional on
// the ETag, and answers the statuses GitHub listed with the answer's own ETag; the combined state
// beside them is no object. GitHub's 304 is the page NotModified. A 403, which is GitHub's answer
// to a token without Commit statuses, and a 404 are ErrRepositoryUnreadable, and a client with no
// App key reads nothing.
func TestCommitStatusesReadsThePageWithItsETag(t *testing.T) {
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"statuses-1"`)
		if r.Header.Get("If-None-Match") == `"statuses-1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		fmt.Fprint(w, `{"state":"failure","sha":"c0ffee","total_count":2,"statuses":[`+
			`{"id":1,"context":"ci/build","state":"success","created_at":"2026-11-17T05:00:00Z","target_url":"https://ci.example.com/1","description":"built"},`+
			`{"id":2,"context":"ci/lint","state":"failure","created_at":"2026-11-17T05:01:00Z","target_url":null,"description":null}]}`)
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
	if page.NotModified || page.Full || page.ETag != `"statuses-1"` || len(page.Objects) != 2 {
		t.Fatalf("CommitStatuses = %+v, want two statuses, ETag \"statuses-1\", neither 304 nor full", page)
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

// revalidatedPath is the page ReadRevalidatingWithin reads in the rows below: a page of a pull
// request's commits, as delivery's commit-message read asks for it.
const revalidatedPath = "/repos/acme/web/pulls/7/commits?per_page=100&page=1"

// revalidatedPage is GitHub's answer to revalidatedPath: its body, and its ETag, none where etag
// is empty. A read that sends that ETag as If-None-Match is answered 304 with no body.
type revalidatedPage struct {
	mu         sync.Mutex
	body, etag string
}

func (p *revalidatedPage) set(body, etag string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.body, p.etag = body, etag
}

// startRevalidatingGitHub serves the grant and the token mint of any installation, its token
// ghs_<installation>, and revalidatedPath from the page it answers.
func startRevalidatingGitHub(t *testing.T) (*Client, *pollGitHub, *revalidatedPage) {
	t.Helper()
	page := &revalidatedPage{body: `[{"commit":{"message":"one"}}]`, etag: `W/"one"`}
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/app/installations/"):
			fmt.Fprintf(w, `{"id":%s,"permissions":{"pull_requests":"read"}}`, strings.TrimPrefix(r.URL.Path, "/app/installations/"))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
			installation := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/app/installations/"), "/access_tokens")
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"ghs_%s","expires_at":%q}`, installation, time.Now().Add(time.Hour).Format(time.RFC3339))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/web/pulls/7/commits":
			page.mu.Lock()
			body, etag := page.body, page.etag
			page.mu.Unlock()
			if etag != "" {
				w.Header().Set("ETag", etag)
				if r.Header.Get("If-None-Match") == etag {
					w.WriteHeader(http.StatusNotModified)
					return
				}
			}
			fmt.Fprint(w, body)
		default:
			t.Errorf("GitHub was sent %s %s, which this stand-in does not answer", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	return client, fake, page
}

// lastPageRead is the read of revalidatedPath GitHub was sent most recently.
func (f *pollGitHub) lastPageRead(t *testing.T) pollRequest {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.requests) - 1; i >= 0; i-- {
		if f.requests[i].path == "/repos/acme/web/pulls/7/commits" {
			return f.requests[i]
		}
	}
	t.Fatal("GitHub was sent no read of the page")
	return pollRequest{}
}

// A revalidating read sends the ETag of the answer it kept only with a token of the installation
// it kept it for, and only within the caller's own bound, and GitHub's 304 comes back as that
// answer. The caller owns every body it gets, so its writes reach no kept answer.
func TestARevalidatingReadSendsAKeptETagOnlyUnderItsOwnInstallation(t *testing.T) {
	client, fake, _ := startRevalidatingGitHub(t)
	ctx := context.Background()
	const one = `[{"commit":{"message":"one"}}]`
	seven, err := client.Token(ctx, 7)
	if err != nil {
		t.Fatalf("mint installation 7's token: %v", err)
	}
	nine, err := client.Token(ctx, 9)
	if err != nil {
		t.Fatalf("mint installation 9's token: %v", err)
	}
	read := func(step, token string, limit int64, wantETag string) []byte {
		t.Helper()
		body, status, _, err := client.ReadRevalidatingWithin(ctx, token, revalidatedPath, limit)
		if err != nil || status != http.StatusOK || string(body) != one {
			t.Fatalf("%s: status=%d body=%q err=%v, want GitHub's page as a 200", step, status, body, err)
		}
		if sent := fake.lastPageRead(t); sent.sent != (wantETag != "") || sent.ifNoneMatch != wantETag {
			t.Fatalf("%s sent If-None-Match %q (present=%v), want %q", step, sent.ifNoneMatch, sent.sent, wantETag)
		}
		return body
	}

	read("the first read", seven, PollResponseLimit, "")[0] = 'X'
	read("the read after a write to the whole answer", seven, PollResponseLimit, `W/"one"`)[0] = 'X'
	read("the read after a write to the kept answer", seven, PollResponseLimit, `W/"one"`)
	read("installation 9's read", nine, PollResponseLimit, "")
	read("a read with a token this client did not mint", "ghs_foreign", PollResponseLimit, "")
	read("a second read with that token", "ghs_foreign", PollResponseLimit, "")

	_, _, _, err = client.ReadRevalidatingWithin(ctx, seven, revalidatedPath, int64(len(one)-1))
	var tooLarge *ResponseTooLargeError
	if !errors.As(err, &tooLarge) {
		t.Fatalf("a read bounded below the kept answer = %v, want GitHub's whole page refused as too large", err)
	}
	if sent := fake.lastPageRead(t); sent.sent {
		t.Fatalf("a read bounded below the kept answer sent If-None-Match %q, want none", sent.ifNoneMatch)
	}
}

// A page GitHub answers anew with no ETag takes the kept answer away, so the next read is whole,
// as a read with no kept answer is.
func TestARevalidatingReadIsWholeOnceGitHubAnswersWithNoValidator(t *testing.T) {
	client, fake, page := startRevalidatingGitHub(t)
	ctx := context.Background()
	seven, err := client.Token(ctx, 7)
	if err != nil {
		t.Fatalf("mint installation 7's token: %v", err)
	}
	if _, _, _, err := client.ReadRevalidatingWithin(ctx, seven, revalidatedPath, PollResponseLimit); err != nil {
		t.Fatalf("the first read: %v", err)
	}
	const two = `[{"commit":{"message":"two"}}]`
	page.set(two, "")
	for _, step := range []string{"the read of the changed page", "the read after it"} {
		body, status, _, err := client.ReadRevalidatingWithin(ctx, seven, revalidatedPath, PollResponseLimit)
		if err != nil || status != http.StatusOK || string(body) != two {
			t.Fatalf("%s: status=%d body=%q err=%v, want the changed page as a 200", step, status, body, err)
		}
	}
	if sent := fake.lastPageRead(t); sent.sent {
		t.Fatalf("the read after GitHub answered with no ETag sent If-None-Match %q, want none", sent.ifNoneMatch)
	}
}

// A head lookup sends the ETag of GitHub's last answer to it, under the installation it was kept
// for, and GitHub's 304 answers the head that answer named, as GitHub's own commits read with
// Accept: application/vnd.github.sha does. A moved head is GitHub's 200, and the next lookup
// sends its ETag. A token this client did not mint sends none. It fails where a lookup of an
// unmoved head is asked whole, which charges a rate-limit point at each import pass.
func TestAHeadLookupIsAnsweredFromGitHubs304ToItsLastAnswer(t *testing.T) {
	const (
		shaOne = "1111111111111111111111111111111111111111"
		shaTwo = "2222222222222222222222222222222222222222"
	)
	head := &revalidatedPage{body: shaOne, etag: `"` + shaOne + `"`}
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/app/installations/"):
			fmt.Fprintf(w, `{"id":%s,"permissions":{"contents":"read"}}`, strings.TrimPrefix(r.URL.Path, "/app/installations/"))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
			installation := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/app/installations/"), "/access_tokens")
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"ghs_%s","expires_at":%q}`, installation, time.Now().Add(time.Hour).Format(time.RFC3339))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/web/commits/main":
			if accept := r.Header.Get("Accept"); accept != mediaTypeSHA {
				t.Errorf("the head lookup asked for %q, want %q", accept, mediaTypeSHA)
			}
			head.mu.Lock()
			body, etag := head.body, head.etag
			head.mu.Unlock()
			w.Header().Set("ETag", etag)
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			fmt.Fprint(w, body)
		default:
			t.Errorf("GitHub was sent %s %s, which this stand-in does not answer", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	ctx := context.Background()
	seven, err := client.Token(ctx, 7)
	if err != nil {
		t.Fatalf("mint installation 7's token: %v", err)
	}
	lookup := func(step, token, wantSHA, wantETag string) {
		t.Helper()
		sha, err := client.Ref(ctx, token, "acme", "web", "main")
		if err != nil || sha != wantSHA {
			t.Fatalf("%s: Ref = %q, %v, want %q", step, sha, err, wantSHA)
		}
		if sent := fake.last(t); sent.sent != (wantETag != "") || sent.ifNoneMatch != wantETag {
			t.Fatalf("%s sent If-None-Match %q (present=%v), want %q", step, sent.ifNoneMatch, sent.sent, wantETag)
		}
	}

	lookup("the first lookup", seven, shaOne, "")
	lookup("the lookup of the unmoved head", seven, shaOne, `"`+shaOne+`"`)
	head.set(shaTwo, `"`+shaTwo+`"`)
	lookup("the lookup of the moved head", seven, shaTwo, `"`+shaOne+`"`)
	lookup("the lookup after it", seven, shaTwo, `"`+shaTwo+`"`)
	lookup("a lookup with a token this client did not mint", "ghs_foreign", shaTwo, "")
}

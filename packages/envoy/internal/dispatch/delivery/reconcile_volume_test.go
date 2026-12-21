package delivery

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// movedClockStart is where the settings-cache and page-retry tests' fake clocks stand before a
// test moves them.
var movedClockStart = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// pageAnswer is what one page read answered: its status and its error.
type pageAnswer struct {
	status int
	err    error
}

// TestAPageRetryWaitsOneThenTwoSecondsOnTheCallersClock: a page GitHub answers with its own
// timeout (a 504) is asked again after 1 s and then after 2 s, each wait armed on the caller's
// page clock, a fake that moves only where the test moves it, so no wait ends on any other
// clock. A page read at the third try is that read; a page answered 504 at every try is
// the third answer, after the two waits; and a context that ends during a wait ends the page with
// the answer before the wait. The schedule the reads take (githubPageBackoff) is capped at 2 s, so
// a retry past the three attempts a page has would wait 2 s too.
func TestAPageRetryWaitsOneThenTwoSecondsOnTheCallersClock(t *testing.T) {
	t.Parallel()
	for attempt, want := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 3: 2 * time.Second, 4: 2 * time.Second} {
		if got := githubPageBackoff.Ceiling(attempt); got != want {
			t.Fatalf("githubPageBackoff.Ceiling(%d) = %s, want %s", attempt, got, want)
		}
	}
	// page serves one page that GitHub answers 504 at its first timeouts asks, and reads at each
	// ask after them. It answers the client, the page clock and the asks made so far; read reads
	// the page on ctx, on a goroutine of its own.
	page := func(t *testing.T, timeouts int32) (*githubapp.Client, *clocktest.Fake, *atomic.Int32) {
		t.Helper()
		fake := newFakeGitHub(t)
		var asks atomic.Int32
		fake.handle("GET /repos/acme/widgets/pulls", func(w http.ResponseWriter, _ *http.Request) {
			if asks.Add(1) <= timeouts {
				http.Error(w, "upstream timed out", http.StatusGatewayTimeout)
				return
			}
			mustEncode(t, w, []any{})
		})
		retries := clocktest.New(movedClockStart)
		return fake.newTestClient(), retries, &asks
	}
	read := func(ctx context.Context, retries pageClock, client *githubapp.Client) <-chan pageAnswer {
		answered := make(chan pageAnswer, 1)
		go func() {
			_, status, _, err := readGitHubPage(ctx, retries, client, "ghs_page_retry", "/repos/acme/widgets/pulls")
			answered <- pageAnswer{status, err}
		}()
		return answered
	}
	// wantArmed waits for the retry armed at, and fails unless it is the one wait armed and the
	// page was asked asked times before it.
	wantArmed := func(t *testing.T, retries *clocktest.Fake, asks *atomic.Int32, at time.Time, asked int32) {
		t.Helper()
		if armed := retries.AwaitArmedAt(t, "the page's retry", at); !slices.Equal(armed, []time.Time{at}) {
			t.Fatalf("armed on the retry clock = %v, want only the retry at %s", armed, at)
		}
		if got := asks.Load(); got != asked {
			t.Fatalf("the page was asked %d times before the retry at %s, want %d", got, at, asked)
		}
	}
	first, second := movedClockStart.Add(time.Second), movedClockStart.Add(3*time.Second)

	t.Run("a page answered 504 twice is read at the third try", func(t *testing.T) {
		t.Parallel()
		client, retries, asks := page(t, 2)
		answered := read(t.Context(), retries, client)
		wantArmed(t, retries, asks, first, 1)
		retries.Advance(time.Second)
		wantArmed(t, retries, asks, second, 2)
		retries.Advance(2 * time.Second)
		if got := testwait.Receive(t, "the page read", answered); got.status != http.StatusOK || got.err != nil || asks.Load() != 3 {
			t.Fatalf("the page = status %d, %v after %d asks; want it read at the third", got.status, got.err, asks.Load())
		}
		if armed := retries.Armed(); len(armed) != 0 {
			t.Fatalf("armed on the retry clock after the read = %v, want nothing", armed)
		}
	})
	t.Run("a page answered 504 at every try is the third answer", func(t *testing.T) {
		t.Parallel()
		client, retries, asks := page(t, 3)
		answered := read(t.Context(), retries, client)
		wantArmed(t, retries, asks, first, 1)
		retries.Advance(time.Second)
		wantArmed(t, retries, asks, second, 2)
		retries.Advance(2 * time.Second)
		if got := testwait.Receive(t, "the page read", answered); got.status != http.StatusGatewayTimeout || got.err != nil || asks.Load() != 3 {
			t.Fatalf("the page = status %d, %v after %d asks; want the third ask's 504", got.status, got.err, asks.Load())
		}
		if armed := retries.Armed(); len(armed) != 0 {
			t.Fatalf("armed on the retry clock after the third answer = %v, want no third wait", armed)
		}
	})
	t.Run("a context that ends during a wait ends the page with the answer before it", func(t *testing.T) {
		t.Parallel()
		client, retries, asks := page(t, 1)
		ctx, cancel := context.WithCancel(t.Context())
		answered := read(ctx, retries, client)
		wantArmed(t, retries, asks, first, 1)
		cancel()
		if got := testwait.Receive(t, "the page read", answered); got.status != http.StatusGatewayTimeout || got.err != nil || asks.Load() != 1 {
			t.Fatalf("the page = status %d, %v after %d asks; want the first ask's 504", got.status, got.err, asks.Load())
		}
		if armed := retries.Armed(); len(armed) != 0 {
			t.Fatalf("armed on the retry clock after the cancel = %v, want the retry stopped", armed)
		}
	})
}

// movePastPageRetries runs read on a goroutine of its own, its GitHub page reads waiting between
// their tries on waits (githubPageBackoff), moves waits past each such wait once read has armed it,
// and returns once read has, with the span of each wait it moved past, in the order it moved:
// githubPageBackoff.Ceiling of the attempt the wait follows. Nothing but those waits is armed on
// waits. A read that neither arms a wait nor returns fails the row at testwait's give-up, naming
// where the fake stands.
func movePastPageRetries(t *testing.T, waits *clocktest.Fake, read func()) []time.Duration {
	t.Helper()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		read()
	}()
	var spans []time.Duration
	for {
		var armed []time.Time
		done := false
		testwait.Until(t, "the read to arm its wait before asking a page again, or to return", func() (string, bool) {
			select {
			case <-returned:
				done = true
				return "the read returned", true
			default:
			}
			if armed = waits.Armed(); len(armed) > 0 {
				return fmt.Sprintf("waits armed until %v, the fake at %v", armed, waits.Now()), true
			}
			return fmt.Sprintf("the read has neither returned nor armed a wait; the fake stands at %v", waits.Now()), false
		})
		if done {
			return spans
		}
		spans = append(spans, armed[0].Sub(waits.Now()))
		waits.Set(armed[0])
	}
}

// TestWalkWindowedVisitsAWindowItCannotHalveWhole pins the one case where visit receives more
// than maxResults at once. GitHub's date qualifiers cannot split finer than a second, so a window
// under two seconds is the floor: one whose total is past maxResults but within githubResultCap
// is visited whole rather than halved or refused, and one past githubResultCap is refused, since
// its results past the cap are unreachable however the window is asked for.
func TestWalkWindowedVisitsAWindowItCannotHalveWhole(t *testing.T) {
	t.Parallel()
	since := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	until := since.Add(minimumSearchWindow)
	const maxResults = 10

	walk := func(total int) (fetchedWindows, visited int, err error) {
		err = walkWindowed(since, until, "test", maxResults,
			func(time.Time, time.Time) func() ([]int, int, error) {
				fetchedWindows++
				served := false
				return func() ([]int, int, error) {
					if served {
						return nil, total, nil
					}
					served = true
					return make([]int, total), total, nil
				}
			},
			func(_ time.Time, items []int) error {
				visited += len(items)
				return nil
			})
		return fetchedWindows, visited, err
	}

	windows, visited, err := walk(githubResultCap)
	if err != nil {
		t.Fatalf("a %s window holding %d results (past maxResults %d, at githubResultCap) failed: %v", minimumSearchWindow, githubResultCap, maxResults, err)
	}
	if windows != 1 || visited != githubResultCap {
		t.Fatalf("a %s window holding %d results was fetched as %d windows and visited %d results, want 1 window visited whole", minimumSearchWindow, githubResultCap, windows, visited)
	}

	if _, visited, err := walk(githubResultCap + 1); err == nil || visited != 0 {
		t.Fatalf("a %s window holding %d results visited %d and returned %v, want it refused with nothing visited", minimumSearchWindow, githubResultCap+1, visited, err)
	}
}

// maximalRun is one workflow run as big as GitHub serves them: its head commit's message is the
// 65,536 characters GitHub truncates at, and the rest of the object carries the repository,
// head_repository and actor objects a real run does. Measured live, that is 79,943 bytes, the
// largest of 300 runs of a busy deploy repository.
func maximalRun(id int64, created time.Time) map[string]any {
	return map[string]any{
		"id": id, "head_sha": fmt.Sprintf("%040x", id), "status": "in_progress",
		"html_url":   fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id),
		"created_at": created.UTC().Format(time.RFC3339), "run_started_at": created.UTC().Format(time.RFC3339),
		"updated_at": created.UTC().Format(time.RFC3339),
		"head_commit": map[string]any{
			"id": fmt.Sprintf("%040x", id), "message": strings.Repeat("m", 65536),
			"timestamp": created.UTC().Format(time.RFC3339),
		},
		// The fixed weight of a run object beside its message: two whole repository objects of
		// URL templates plus two account objects, about 14 KB live.
		"repository":      map[string]any{"full_name": "acme/widgets", "description": strings.Repeat("r", 7000)},
		"head_repository": map[string]any{"full_name": "acme/widgets", "description": strings.Repeat("h", 7000)},
		"pull_requests":   []any{},
	}
}

// runsPage serves one page of a runs listing the way GitHub does: the runs created inside the
// request's own created=A..B window, newest first, cut to its per_page and page, with the
// window's whole count as total_count. A request whose window it cannot read is refused
// (refuseRequest): it runs on the fake server's goroutine.
func runsPage(t *testing.T, w http.ResponseWriter, r *http.Request, runs []map[string]any) {
	t.Helper()
	since, until, err := parseCreatedWindow(r.URL.Query().Get("created"))
	if err != nil {
		refuseRequest(t, w, "%v", err)
		return
	}
	var inWindow []map[string]any
	for _, run := range runs {
		created, err := time.Parse(time.RFC3339, run["created_at"].(string))
		if err != nil {
			refuseRequest(t, w, "parse fixture created_at: %v", err)
			return
		}
		if !created.Before(since) && !created.After(until) {
			inWindow = append(inWindow, run)
		}
	}
	perPage, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if perPage <= 0 {
		perPage = 30
	}
	if page <= 0 {
		page = 1
	}
	start := (page - 1) * perPage
	end := min(start+perPage, len(inWindow))
	if start > len(inWindow) {
		start = len(inWindow)
	}
	if end < len(inWindow) {
		githubtest.LinkNextPage(w, r, page+1)
	}
	mustEncode(t, w, map[string]any{"total_count": len(inWindow), "workflow_runs": inWindow[start:end]})
}

// parseCreatedWindow reads back the created=ISO..ISO qualifier the run listing sends, and answers
// an error naming what it could not read: a fake's handler refuses the request with it
// (refuseRequest), since it runs on the server's goroutine.
func parseCreatedWindow(created string) (since, until time.Time, err error) {
	bounds := strings.SplitN(created, "..", 2)
	if len(bounds) != 2 {
		return since, until, fmt.Errorf("created qualifier = %q, want ISO..ISO", created)
	}
	if since, err = time.Parse(time.RFC3339, bounds[0]); err != nil {
		return since, until, fmt.Errorf("parse created since %q: %w", bounds[0], err)
	}
	if until, err = time.Parse(time.RFC3339, bounds[1]); err != nil {
		return since, until, fmt.Errorf("parse created until %q: %w", bounds[1], err)
	}
	return since, until, nil
}

// TestListWorkflowRunsPagesABusyDeployRepositoryUnderTheResponseLimit is the deploy-run failure
// the production freshness row carried: "GitHub response body exceeds the 1048576-byte limit".
// A page of 40 runs this size is 3.2 MB at the measured worst case and measured past the cap in
// a real week of the deploy repository's history, which failed the pass identically on every
// retry, forever.
func TestListWorkflowRunsPagesABusyDeployRepositoryUnderTheResponseLimit(t *testing.T) {
	t.Parallel()
	since := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	until := since.Add(24 * time.Hour)
	runs := make([]map[string]any, 0, 25)
	for i := range 25 {
		runs = append(runs, maximalRun(int64(1000+i), until.Add(-time.Duration(i+1)*time.Minute)))
	}

	fake := newFakeGitHub(t)
	var largest int
	fake.handle("GET /repos/acme/widgets/actions/workflows/deploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		recorder := &countingWriter{ResponseWriter: w}
		runsPage(t, recorder, r, runs)
		if recorder.n > largest {
			largest = recorder.n
		}
	})

	got, err := collectWorkflowRuns(t.Context(), clock.Real(), fake.newTestClient(), "acme", "widgets", "deploy.yml", since, until)
	if err != nil {
		t.Fatalf("ListWorkflowRuns over a busy deploy repository: %v", err)
	}
	if len(got) != 25 {
		t.Fatalf("len(runs) = %d, want 25 (every run of the window, paged under the response limit)", len(got))
	}
	if largest >= 1<<20 {
		t.Fatalf("largest page = %d bytes, want under the %d-byte response limit", largest, 1<<20)
	}
}

// countingWriter counts the bytes a handler wrote, so a test can hold a page against githubapp's
// own response limit rather than only against what the client accepted.
type countingWriter struct {
	http.ResponseWriter
	n int
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.ResponseWriter.Write(p)
	c.n += n
	return n, err
}

// TestListWorkflowRunsRetriesAPageGitHubAnswersWithItsOwnTimeout is the PR-checks failure: a page
// that failed once failed the whole pass, which then restarted its 28-day window from the
// beginning and failed again. GitHub reports a query it gave up on as a 502 or a 504. The page is
// asked again after one wait of githubPageRetryWait, on a fake clock the row moves past it once
// the read has armed it.
func TestListWorkflowRunsRetriesAPageGitHubAnswersWithItsOwnTimeout(t *testing.T) {
	t.Parallel()
	since := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	until := since.Add(24 * time.Hour)
	runs := make([]map[string]any, 0, 25)
	for i := range 25 {
		runs = append(runs, smallRun(int64(2000+i), until.Add(-time.Duration(i+1)*time.Minute)))
	}

	fake := newFakeGitHub(t)
	var mu sync.Mutex
	timedOut := false
	attempts := 0
	fake.handle("GET /repos/acme/widgets/actions/workflows/deploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		attempts++
		first := !timedOut && r.URL.Query().Get("page") == "2"
		if first {
			timedOut = true
		}
		mu.Unlock()
		if first {
			http.Error(w, "upstream timed out", http.StatusGatewayTimeout)
			return
		}
		runsPage(t, w, r, runs)
	})

	client, waits := fake.newTestClient(), clocktest.New(until)
	var got []FetchedRun
	var err error
	spans := movePastPageRetries(t, waits, func() {
		got, err = collectWorkflowRuns(t.Context(), waits, client, "acme", "widgets", "deploy.yml", since, until)
	})
	if err != nil {
		t.Fatalf("ListWorkflowRuns across one page GitHub timed out on: %v", err)
	}
	if len(got) != 25 {
		t.Fatalf("len(runs) = %d, want 25 (the retried page's runs among them)", len(got))
	}
	if !timedOut {
		t.Fatal("the fake never answered a timeout, so the retry was never exercised")
	}
	if want := []time.Duration{githubPageRetryWait}; !slices.Equal(spans, want) {
		t.Fatalf("the listing waited %v between its tries, want %v: one wait of githubPageRetryWait before page 2 is asked again", spans, want)
	}
}

// TestListWorkflowRunsAsksAgainWithinTheCallOnlyForGitHubsOwnTimeouts: a page GitHub answers once
// with its own timeout answer, a 502 or a 504, is asked again within the call and read. Every
// other outage status, a 408, a 500, a 503 and the 429 of GitHub's rate limit, goes back to the
// caller after one ask, whose retry is the next reconcile pass (retryGitHubPage says why); the
// 429 as a *githubapp.RateLimitError, whose wait the caller keeps.
func TestListWorkflowRunsAsksAgainWithinTheCallOnlyForGitHubsOwnTimeouts(t *testing.T) {
	t.Parallel()
	since := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	until := since.Add(24 * time.Hour)
	runs := make([]map[string]any, 0, 25)
	for i := range 25 {
		runs = append(runs, smallRun(int64(2000+i), until.Add(-time.Duration(i+1)*time.Minute)))
	}
	for _, tc := range []struct {
		status  int
		retried bool
	}{
		{http.StatusBadGateway, true},
		{http.StatusGatewayTimeout, true},
		{http.StatusRequestTimeout, false},
		{http.StatusInternalServerError, false},
		{http.StatusServiceUnavailable, false},
		{http.StatusTooManyRequests, false},
	} {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			t.Parallel()
			fake := newFakeGitHub(t)
			var mu sync.Mutex
			failed, secondPages := false, 0
			fake.handle("GET /repos/acme/widgets/actions/workflows/deploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				second := r.URL.Query().Get("page") == "2"
				first := second && !failed
				if second {
					secondPages++
				}
				if first {
					failed = true
				}
				mu.Unlock()
				if first {
					http.Error(w, http.StatusText(tc.status), tc.status)
					return
				}
				runsPage(t, w, r, runs)
			})
			client, waits := fake.newTestClient(), clocktest.New(until)
			var got []FetchedRun
			var err error
			spans := movePastPageRetries(t, waits, func() {
				got, err = collectWorkflowRuns(t.Context(), waits, client, "acme", "widgets", "deploy.yml", since, until)
			})
			if !failed {
				t.Fatalf("the fake never answered %d, so the row is blind", tc.status)
			}
			if tc.retried {
				if err != nil || len(got) != 25 || secondPages != 2 {
					t.Fatalf("ListWorkflowRuns across a page answered %d once = %d runs, %v, page 2 asked %d times; want 25 runs, page 2 asked twice", tc.status, len(got), err, secondPages)
				}
				if want := []time.Duration{githubPageRetryWait}; !slices.Equal(spans, want) {
					t.Fatalf("ListWorkflowRuns across a page answered %d once waited %v between its tries, want %v", tc.status, spans, want)
				}
				return
			}
			if err == nil || secondPages != 1 || len(spans) != 0 {
				t.Fatalf("ListWorkflowRuns across a page answered %d = %d runs, %v, page 2 asked %d times after waits %v; want the failure, page 2 asked once, no wait", tc.status, len(got), err, secondPages, spans)
			}
			if _, limited := githubapp.AsRateLimit(err); limited != (tc.status == http.StatusTooManyRequests) {
				t.Fatalf("ListWorkflowRuns across a page answered %d = %v; want GitHub's rate limit for a 429 alone", tc.status, err)
			}
		})
	}
}

// smallRun is an ordinary workflow run: the shape, without the maximal commit message.
func smallRun(id int64, created time.Time) map[string]any {
	return map[string]any{
		"id": id, "head_sha": fmt.Sprintf("%040x", id), "status": "in_progress",
		"html_url":   fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id),
		"created_at": created.UTC().Format(time.RFC3339), "run_started_at": created.UTC().Format(time.RFC3339),
		"updated_at":  created.UTC().Format(time.RFC3339),
		"head_commit": map[string]any{"id": fmt.Sprintf("%040x", id), "message": "chore: a commit", "timestamp": created.UTC().Format(time.RFC3339)},
	}
}

// TestSearchMergedPullRequestsRetriesAPageGitHubAnswersWithItsOwnTimeout is the merged-PR search
// failure: one slow search page failed the whole installation's search, and with no progress kept
// the next pass restarted the same 28-day window. The page is asked again after one wait of
// githubPageRetryWait, on a fake clock the row moves past it once the search has armed it.
func TestSearchMergedPullRequestsRetriesAPageGitHubAnswersWithItsOwnTimeout(t *testing.T) {
	t.Parallel()
	since := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	until := since.Add(24 * time.Hour)

	fake := newFakeGitHub(t)
	var mu sync.Mutex
	timedOut := false
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		variables, ok := decodeGraphQLRequest(t, w, r)
		if !ok {
			return
		}
		after, _ := variables["after"].(string)
		mu.Lock()
		first := after != "" && !timedOut
		if first {
			timedOut = true
		}
		mu.Unlock()
		if first {
			http.Error(w, "upstream timed out", http.StatusBadGateway)
			return
		}
		if after == "" {
			mustEncode(t, w, searchAnswer(2, "cursor-1", true, []any{searchNode(1, "2024-01-01T01:00:00Z")}))
			return
		}
		mustEncode(t, w, searchAnswer(2, "cursor-2", false, []any{searchNode(2, "2024-01-01T02:00:00Z")}))
	})

	client, waits := fake.newTestClient(), clocktest.New(until)
	var found []FetchedPullRequest
	var err error
	spans := movePastPageRetries(t, waits, func() {
		found, err = SearchMergedPullRequests(t.Context(), waits, client, "acme", "widgets", []string{"octocat"}, since, until)
	})
	if err != nil {
		t.Fatalf("SearchMergedPullRequests across one page GitHub timed out on: %v", err)
	}
	if len(found) != 2 {
		t.Fatalf("len(found) = %d, want 2 (both pages, the retried one among them)", len(found))
	}
	if !timedOut {
		t.Fatal("the fake never answered a timeout, so the retry was never exercised")
	}
	if want := []time.Duration{githubPageRetryWait}; !slices.Equal(spans, want) {
		t.Fatalf("the search waited %v between its tries, want %v: one wait of githubPageRetryWait before the page is asked again", spans, want)
	}
}

// searchAnswer builds one GraphQL merged-PR search page.
func searchAnswer(count int, cursor string, hasNext bool, nodes []any) map[string]any {
	return map[string]any{"data": map[string]any{"search": map[string]any{
		"issueCount": count,
		"pageInfo":   map[string]any{"hasNextPage": hasNext, "endCursor": cursor},
		"nodes":      nodes,
	}}}
}

// searchNode builds one merged pull request as the search returns it.
func searchNode(number int, merged string) map[string]any {
	return map[string]any{
		"number": number, "title": fmt.Sprintf("feat: widget %d", number),
		"url":    fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
		"author": map[string]any{"login": "octocat"}, "createdAt": merged, "mergedAt": merged,
		"labels": map[string]any{"nodes": []any{map[string]any{"name": "non-task"}}},
	}
}

// TestAGitHubPageReadThatTimedOutIsAskedAgainInEitherShape holds the timeout rule of
// retryGitHubPage to both shapes net/http gives one read that timed out, as its transport decides
// by a race between its read and write loops: the read's own error directly under the client's
// *url.Error, or that error wrapped first as "readLoopPeekFailLocked: %w". *url.Error's own
// Timeout asks only the error it directly wraps, so a rule that stops at the *url.Error misses
// the second shape, and the page is then not asked again.
func TestAGitHubPageReadThatTimedOutIsAskedAgainInEitherShape(t *testing.T) {
	t.Parallel()
	read := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ETIMEDOUT)}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "the read's own error", err: &url.Error{Op: "Get", URL: "https://api.github.com/x", Err: read}},
		{name: "the read's error wrapped by the transport's read loop", err: &url.Error{Op: "Get", URL: "https://api.github.com/x",
			Err: fmt.Errorf("readLoopPeekFailLocked: %w", read)}},
	} {
		if !retryGitHubPage(context.Background(), 1, 0, tc.err) {
			t.Errorf("%s (%v): retryGitHubPage = false, want true: a page read that timed out is asked again", tc.name, tc.err)
		}
	}
}

// TestAPageEndsAtTheResultsReadsGitHubDeadline: on a context carrying a results read's GitHub
// deadline (WithGitHubDeadline), a page ends once it passes: a try in flight is cut and the page
// answers that try's error naming the deadline's cause, with no try after it; a wait before a retry
// ends with the answer before it; a wait for a call slot ends with the deadline's cause; and once
// the deadline has passed no try starts. Each try GitHub never answers ends only at the client's
// own bound of one call (githubapp.RequestTimeout), and each wait between tries is the real clock's,
// in a bubble of its own (synctest), so only the deadline ends a page before those would.
func TestAPageEndsAtTheResultsReadsGitHubDeadline(t *testing.T) {
	t.Parallel()
	cause := errors.New("the test's GitHub deadline passed")
	unanswered := func(ctx context.Context) ([]byte, int, http.Header, error) {
		call, cancel := context.WithTimeout(ctx, githubapp.RequestTimeout)
		defer cancel()
		<-call.Done()
		return nil, 0, nil, &url.Error{Op: "Get", URL: "https://api.github.com/repos/acme/widgets/pulls", Err: call.Err()}
	}
	gatewayTimeout := func(context.Context) ([]byte, int, http.Header, error) {
		return nil, http.StatusGatewayTimeout, nil, nil
	}
	for _, row := range []struct {
		name string
		// deadline is how long after the page begins its deadline passes, 0 where it passed before.
		deadline time.Duration
		// capTaken has the read's one call slot taken before the page begins.
		capTaken bool
		try      func(context.Context) ([]byte, int, http.Header, error)
		// tries and status are the tries the page makes and the status it answers; wantCause is
		// whether its error names the deadline's cause, and else it answers none.
		tries     int
		status    int
		wantCause bool
	}{
		{name: "a try in flight is cut, naming the deadline's cause, and no try follows",
			deadline: 4 * time.Second, try: unanswered, tries: 1, wantCause: true},
		{name: "a wait before a retry ends with the answer before it",
			deadline: 2 * time.Second, try: gatewayTimeout, tries: 2, status: http.StatusGatewayTimeout},
		{name: "a wait for a call slot ends with the deadline's cause",
			deadline: 4 * time.Second, capTaken: true, try: gatewayTimeout, wantCause: true},
		{name: "no try starts once the deadline has passed", try: gatewayTimeout, wantCause: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				stop, pass := context.WithCancelCause(t.Context())
				if row.deadline == 0 {
					pass(cause)
				} else {
					passing := time.AfterFunc(row.deadline, func() { pass(cause) })
					defer passing.Stop()
				}
				ctx := WithCallSlots(t.Context(), make(chan struct{}, 1), 1)
				if row.capTaken {
					release, err := takeCallSlot(ctx)
					if err != nil {
						t.Fatalf("take the read's one call slot: %v", err)
					}
					defer release()
				}
				tries, began := 0, time.Now()
				_, status, _, err := askGitHubPage(WithGitHubDeadline(ctx, stop), clock.Real(), func(asked context.Context) ([]byte, int, http.Header, error) {
					tries++
					return row.try(asked)
				})
				if took := time.Since(began); took != row.deadline {
					t.Errorf("the page ended %s after it began, want %s, as its deadline passed", took, row.deadline)
				}
				if tries != row.tries || status != row.status {
					t.Errorf("the page made %d tries and answered status %d, want %d and %d", tries, status, row.tries, row.status)
				}
				switch {
				case row.wantCause && (!errors.Is(err, cause) || !strings.Contains(err.Error(), cause.Error())):
					t.Errorf("the page answered %v, want an error naming the deadline's cause %q", err, cause)
				case !row.wantCause && err != nil:
					t.Errorf("the page answered %v, want the last try's answer, which names no error", err)
				}
			})
		})
	}
}

// TestReconcileResumesWorkflowRunsWhereAFailedPassStopped is the structural half of the
// production failure: with the whole pass's progress recorded in one timestamp that only advanced
// when every step succeeded, a 28-day backfill of a busy repository -- tens of thousands of
// requests, past one installation's hourly rate limit -- could never finish one, since each pass
// restarted it from the beginning.
func TestReconcileResumesWorkflowRunsWhereAFailedPassStopped(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	// This test is the regular runs/deploy step's: a finished backfill lists nothing, so every
	// listing it records is the regular step's.
	finished := time.Now().UTC()
	for _, backfill := range []struct{ step, path string }{
		{backfillStep(DeliveryRunKindDeploy), ".github/workflows/deploy.yml"},
		{backfillStep(DeliveryRunKindPRChecks), ".github/workflows/pr-checks.yml"},
		{createdAtBackfillStep, ".github/workflows/deploy.yml"},
	} {
		if err := StartBackfillProgress(ctx, pool, backfill.step, runsProgressScope("acme/widgets", backfill.path), finished, finished); err != nil {
			t.Fatalf("finish the %s backfill: %v", backfill.step, err)
		}
	}

	start := finished.Add(-27 * 24 * time.Hour)
	runs := make([]map[string]any, 0, 300)
	for i := range 300 {
		runs = append(runs, smallRun(int64(3000+i), start.Add(time.Duration(i)*2*time.Hour)))
	}
	// The failure is the second half of the window: every window starting at or after it fails,
	// so the first pass completes the windows before it and stops there.
	failFrom := start.Add(13 * 24 * time.Hour)

	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, searchAnswer(0, "", false, []any{}))
	})
	fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fpr-checks.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	})
	var mu sync.Mutex
	failing := true
	var windowStarts []time.Time
	fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fdeploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		since, _, err := parseCreatedWindow(r.URL.Query().Get("created"))
		if err != nil {
			refuseRequest(t, w, "%v", err)
			return
		}
		mu.Lock()
		windowStarts = append(windowStarts, since)
		refuse := failing && !since.Before(failFrom)
		mu.Unlock()
		if refuse {
			http.Error(w, "server error", http.StatusInternalServerError)
			return
		}
		runsPage(t, w, r, runs)
	})

	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	reconcile.runOnce(ctx)

	settings, err := GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("GetSettings after the failed pass: %v", err)
	}
	if settings.LastError == nil || !strings.Contains(*settings.LastError, "deploy workflow runs") {
		t.Fatalf("settings.LastError = %v, want the failed deploy-run step named", settings.LastError)
	}
	if settings.LastReconcileAt != nil {
		t.Fatalf("settings.LastReconcileAt = %v, want nil after a failed pass", settings.LastReconcileAt)
	}
	stored := countRuns(t, ctx, pool)
	if stored == 0 {
		t.Fatal("delivery_runs is empty after the failed pass, want the windows before the failure imported")
	}

	mu.Lock()
	failing = false
	windowStarts = nil
	mu.Unlock()
	reconcile.runOnce(ctx)

	settings, err = GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("GetSettings after the resumed pass: %v", err)
	}
	if settings.LastError != nil {
		t.Fatalf("settings.LastError = %q, want nil once the pass succeeded", *settings.LastError)
	}
	if settings.LastReconcileAt == nil {
		t.Fatal("settings.LastReconcileAt = nil, want the successful pass recorded")
	}
	if got := countRuns(t, ctx, pool); got != 300 {
		t.Fatalf("delivery_runs rows = %d, want 300", got)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(windowStarts) == 0 {
		t.Fatal("the resumed pass listed no runs at all")
	}
	earliest := windowStarts[0]
	for _, at := range windowStarts {
		if at.Before(earliest) {
			earliest = at
		}
	}
	// The resumed pass must start where the failed one stopped, less the overlap it re-reads for
	// GitHub's index lag -- not at the 28-day backfill window, which is what a pass that forgets
	// what it did starts from.
	if resumeFloor := failFrom.Add(-reconcileOverlap - time.Minute); earliest.Before(resumeFloor) {
		t.Fatalf("the resumed pass's earliest window started %s, want no earlier than %s (where the failed pass stopped, less the overlap)",
			earliest.Format(time.RFC3339), resumeFloor.Format(time.RFC3339))
	}
}

// countRuns counts the stored delivery_runs rows.
func countRuns(t *testing.T, ctx context.Context, pool *store.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(ctx, "select count(*) from delivery_runs").Scan(&count); err != nil {
		t.Fatalf("count delivery_runs: %v", err)
	}
	return count
}

// TestReconcilePrunesProgressOfAnInstallationThatNoLongerExists holds the one thing that ever
// deletes a merged-PR progress row: the step's own installation listing. An App installation
// that is removed, or whose repositories move to another, leaves a row keyed by an id no listing
// answers for again, and nothing else would ever collect it.
func TestReconcilePrunesProgressOfAnInstallationThatNoLongerExists(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	scope := searchProgressScope(settings)

	live, removed := int64(1), int64(999)
	for _, installationID := range []int64{live, removed} {
		if err := RecordReconcileProgress(ctx, pool, mergedPullRequestsStep(installationID), scope, time.Now().UTC().Add(-time.Hour)); err != nil {
			t.Fatalf("seed installation %d progress: %v", installationID, err)
		}
	}

	fake := newFakeGitHub(t)
	fake.installations = []fakeInstallation{{id: live, repos: []string{"acme/widgets"}}}
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)

	rows, err := pool.Query(ctx, `select step from delivery_reconcile_progress where starts_with(step, $1) order by step`, mergedPullRequestsStepPrefix)
	if err != nil {
		t.Fatalf("read progress steps: %v", err)
	}
	defer rows.Close()
	var steps []string
	for rows.Next() {
		var step string
		if err := rows.Scan(&step); err != nil {
			t.Fatalf("scan progress step: %v", err)
		}
		steps = append(steps, step)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read progress steps: %v", err)
	}
	if slices.Contains(steps, mergedPullRequestsStep(removed)) {
		t.Fatalf("progress steps = %v, want the removed installation's row gone", steps)
	}
	if !slices.Contains(steps, mergedPullRequestsStep(live)) {
		t.Fatalf("progress steps = %v, want the live installation's row kept", steps)
	}
}

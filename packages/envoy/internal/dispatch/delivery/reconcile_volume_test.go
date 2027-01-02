package delivery

import (
	"context"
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
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var movedClockStart = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

type pageAnswer struct {
	status int
	err    error
}

// If this test fails because it is brittle, delete it.
func TestAPageRetryWaitsOneThenTwoSecondsOnTheCallersClock(t *testing.T) {
	t.Parallel()
	for attempt, want := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 3: 2 * time.Second, 4: 2 * time.Second} {
		if got := githubPageBackoff.Ceiling(attempt); got != want {
			t.Fatalf("githubPageBackoff.Ceiling(%d) = %s, want %s", attempt, got, want)
		}
	}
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

func TestAListingOfMoreRunsThanGitHubListsIsReadInHalvesOrRefused(t *testing.T) {
	t.Parallel()
	since := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	newClient := func(t *testing.T, perSecond, seconds int) *githubapp.Client {
		t.Helper()
		runs := make([]map[string]any, 0, perSecond*seconds)
		for i := range perSecond * seconds {
			runs = append(runs, smallRun(int64(i+1), since.Add(time.Duration(i/perSecond)*time.Second)))
		}
		fake := newFakeGitHub(t)
		fake.handle("GET /repos/acme/widgets/actions/workflows/deploy.yml/runs", func(w http.ResponseWriter, r *http.Request) {
			runsPage(t, w, r, runs)
		})
		return fake.newTestClient()
	}
	list := func(t *testing.T, client *githubapp.Client, until time.Time) ([]FetchedRun, error) {
		t.Helper()
		return ListWorkflowEventRuns(t.Context(), client, "acme", "widgets", "deploy.yml", "push", since, until)
	}

	t.Run("a range that can be halved is read whole and once, its earlier half first", func(t *testing.T) {
		t.Parallel()
		const perSecond, seconds = githubResultCap/4 + 1, 4
		got, err := list(t, newClient(t, perSecond, seconds), since.Add((seconds-1)*time.Second))
		if err != nil || len(got) != perSecond*seconds {
			t.Fatalf("a range of %d runs = %d runs, %v; want every one", perSecond*seconds, len(got), err)
		}
		for i, run := range got {
			if run.RunID != int64(i+1) {
				t.Fatalf("run %d of the listing has the id %d, want %d", i, run.RunID, i+1)
			}
		}
	})
	t.Run("a second that holds as many runs as GitHub lists is read whole", func(t *testing.T) {
		t.Parallel()
		if got, err := list(t, newClient(t, githubResultCap, 1), since.Add(time.Second)); err != nil || len(got) != githubResultCap {
			t.Fatalf("a second of %d runs = %d runs, %v; want every one", githubResultCap, len(got), err)
		}
	})
	t.Run("a second that holds one run more is refused", func(t *testing.T) {
		t.Parallel()
		if got, err := list(t, newClient(t, githubResultCap+1, 1), since.Add(time.Second)); err == nil || got != nil {
			t.Fatalf("a second of %d runs = %d runs, %v; want it refused", githubResultCap+1, len(got), err)
		}
	})
}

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
		"repository":      map[string]any{"full_name": "acme/widgets", "description": strings.Repeat("r", 7000)},
		"head_repository": map[string]any{"full_name": "acme/widgets", "description": strings.Repeat("h", 7000)},
		"pull_requests":   []any{},
	}
}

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

func TestListWorkflowEventRunsPagesABusyRepositoryUnderTheResponseLimit(t *testing.T) {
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

	got, err := ListWorkflowEventRuns(t.Context(), fake.newTestClient(), "acme", "widgets", "deploy.yml", "push", since, until)
	if err != nil {
		t.Fatalf("ListWorkflowEventRuns over a busy repository: %v", err)
	}
	if len(got) != 25 {
		t.Fatalf("len(runs) = %d, want 25 (every run of the window, paged under the response limit)", len(got))
	}
	if largest >= 1<<20 {
		t.Fatalf("largest page = %d bytes, want under the %d-byte response limit", largest, 1<<20)
	}
}

type countingWriter struct {
	http.ResponseWriter
	n int
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.ResponseWriter.Write(p)
	c.n += n
	return n, err
}

func TestListWorkflowEventRunsAsksAgainWithinTheCallOnlyForGitHubsOwnTimeouts(t *testing.T) {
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
			waits := clocktest.New(until)
			var got []FetchedRun
			var err error
			spans := movePastPageRetries(t, waits, func() {
				got, err = listRunsInWindow(t.Context(), fake.newTestClient(), pageRetry(waits), "acme", "widgets", "deploy.yml", "push", since, until)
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

func smallRun(id int64, created time.Time) map[string]any {
	return map[string]any{
		"id": id, "head_sha": fmt.Sprintf("%040x", id), "status": "in_progress",
		"html_url":   fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id),
		"created_at": created.UTC().Format(time.RFC3339), "run_started_at": created.UTC().Format(time.RFC3339),
		"updated_at":  created.UTC().Format(time.RFC3339),
		"head_commit": map[string]any{"id": fmt.Sprintf("%040x", id), "message": "chore: a commit", "timestamp": created.UTC().Format(time.RFC3339)},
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

package delivery

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestAReadinessObservationFailureIsRetried(t *testing.T) {
	t.Parallel()
	testWindowHTTPRetry(t, "/graphql", "p0:pullRequest(number:$n0)", func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub) windowRetryProbe {
		const repo = "acme/widgets"
		r.ci = &windowTestCI{}
		r.WithGitHubReadiness([]string{repo})
		fake.readinessRepos = map[string]bool{repo: true}
		fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
		if err := r.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		return windowRetryProbe{
			read: func() error { return r.sweepGitHubReadiness(t.Context()) },
			verify: func() {
				got := readGitHubReadinessTest(t, r)
				if got["head"] != "head-7" || got["base"] != "base" ||
					got["review"] != "APPROVED" || got["conflict"] != "MERGEABLE" {
					t.Fatalf("#7's observation after the retry = %v", got)
				}
			},
		}
	})
}

func TestWindowGitHubFactReadsRetryGatewayFailures(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, path, query string
		prepare           func(*testing.T, *WindowReconcile, *windowTestGitHub) windowRetryProbe
	}{
		{name: "queue-and-default-branch", path: "/graphql", query: "mergeQueue"},
		{name: "branch-rules", path: "/repos/acme/widgets/rules/branches/main"},
		{name: "open-list", path: "/graphql", query: "pullRequests(states:OPEN"},
		{name: "installation-lookup", path: "/repos/acme/widgets/installation"},
		{name: "retained-batch", path: "/graphql", query: "p0:pullRequest(number:$n0)", prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub) windowRetryProbe {
			r.WithEveryPullRequest([]string{"acme/widgets"})
			fake.direct[7], fake.pulls = fake.pulls[0], nil
			return windowRetryProbe{verify: func() {
				p := windowFactsOf(t, r, 7)
				if p.Head.HeadSHA != "head-7" || p.Facts == nil {
					t.Fatalf("retained #7 was not read after the retry: %+v", p)
				}
			}}
		}},
	} {
		t.Run(row.name, func(t *testing.T) { testWindowHTTPRetry(t, row.path, row.query, row.prepare) })
	}
}

type windowRetryProbe struct {
	read   func() error
	verify func()
}

func testWindowHTTPRetry(t *testing.T, path, query string, prepare func(*testing.T, *WindowReconcile, *windowTestGitHub) windowRetryProbe) {
	t.Helper()
	for _, row := range []struct {
		name  string
		codes []int
		want  int
	}{
		{"gateway-timeouts", []int{http.StatusBadGateway, http.StatusGatewayTimeout}, 3},
		{"forbidden", []int{http.StatusForbidden}, 1},
		{"exhausted", []int{http.StatusBadGateway, http.StatusBadGateway, http.StatusBadGateway}, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			var attempts int
			clock := clocktest.New(windowTestStart)
			r, fake := windowTestReconcileWithClock(t, &windowTestCI{present: true}, false, clock)
			var probe windowRetryProbe
			if prepare != nil {
				probe = prepare(t, r, fake)
			}
			if probe.read == nil {
				probe.read = func() error { return r.Pass(t.Context()) }
			}
			fake.mu.Lock()
			fake.reply = func(w http.ResponseWriter, gotPath, gotQuery string) bool {
				if gotPath != path || !strings.Contains(gotQuery, query) {
					return false
				}
				attempts++
				if attempts <= len(row.codes) {
					w.WriteHeader(row.codes[attempts-1])
					return true
				}
				return false
			}
			fake.mu.Unlock()
			var waits []time.Duration
			var wantWait time.Duration
			if row.want == 3 {
				waits = []time.Duration{time.Second, 2 * time.Second}
				wantWait = 3 * time.Second
			}
			err := callPastPageRetries(t, r, probe.read, waits...)
			fake.mu.Lock()
			got := attempts
			fake.mu.Unlock()
			if wantErr := row.name != "gateway-timeouts"; got != row.want || (err != nil) != wantErr {
				t.Fatalf("read %s (%s) tried %d times and returned %v; want %d attempts and error=%t", path, query, got, err, row.want, wantErr)
			}
			if elapsed := r.clock.Now().Sub(windowTestStart); elapsed != wantWait {
				t.Fatalf("retry waits took %s on the clock, want %s", elapsed, wantWait)
			}
			if err == nil && probe.verify != nil {
				probe.verify()
			}
		})
	}
}

type windowLegacyRead func() (cistore.State, bool, error)

func (read windowLegacyRead) Head(context.Context, string, string, string, string) (cistore.State, bool, error) {
	return read()
}

func TestWindowLegacyCIReadRetriesTimeouts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		failure error
		want    int
	}{
		{"timeout", context.DeadlineExceeded, 2},
		{"refused", errors.New("permission denied"), 1},
		{"absent", nil, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			attempts := 0
			r, _ := newWindowTestReconcile(t, nil)
			if err := cievents.SetServing(t.Context(), r.pool, 0, false); err != nil {
				t.Fatal(err)
			}
			r.WithLegacyCI(windowLegacyRead(func() (cistore.State, bool, error) {
				attempts++
				if attempts == 2 {
					return cistore.State{Checks: map[string]cistore.Check{"ci-ok": {
						Status: "completed", Conclusion: "success", CheckRunID: 1, AppID: "15368",
						StartedAt: windowRunStart.Format(time.RFC3339),
					}}}, true, nil
				}
				return cistore.State{}, false, row.failure
			}))
			var waits []time.Duration
			if row.want == 2 {
				waits = []time.Duration{time.Second}
			}
			if err := callPastPageRetries(t, r, func() error { return r.Pass(t.Context()) }, waits...); err != nil {
				t.Fatal(err)
			}
			if attempts != row.want {
				t.Fatalf("CI record read tried %d times, want %d", attempts, row.want)
			}
			facts := windowFactsOf(t, r, 7).Facts
			if facts == nil {
				t.Fatal("#7 has no facts")
			}
			if row.name == "timeout" {
				if facts.ChecksHead != "head-7" || !slices.Contains(facts.PassedChecks, "ci-ok") || slices.Contains(facts.Unread, mergewindow.UnreadChecks) {
					t.Fatalf("#7's checks after a timeout and a successful read: %+v", facts)
				}
			} else if !slices.Contains(facts.Unread, mergewindow.UnreadChecks) {
				t.Fatalf("#7's checks did not stay unread: %+v", facts)
			}
		})
	}
}

func TestWindowStoredCIReadLeavesTimeoutUnreadWithoutRetrying(t *testing.T) {
	t.Parallel()
	attempts := 0
	ci := &windowTestCI{err: context.DeadlineExceeded, during: func() { attempts++ }}
	r, _ := newWindowTestReconcile(t, ci)
	if err := callPastPageRetries(t, r, func() error { return r.Pass(t.Context()) }); err != nil {
		t.Fatal(err)
	}
	if facts := windowFactsOf(t, r, 7).Facts; attempts != 1 || facts == nil || !slices.Contains(facts.Unread, mergewindow.UnreadChecks) {
		t.Fatalf("after a stored CI read timed out: %d reads, facts %+v; want one read and unread checks", attempts, facts)
	}
}

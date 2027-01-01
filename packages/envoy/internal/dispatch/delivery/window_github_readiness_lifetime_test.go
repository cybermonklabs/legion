package delivery

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type readinessLifetimeTransport func(*http.Request) (*http.Response, error)

func (transport readinessLifetimeTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}

func TestWindowReconcileRunWaitsForActualReadinessReturn(t *testing.T) {
	t.Parallel()
	for _, child := range []string{"repair", "sweep"} {
		t.Run(child, func(t *testing.T) {
			r, fake, in := newPrimedReadinessIntake(t)
			if got := readGitHubReadinessTest(t, r)["review"]; got != "APPROVED" {
				t.Fatalf("initial readiness review = %v, want APPROVED", got)
			}
			c := r.clock.(*clocktest.Fake)
			var wake chan struct{}
			idle := make(chan struct{}, 1)
			if child == "repair" {
				r.WithEventFeed(CaughtUpWindowEventFeed())
				wake = make(chan struct{}, 1)
				setWaitingReadiness(t, r, func() {
					select {
					case idle <- struct{}{}:
					default:
					}
				})
			}
			entered := make(chan context.Context, 1)
			returned, release := make(chan struct{}), make(chan struct{})
			open := sync.OnceFunc(func() { close(release) })
			transport := readinessLifetimeTransport(func(request *http.Request) (*http.Response, error) {
				if request.Method != http.MethodPost || githubtest.Path(request.URL.Path) != "/graphql" {
					return http.DefaultTransport.RoundTrip(request)
				}
				body, err := request.GetBody()
				if err != nil {
					return nil, err
				}
				var query struct {
					Query     string `json:"query"`
					Variables struct {
						Owner  string `json:"owner"`
						Name   string `json:"name"`
						Number int    `json:"n0"`
					} `json:"variables"`
				}
				err = json.NewDecoder(body).Decode(&query)
				_ = body.Close()
				if err != nil {
					return nil, err
				}
				response, err := http.DefaultTransport.RoundTrip(request)
				if err != nil || query.Variables.Owner != "acme" || query.Variables.Name != "widgets" ||
					query.Variables.Number != 7 || !strings.Contains(query.Query, "readinessHead:statusCheckRollup") {
					return response, err
				}
				defer close(returned)
				entered <- request.Context()
				<-release
				_ = response.Body.Close()
				return nil, request.Context().Err()
			})
			r.github = fake.app.newTestClient(
				githubapp.WithHTTPClient(&http.Client{Transport: transport}),
				githubapp.WithLimits(ratelimit.New(r.pool)),
				githubapptest.WithRateLimitClock(c),
				githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
			leases := windowReconcileLeaseOf(t, r)
			callers, err := r.pool.Leases()
			if err != nil {
				t.Fatal(err)
			}
			repairLeases, err := callers.For(windowReadinessRepairLease)
			if err != nil {
				t.Fatal(err)
			}
			sweepLeases, err := callers.For(windowReadinessSweepLease)
			if err != nil {
				t.Fatal(err)
			}
			var waits testwait.Stream[time.Time]
			setWaiting(t, r, func(at time.Time, _ bool) { waits.Add(at) })
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				defer close(done)
				r.Run(ctx, leases, repairLeases, sweepLeases, wake, 0)
			}()
			t.Cleanup(func() {
				cancel()
				open()
				testwait.ReceiveInCleanup(t, "the readiness-owning Run to return", done)
			})
			if child == "repair" {
				c.Set(testwait.Next(t, "the refresh that follows a bounded boot pass to be due", &waits, func(at time.Time) bool {
					return at.After(c.Now()) && at.Before(windowTestSecondDue)
				}))
			}
			testwait.Next(t, "the ordinary boot pass to finish", &waits, func(at time.Time) bool {
				return at.Equal(windowTestSecondDue)
			})
			if child == "repair" {
				testwait.Receive(t, "the readiness repair to become idle", idle)
			}
			fresh := readinessTestPull("MERGEABLE", "base")
			fresh["reviewDecision"] = "CHANGES_REQUESTED"
			fake.mu.Lock()
			fake.direct[7] = fresh
			fake.mu.Unlock()
			event := windowBodyEnvelope(t, "readiness-lifetime-review", "pr.7.review", "pull_request_review",
				windowReviewBody(7, 701, "bob", "changes_requested", "head-7", "head-7", "2026-09-03T12:03:00Z"))
			if _, err := in.route(t.Context(), nil, event); err != nil {
				t.Fatal(err)
			}
			if got := readGitHubReadinessTest(t, r)["review"]; got != "" {
				t.Fatalf("delivered change left readiness review = %v, want unread", got)
			}
			lease := windowReadinessRepairLease
			if child == "repair" {
				c.Advance(2 * windowWakeGap)
				wake <- struct{}{}
			} else {
				lease = windowReadinessSweepLease
				first := windowTestStart.Add(windowReadinessSweepInterval)
				c.AwaitArmedAt(t, "the independent readiness sweep", first)
				c.Set(first)
			}
			requestCtx := testwait.Receive(t, "the actual readiness GitHub answer held in its transport", entered)
			if held, err := duty.LeaseHeld(t.Context(), r.pool, lease); err != nil || !held {
				t.Fatalf("readiness %s reached GitHub without its lease: held=%t, error=%v", child, held, err)
			}
			cancel()
			testwait.Receive(t, "the held readiness request to observe process cancellation", requestCtx.Done())
			testwait.Quiet(t, "Run return while its readiness child still holds the GitHub transport", done, 100*time.Millisecond,
				"real PostgreSQL and HTTP calls cannot run inside synctest; the canceled request does not show that Run has handled cancellation, and releasing the answer would remove the held-child condition")
			open()
			if _, ok := testwait.Within(done, time.Second); !ok {
				t.Fatal("Run did not return within one second of releasing its readiness child")
			}
			select {
			case <-returned:
			default:
				t.Fatal("Run returned before its readiness GitHub transport returned")
			}
			if got := readGitHubReadinessTest(t, r)["review"]; got != "" {
				t.Fatalf("canceled readiness pass published review = %v, want unread", got)
			}
		})
	}
}

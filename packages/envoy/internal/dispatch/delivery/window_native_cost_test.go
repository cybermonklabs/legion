package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestAWindowQueryCountsItsPriceItsTimeAndItsSlotWaitApart(t *testing.T) {
	t.Parallel()
	const price = int64(7)
	for _, limited := range []bool{false, true} {
		t.Run(fmt.Sprintf("limited=%t", limited), func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			clock := clocktest.New(windowTestStart)
			var receipts logtest.Buffer
			stream := githubrate.NewReceiptStream(githubrate.ProcessIdentity{Program: "dispatch", Process: "dispatch-0", Instance: "pacing-instance", Revision: "fixture-revision"},
				slog.New(slog.NewJSONHandler(&receipts, nil)), clock.Now)
			defer stream.Close()
			counter := githubrate.NewCounter()
			counter.SetReceiptStream(stream)
			fake := newFakeGitHub(t)
			fake.handle("POST /graphql", func(w http.ResponseWriter, _ *http.Request) {
				clock.Advance(time.Second)
				if limited {
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("X-RateLimit-Reset", fmt.Sprint(time.Now().Add(time.Minute).Unix()))
					_, _ = fmt.Fprintf(w, `{"data":{"rateLimit":{"cost":%d}},"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`, price)
					return
				}
				_, _ = fmt.Fprintf(w, `{"data":{"rateLimit":{"cost":%d}}}`, price)
			})
			limits := windowTestSlot{Limits: ratelimit.New(pool), clock: clock}
			client := fake.newHoldingClient(githubapp.WithRateCounter(counter), githubapp.WithLimits(limits), githubapp.WithRateLimitClock(clock))
			r := NewWindowReconcile(pool, client, &windowTestCI{}, []string{"acme/widgets"}, nil)
			r.clock = clock
			ctx, cancel := clock.WithTimeout(githubrate.WithCaller(ctx, "merge_window"), windowPassTimeout)
			defer cancel()
			var cost windowPassCost
			var data any
			_, err := r.query(ctx, windowRepo{owner: "acme", name: "widgets"}, "query { rateLimit { cost } }", nil, &data, &cost)
			if cost.points != price || cost.queries != 1 || cost.github != time.Second || cost.wait != 5*time.Second {
				t.Fatalf("points %d, queries %d, GitHub time %s and slot wait %s; want %d, 1, 1s and 5s", cost.points, cost.queries, cost.github, cost.wait, price)
			}
			if _, ok := githubapp.AsRateLimit(err); ok != limited || (!limited && err != nil) {
				t.Fatalf("the query returned %v; want a priced rate limit %t", err, limited)
			}
			for _, line := range logtest.JSONLines(t, receipts.String()) {
				if line["kind"] == "price" && line["outcome"] == "priced" && line["amount"] == float64(price) {
					return
				}
			}
			t.Fatalf("no price was recorded: %s", receipts.String())
		})
	}
}

type windowTestSlot struct {
	githubapp.Limits
	clock *clocktest.Fake
}

func (s windowTestSlot) Wait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	s.clock.Advance(2 * time.Second)
	return s.Limits.Wait(ctx, scope)
}

func (s windowTestSlot) TakeGraphQLSlot(context.Context, int64, bool) (func(), error) {
	s.clock.Advance(5 * time.Second)
	return func() {}, nil
}

func TestGitHubReadinessUsesDistinctGraphQLLanesAndPacesOnlyRequestTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		bulk bool
		wait time.Duration
	}{
		{name: "ordinary census", bulk: true},
		{name: "readiness census", bulk: true, wait: 2333333333 * time.Nanosecond},
		{name: "event repair", wait: 9 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
			clock := &readinessLaneClock{Fake: clocktest.New(windowTestStart)}
			slots := &readinessTestSlots{Limits: ratelimit.New(r.pool), clock: clock}
			r.clock = clock
			r.github = fake.app.newHoldingClient(githubapp.WithLimits(slots), githubapp.WithRateLimitClock(clock))
			fake.readinessQueryTime = func(_, _ string) { clock.Advance(time.Second) }

			var err error
			switch tc.name {
			case "ordinary census":
				err = r.Pass(ctx)
			case "readiness census":
				if err := r.Pass(ctx); err != nil {
					t.Fatal(err)
				}
				slots.lanes, clock.waits = nil, nil
				err = r.sweepGitHubReadiness(ctx)
			case "event repair":
				primeReadiness(t, r)
				in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
					windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
				e := windowBodyEnvelope(t, "approval-for-lane", "pr.7.review", "pull_request_review",
					windowReviewBody(7, 701, "bob", "approved", "head-7", "head-7", "2026-09-03T12:03:00Z"))
				if _, err := in.route(ctx, nil, e); err != nil {
					t.Fatal(err)
				}
				slots.lanes, clock.waits = nil, nil
				_, err = r.refreshGitHubReadiness(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(slots.lanes) == 0 {
				t.Fatal("the operation took no GitHub GraphQL slot")
			}
			for i, bulk := range slots.lanes {
				if bulk != tc.bulk {
					t.Errorf("request %d used bulk=%t, want %t", i, bulk, tc.bulk)
				}
			}
			if tc.wait == 0 {
				if len(clock.waits) != 0 {
					t.Fatalf("ordinary reads added a pacing delay: %v", clock.waits)
				}
				return
			}
			if len(clock.waits) != len(slots.lanes) {
				t.Errorf("paced %d of %d requests, delays %v", len(clock.waits), len(slots.lanes), clock.waits)
			}
			for _, wait := range clock.waits {
				if wait != tc.wait {
					t.Errorf("paced a one-second HTTP request with five seconds of slot wait for %s, want %s",
						wait, tc.wait)
				}
			}
		})
	}
}

type readinessLaneClock struct {
	*clocktest.Fake
	held  bool
	waits []time.Duration
}

func (c *readinessLaneClock) Sleep(ctx context.Context, d time.Duration) error {
	if c.held && d > 0 {
		return fmt.Errorf("pacing for %s while holding a GraphQL slot", d)
	}
	if d > 0 {
		c.waits = append(c.waits, d)
		c.Advance(d)
	}
	return ctx.Err()
}

type readinessTestSlots struct {
	githubapp.Limits
	clock *readinessLaneClock
	lanes []bool
}

func (s *readinessTestSlots) TakeGraphQLSlot(_ context.Context, _ int64, bulk bool) (func(), error) {
	s.lanes = append(s.lanes, bulk)
	s.clock.Advance(5 * time.Second)
	s.clock.held = true
	return func() { s.clock.held = false }, nil
}

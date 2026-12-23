package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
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

func TestWindowGraphQLRetryCountsEachRequestAndStopsAtAnUnsentSlotError(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		slotErr    error
		queries    int
		points     int64
		http, wait time.Duration
	}{
		{name: "gateway timeout then success", queries: 2, points: 7, http: 2 * time.Second, wait: 10 * time.Second},
		{name: "local slot deadline", slotErr: context.DeadlineExceeded, wait: 5 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			pace := newWindowPace(time.Second)
			var sent atomic.Int32
			fake := newFakeGitHub(t)
			fake.handle("POST /graphql", func(w http.ResponseWriter, _ *http.Request) {
				pace.query()
				if sent.Add(1) == 1 {
					w.WriteHeader(http.StatusGatewayTimeout)
					return
				}
				_, _ = fmt.Fprint(w, `{"data":{"rateLimit":{"cost":7}}}`)
			})
			limits := windowTestSlot{Limits: ratelimit.New(pool), clock: pace.Fake, err: row.slotErr}
			client := fake.newHoldingClient(githubapp.WithLimits(limits), githubapp.WithRateLimitClock(pace))
			r := NewWindowReconcile(pool, client, &windowTestCI{}, []string{"acme/widgets"}, nil)
			r.clock = pace
			ctx, cancel := pace.WithTimeout(ctx, windowPassTimeout)
			defer cancel()
			var cost windowPassCost
			var data any
			_, err := r.query(ctx, windowRepo{owner: "acme", name: "widgets"}, "query { rateLimit { cost } }", nil, &data, &cost)
			if !errors.Is(err, row.slotErr) {
				t.Fatalf("query returned %v, want %v", err, row.slotErr)
			}
			if int(sent.Load()) != row.queries || cost.queries != row.queries || cost.points != row.points ||
				cost.github != row.http || cost.wait != row.wait {
				t.Fatalf("requests sent=%d, counted=%d, points=%d, HTTP=%s, slot wait=%s; want %d sent and counted, %d points, HTTP=%s, slot wait=%s",
					sent.Load(), cost.queries, cost.points, cost.github, cost.wait, row.queries, row.points, row.http, row.wait)
			}
		})
	}
}

func TestSearchGraphQLPageDoesNotRetryALocalSlotDeadline(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	pace := newWindowPace(time.Second)
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, _ *http.Request) {
		t.Error("a search page reached GitHub after failing to take a local slot")
		w.WriteHeader(http.StatusInternalServerError)
	})
	var takes int
	limits := windowTestSlot{Limits: ratelimit.New(pool), clock: pace.Fake, err: context.DeadlineExceeded, takes: &takes}
	client := fake.newHoldingClient(githubapp.WithLimits(limits), githubapp.WithRateLimitClock(pace))
	_, err := SearchMergedPullRequests(ctx, pace, client, "acme", "widgets", []string{"octocat"}, windowTestStart.Add(-time.Hour), windowTestStart)
	if !errors.Is(err, context.DeadlineExceeded) || takes != 1 {
		t.Fatalf("search returned %v after %d slot attempts, want deadline after one attempt", err, takes)
	}
}

type windowTestSlot struct {
	githubapp.Limits
	clock *clocktest.Fake
	err   error
	takes *int
}

func (s windowTestSlot) InForce(ctx context.Context, scopes ...string) (limitstate.Limit, bool, error) {
	s.clock.Advance(2 * time.Second)
	return s.Limits.InForce(ctx, scopes...)
}

func (s windowTestSlot) SharedInForce(ctx context.Context, scopes ...string) (limitstate.Limit, bool, error) {
	s.clock.Advance(2 * time.Second)
	return s.Limits.SharedInForce(ctx, scopes...)
}

func (s windowTestSlot) TakeGraphQLSlot(context.Context, int64, bool) (func(), error) {
	if s.takes != nil {
		*s.takes++
	}
	s.clock.Advance(5 * time.Second)
	if s.err != nil {
		return nil, s.err
	}
	return func() {}, nil
}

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

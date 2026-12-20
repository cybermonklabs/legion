package delivery

import (
	"errors"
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
	"github.com/sjawhar/envoy/internal/testwait"
)

// A window query counts GitHub's received price, its own time and any wait for room in the App's
// shared GraphQL time, each apart: the price is retained before a priced rate-limit error returns
// to the caller, and a wait the shared time asks for is counted as the pass's wait, never as
// GitHub's time. The query takes one second on the reconcile's clock. In the second row the shared
// time holds 50 s of a query sent 10 s before, so the query waits 50 s for it to leave the window,
// on the same clock. Neither row waits for a share of the reconcile's own after the query.
func TestAWindowQueryCountsItsPriceItsTimeAndItsWaitApart(t *testing.T) {
	t.Parallel()
	const price = int64(7)
	for _, row := range []struct {
		name    string
		limited bool
		wait    time.Duration
	}{
		{name: "a priced rate-limit error", limited: true},
		{name: "a wait for room in the shared GraphQL time", wait: 50 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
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
				if row.limited {
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("X-RateLimit-Reset", fmt.Sprint(time.Now().Add(time.Minute).Unix()))
					_, _ = fmt.Fprintf(w, `{"data":{"rateLimit":{"cost":%d}},"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`, price)
					return
				}
				_, _ = fmt.Fprintf(w, `{"data":{"rateLimit":{"cost":%d}}}`, price)
			})
			if row.wait > 0 {
				if _, err := pool.Exec(ctx, `insert into github_graphql_time (scope, sent_at, took) values ($1, $2, $3)`,
					githubapp.GraphQLScope, windowTestStart.Add(-10*time.Second), ratelimit.GraphQLBudget); err != nil {
					t.Fatal(err)
				}
			}
			client := fake.newHoldingClient(githubapp.WithRateCounter(counter), githubapp.WithLimits(ratelimit.New(pool)), githubapp.WithRateLimitClock(clock))
			r := NewWindowReconcile(pool, client, &windowTestCI{}, []string{"acme/widgets"}, nil)
			r.clock = clock
			ctx, cancel := clock.WithTimeout(githubrate.WithCaller(ctx, "merge_window"), windowPassTimeout)
			defer cancel()
			var cost windowPassCost
			done := make(chan error, 1)
			go func() {
				var data any
				_, err := r.query(ctx, windowRepo{owner: "acme", name: "widgets"}, "query { rateLimit { cost } }", nil, &data, &cost)
				done <- err
			}()
			if row.wait > 0 {
				clock.AwaitArmedAt(t, "the query's wait for room in the shared GraphQL time", windowTestStart.Add(row.wait))
				clock.Advance(row.wait)
			}
			err := testwait.Receive(t, "the query to return", done)
			if cost.points != price || cost.queries != 1 || cost.github != time.Second || cost.wait != row.wait {
				t.Fatalf("points %d, queries %d, GitHub's time %s and wait %s; want %d, 1, 1s and %s", cost.points, cost.queries, cost.github, cost.wait, price, row.wait)
			}
			var limited *githubapp.RateLimitError
			if row.limited != errors.As(err, &limited) || (!row.limited && err != nil) {
				t.Fatalf("the query returned %v; want a priced rate limit %t", err, row.limited)
			}
			priced := false
			for _, line := range logtest.JSONLines(t, receipts.String()) {
				if line["kind"] == "price" && line["outcome"] == "priced" && line["amount"] == float64(price) {
					priced = true
				}
			}
			if !priced {
				t.Fatalf("no price was recorded: %s", receipts.String())
			}
		})
	}
}

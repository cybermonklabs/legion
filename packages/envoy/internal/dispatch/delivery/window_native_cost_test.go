package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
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
			client := fake.newHoldingClient(githubapp.WithRateCounter(counter), githubapp.WithLimits(limits), githubapptest.WithRateLimitClock(clock))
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
			client := fake.newHoldingClient(githubapp.WithLimits(limits), githubapptest.WithRateLimitClock(pace))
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

type windowTestSlot struct {
	githubapp.Limits
	clock *clocktest.Fake
	err   error
	takes *int
}

func (s windowTestSlot) Wait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	s.clock.Advance(2 * time.Second)
	return s.Limits.Wait(ctx, scope)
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

// The readiness census line names its two waits apart: slot_wait, the time its GraphQL queries
// waited for the installation's bulk slot, and pace_wait, the time it slept after each query to keep
// to its share of GitHub's budget. Here GitHub answers each readiness query in 2 s and no other read
// holds a slot, so the line gives no slot wait, and its wall time is its GitHub time and its pacing.
//
// On 2027-01-02 the 06:18Z readiness sweep took longer than its bound, and its census line could not
// show which of the two waits took the time. Negative control: a census line without the two fields
// fails the test, and so does one that counts the pacing as a slot wait.
func TestTheReadinessCensusLineNamesItsSlotWaitAndItsPaceApart(t *testing.T) {
	t.Parallel()
	clock := censusPacingClock{clocktest.New(windowTestStart)}
	r, fake := newReadinessTestReconcileWithClock(t, clock)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	var queries atomic.Int32
	fake.readinessQueryTime = func(string, string) {
		queries.Add(1)
		clock.Advance(2 * time.Second)
	}
	var buffer lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&buffer, nil))
	if err := r.readGitHubReadinessRepository(t.Context(), "acme/widgets"); err != nil {
		t.Fatal(err)
	}
	censuses := slices.DeleteFunc(loggedRecords(&buffer), func(record map[string]any) bool {
		return record["msg"] != "dispatch: merge window readiness census"
	})
	if len(censuses) != 1 || queries.Load() == 0 {
		t.Fatalf("the read logged %d census lines after %d readiness queries, want one line after at least one query", len(censuses), queries.Load())
	}
	census := censuses[0]
	slot, slotNamed := census["slot_wait"].(float64)
	pace, paceNamed := census["pace_wait"].(float64)
	github, _ := census["github_time"].(float64)
	wall, _ := census["wall"].(float64)
	if !slotNamed || !paceNamed {
		t.Fatalf("the census line %v names no slot_wait or no pace_wait", census)
	}
	if slot != 0 || pace <= 0 || time.Duration(wall) != time.Duration(github)+time.Duration(pace) {
		t.Fatalf("the census line gives slot wait %s, pacing %s, GitHub time %s and wall time %s; want no slot wait, some pacing, and the wall time of GitHub's time and the pacing",
			time.Duration(slot), time.Duration(pace), time.Duration(github), time.Duration(wall))
	}
}

// A paced window query counts the time it waited for its installation's GraphQL slot apart from the
// time it slept to keep to its share of GitHub's budget. Here the slot takes 5 s to come free,
// GitHub answers in 1 s, and the readiness sweep's share paces that second. Negative control:
// counting the pacing as a slot wait, or the slot wait as pacing, fails the test.
func TestAPacedWindowQueryCountsItsSlotWaitAndItsPaceApart(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	pace := newWindowPace(time.Second)
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, _ *http.Request) {
		pace.query()
		_, _ = fmt.Fprint(w, `{"data":{"rateLimit":{"cost":1}}}`)
	})
	limits := windowTestSlot{Limits: ratelimit.New(pool), clock: pace.Fake}
	client := fake.newHoldingClient(githubapp.WithLimits(limits), githubapptest.WithRateLimitClock(pace))
	r := NewWindowReconcile(pool, client, &windowTestCI{}, []string{"acme/widgets"}, nil)
	r.clock = pace
	ctx, cancel := pace.WithTimeout(ctx, windowPassTimeout)
	defer cancel()
	cost := windowPassCost{lane: githubapp.GraphQLBulk, queryShare: windowReadinessSweepShare}
	var data any
	if _, err := r.query(ctx, windowRepo{owner: "acme", name: "widgets"}, "query { rateLimit { cost } }", nil, &data, &cost); err != nil {
		t.Fatal(err)
	}
	pacing := githubapp.GraphQLWait(time.Second, windowReadinessSweepShare)
	if pacing <= 0 || cost.slotWait != 5*time.Second || cost.paceWait != pacing || cost.wait != cost.slotWait+cost.paceWait {
		t.Fatalf("slot wait %s, pacing %s and wait %s; want a slot wait of 5s, pacing of %s, and a wait of both", cost.slotWait, cost.paceWait, cost.wait, pacing)
	}
}

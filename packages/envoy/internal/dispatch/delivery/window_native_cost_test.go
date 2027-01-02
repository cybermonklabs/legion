package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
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

func TestWindowReadinessRepairReportsGitHubRequests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                   string
		status, points, failed int
	}{
		{"successful read", http.StatusOK, 1, 0},
		{"refused read", http.StatusForbidden, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			r, fake, intake := newPrimedReadinessIntake(t)
			var logs logtest.Buffer
			r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
			before := fake.requests.Load()
			if _, err := r.refreshGitHubReadiness(ctx); err != nil {
				t.Fatal(err)
			}
			if got := fake.requests.Load() - before; got != 0 {
				t.Fatalf("idle readiness pass made %d GitHub requests", got)
			}
			if logs.String() != "" {
				t.Fatalf("idle readiness pass emitted a log: %s", logs.String())
			}

			fake.mu.Lock()
			pull := readinessTestPull("MERGEABLE", "base")
			pull["reviewDecision"] = "CHANGES_REQUESTED"
			fake.direct[7] = pull
			if tc.status == http.StatusForbidden {
				fake.reply = func(w http.ResponseWriter, path, _ string) bool {
					if path != "/graphql" {
						return false
					}
					w.WriteHeader(http.StatusForbidden)
					mustEncode(t, w, map[string]string{"message": "Resource not accessible by integration"})
					return true
				}
			}
			fake.mu.Unlock()
			event := windowBodyEnvelope(t, "readiness-cost", "pr.7.review", "pull_request_review",
				windowReviewBody(7, 701, "bob", "changes_requested", "head-7", "head-7", "2026-09-03T12:03:00Z"))
			if _, err := intake.route(ctx, nil, event); err != nil {
				t.Fatal(err)
			}
			before = fake.requests.Load()
			_, err := r.refreshGitHubReadiness(ctx)
			if (err != nil) != (tc.failed > 0) {
				t.Fatalf("readiness repair returned %v, want %d failures", err, tc.failed)
			}
			if got := fake.requests.Load() - before; got != 2 {
				t.Fatalf("readiness repair made %d GitHub requests, want 2: the trunk's rules and the batch", got)
			}
			if tc.status == http.StatusOK {
				if got := readGitHubReadinessTest(t, r)["review"]; got != "CHANGES_REQUESTED" {
					t.Fatalf("repair did not apply the changed review: %v", got)
				}
			}

			var receipts []map[string]any
			for _, line := range logtest.JSONLines(t, logs.String()) {
				if line["msg"] == "dispatch: merge window readiness repair requests" {
					receipts = append(receipts, line)
				}
			}
			if len(receipts) != 1 {
				t.Fatalf("want one readiness completion log, got %d: %s", len(receipts), logs.String())
			}
			receipt := receipts[0]
			if receipt["queries"] != float64(1) || receipt["points"] != float64(tc.points) || receipt["failed"] != float64(tc.failed) {
				t.Fatalf("want one query with %d points and %d failures, got %v", tc.points, tc.failed, receipt)
			}
			requests, ok := receipt["requests"].([]any)
			if !ok || len(requests) != 2 {
				t.Fatalf("want two request receipts, the rules read's and the batch's, got %v", receipt)
			}
			rules, ok := requests[0].(map[string]any)
			if !ok || rules["endpoint"] != "GET /repos/{owner}/{repo}/rules/branches/{branch}" || rules["repository"] != "acme/widgets" ||
				rules["answer"] != float64(http.StatusOK) || rules["count"] != float64(1) {
				t.Fatalf("want the rules read's receipt first, got %v", requests)
			}
			request, ok := requests[1].(map[string]any)
			if !ok || request["endpoint"] != "POST /graphql" || request["repository"] != "acme/widgets" ||
				request["answer"] != float64(tc.status) || request["count"] != float64(1) ||
				request["installation"] != strconv.FormatInt(fake.app.installID, 10) {
				t.Fatalf("want one installation GraphQL receipt with status %d, got %v", tc.status, requests)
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

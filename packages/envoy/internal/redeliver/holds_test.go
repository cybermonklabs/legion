package redeliver_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/redeliver"
)

func TestSweepReportsOnlyTheHoldItWrites(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		arrange func(*harness)
		cause   githubrate.Cause
		strikes int
	}{
		{
			name: "budget floor",
			arrange: func(h *harness) {
				now := h.clock.Now()
				h.failClosedEvenly(600, "guid-closed", now.Add(-4*time.Minute), now.Add(-time.Second))
				h.webhook.SetRateBudget(5)
			},
			cause: githubrate.CauseBudgetFloor,
		},
		{
			name: "listing refused",
			arrange: func(h *harness) {
				h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"60"}})
			},
			cause:   githubrate.CauseOwnBackoff,
			strikes: 1,
		},
		{
			name: "redelivery refused",
			arrange: func(h *harness) {
				h.fail("guid-limited", http.StatusServiceUnavailable, time.Minute)
				h.webhook.Limit(http.MethodPost, http.StatusTooManyRequests, http.Header{"Retry-After": {"60"}})
			},
			cause:   githubrate.CauseOwnBackoff,
			strikes: 1,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const appID, app = 4242, "4242"
			h := newHarnessWithoutClient(t)
			holds := githubrate.NewAccumulator()
			counter := githubrate.NewCounter()
			counter.SetAccumulator(holds, false)
			client, err := githubapp.New(&auth.AppConfig{ID: appID, ClientID: clientID, PEM: h.pemText}, h.webhook.URL(),
				githubapp.WithRateCounter(counter), githubapptest.WithRateLimitClock(clocktest.WithNow(clock.Real(), h.clock.Now)))
			if err != nil {
				t.Fatal(err)
			}
			h.client = client
			row.arrange(h)
			s := h.sweeper()
			reported := 0
			publish := client.ReportCallerHold(redeliver.Caller)
			s.ReportHold = func(limit limitstate.Limit, struck int) {
				reported++
				publish(limit, struck)
			}

			report := runSweep(t, s)
			if report.Complete || (row.cause == githubrate.CauseBudgetFloor && !report.BudgetStop) ||
				(row.cause == githubrate.CauseOwnBackoff && report.RateLimitedUntil.IsZero()) {
				t.Fatalf("sweep did not stop for %s: %+v\n%s", row.cause, report, h.logs)
			}
			kept := h.hold()
			if kept.Strikes != row.strikes || !kept.Until.After(h.clock.Now()) {
				t.Fatalf("bucket holds %+v, want %d strikes and a future deadline", kept, row.strikes)
			}
			key := githubrate.AppKey(app)
			_, got := holds.Take(key)
			want := limitstate.HoldOf(limitstate.Limit{
				Scope: "hold", StartedAt: h.clock.Now(), Until: kept.Until, Cause: row.cause,
			}, limitstate.Held{Key: key, Kind: githubrate.ScopeApp, ID: app, Stops: githubrate.StopsCaller, StopsName: redeliver.Caller}, row.strikes)
			if reported != 1 || len(got) != 1 || got[0] != want {
				t.Fatalf("reported holds %d times: %+v, want %+v once", reported, got, want)
			}
			listings := h.webhook.Listings()
			if next := runSweep(t, s); !next.RateLimitedUntil.Equal(kept.Until) || h.webhook.Listings() != listings {
				t.Fatalf("sweep during committed hold: %+v, listings before %d and after %d", next, listings, h.webhook.Listings())
			}
			if _, got := holds.Take(key); reported != 1 || len(got) != 0 {
				t.Fatalf("reported a hold again without writing it: %d reports, new holds %+v", reported, got)
			}
		})
	}
}

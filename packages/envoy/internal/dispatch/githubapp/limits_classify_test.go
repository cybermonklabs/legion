package githubapp

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// Each of GitHub's limit answers is read as GitHub's documentation describes it and waited as
// GitHub asks, at most the hour every reader of a server's wait in this module keeps
// (internal/serverwait): the two-hour Retry-After waits an hour. A 403 that names no limit is a
// refusal of that request, so the abuse-detection wording with requests still remaining and no
// Retry-After, and the plain refusal, are no limit and hold no scope.
func TestEachGitHubLimitAnswerIsClassifiedAndWaitedAsGitHubAsks(t *testing.T) {
	for _, row := range []struct {
		name    string
		wait    time.Duration
		refusal string
	}{
		{name: "primary-403", wait: 90 * time.Second},
		{name: "primary-429", wait: 90 * time.Second},
		{name: "secondary-60", wait: time.Minute},
		{name: "secondary-7200", wait: time.Hour},
		{name: "secondary-http-date", wait: 2 * time.Minute},
		{name: "abuse-403", refusal: "abuse detection mechanism"},
		{name: "plain-403", refusal: "Resource not accessible by integration"},
	} {
		t.Run(row.name, func(t *testing.T) {
			status, header, body := githubtest.ReadHTTPFixture(t, "rate-limit-"+row.name+".txt")
			now, err := http.ParseTime(header.Get("Date"))
			if err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int32
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/app/hook/deliveries/7/attempts" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				for key, values := range header {
					w.Header()[key] = values
				}
				w.WriteHeader(status)
				_, _ = w.Write(body)
			}})
			database := storetest.Open(t)
			_, pem := githubtest.Key(t)
			client, err := New(&auth.AppConfig{ClientID: "Iv1.limits", PEM: pem}, base,
				WithLimits(ratelimit.New(database.Pool)), WithRateLimitClock(clocktest.New(now)))
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			err = client.Redeliver(ctx, 7)
			limited, ok := AsRateLimit(err)
			if row.wait == 0 {
				if ok || err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("%s: got %v, want the refusal and no rate limit", row.name, err)
				}
				var rows int
				if err := database.Pool.QueryRow(ctx, `select count(*) from github_rate_limits`).Scan(&rows); err != nil || rows != 0 {
					t.Fatalf("%s left %d rows in github_rate_limits, error = %v; want none", row.name, rows, err)
				}
				return
			}
			if !ok || limited.Held || limited.Status != status || limited.Wait != row.wait {
				t.Fatalf("first redelivery: got %v, want GitHub's %d rate limit with a wait of %s", err, status, row.wait)
			}
			if wait := ratelimittest.RecordedWait(t, database, AppScope); wait != row.wait {
				t.Fatalf("github_rate_limits recorded %s, want %s", wait, row.wait)
			}
			ratelimittest.HoldLimits(t, database, stagedAhead, AppScope)
			requireHeld(t, client.Redeliver(ctx, 7), "second redelivery")
			if got := requests.Load(); got != 1 {
				t.Fatalf("GitHub received %d requests under the hold, want only the first", got)
			}
		})
	}
}

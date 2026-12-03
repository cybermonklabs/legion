package githubapp

import (
	"bufio"
	"bytes"
	"context"
	"io"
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

func TestEachGitHubLimitAnswerIsClassifiedAndWaitedAsGitHubAsks(t *testing.T) {
	for _, row := range []struct {
		name string
		wait time.Duration
	}{
		{"primary-403", 90 * time.Second},
		{"primary-429", 90 * time.Second},
		{"secondary-60", time.Minute},
		{"secondary-7200", 2 * time.Hour},
		{"secondary-http-date", 2 * time.Minute},
		{"abuse-403", time.Minute},
		{"plain-403", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, wire, _ := bytes.Cut(githubtest.ReadFixture(t, "rate-limit-"+row.name+".txt"), []byte("\n"))
			answer, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(wire)), nil)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(answer.Body)
			_ = answer.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			now, err := http.ParseTime(answer.Header.Get("Date"))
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
				for key, values := range answer.Header {
					w.Header()[key] = values
				}
				w.WriteHeader(answer.StatusCode)
				_, _ = w.Write(body)
			}})
			database := storetest.Open(t)
			_, pem := testKeyPEM(t)
			client, err := New(&auth.AppConfig{ClientID: "Iv1.limits", PEM: pem}, base,
				WithLimits(ratelimit.New(database.Pool)), WithRateLimitClock(clocktest.New(now)))
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			err = client.Redeliver(ctx, 7)
			limited, ok := AsRateLimit(err)
			if row.wait == 0 {
				if ok || err == nil || !strings.Contains(err.Error(), "Resource not accessible by integration") {
					t.Fatalf("plain 403: got %v, want the refusal and no rate limit", err)
				}
				var rows int
				if err := database.Pool.QueryRow(ctx, `select count(*) from github_rate_limits`).Scan(&rows); err != nil || rows != 0 {
					t.Fatalf("plain 403 left %d rows in github_rate_limits, error = %v; want none", rows, err)
				}
				return
			}
			if !ok || limited.Held || limited.Status != answer.StatusCode || limited.Wait != row.wait {
				t.Fatalf("first redelivery: got %v, want GitHub's %d rate limit with a wait of %s", err, answer.StatusCode, row.wait)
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

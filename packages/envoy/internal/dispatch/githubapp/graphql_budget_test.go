package githubapp

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestGraphQLBudgetAtTheClientBoundary(t *testing.T) {
	for _, row := range []struct {
		name                     string
		hold, user, fail, cancel bool
		wantsTakes, wantsSends   int
	}{
		{name: "a new hold ends the budget wait before the send", hold: true, wantsTakes: 1},
		{name: "a user query does not take installation budget", user: true, wantsSends: 1},
		{name: "a failed take does not stop the send", fail: true, wantsTakes: 1, wantsSends: 1},
		{name: "cancellation releases the waiting place", cancel: true, wantsTakes: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ledger := &boundaryGraphQLLedger{fail: row.fail}
			if row.hold || row.cancel {
				ledger.waits = 1
			}
			ledger.held = "unused"
			clock := boundaryGraphQLClock{clocktest.New(time.Unix(0, 0)), func() {
				if row.hold {
					ledger.held = GraphQLScope
				}
				if row.cancel {
					cancel()
				}
			}}
			var sends atomic.Int64
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/graphql" {
					githubtest.Unexpected(t, w, r)
					return
				}
				sends.Add(1)
				_, _ = io.WriteString(w, `{"data":{"repository":{"databaseId":1,"visibility":"PUBLIC"},"rateLimit":{"cost":1}}}`)
			}})
			_, pem := githubtest.Key(t)
			client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pem}, base, WithLimits(ledger), WithRateLimitClock(clock))
			if err != nil {
				t.Fatal(err)
			}
			if row.user {
				_, err = client.RepositoryAuthority(ctx, UserCredential("user-token", 7), "acme", "widgets")
			} else {
				_, _, _, err = client.GraphQL(ctx, "installation-token", "query { rateLimit { cost } }", nil)
			}
			switch {
			case row.hold:
				if limit, ok := AsRateLimit(err); !ok || !limit.Held || limit.Scope != GraphQLScope {
					t.Errorf("GraphQL returned %v, want a held App GraphQL limit", err)
				}
			case row.cancel:
				if !errors.Is(err, context.Canceled) || ledger.canceled != 1 || ledger.cancelErr != nil {
					t.Errorf("GraphQL returned %v, canceled place %d with context error %v; want cancellation and place 1 released on a live context", err, ledger.canceled, ledger.cancelErr)
				}
			case err != nil:
				t.Errorf("GraphQL returned %v, want an answer", err)
			}
			if ledger.takes != row.wantsTakes || int(sends.Load()) != row.wantsSends {
				t.Errorf("%d budget takes and %d HTTP requests; want %d and %d", ledger.takes, sends.Load(), row.wantsTakes, row.wantsSends)
			}
		})
	}
}

type boundaryGraphQLClock struct {
	*clocktest.Fake
	wake func()
}

func (c boundaryGraphQLClock) Sleep(ctx context.Context, d time.Duration) error {
	c.Advance(d)
	c.wake()
	return ctx.Err()
}

type boundaryGraphQLLedger struct {
	holdingLimits
	fail      bool
	waits     int
	takes     int
	canceled  int64
	cancelErr error
}

func (l *boundaryGraphQLLedger) TakeGraphQLTime(context.Context, string, time.Time, int64) (int64, time.Duration, error) {
	l.takes++
	if l.fail {
		return 0, 0, errors.New("ledger unreachable")
	}
	if l.takes <= l.waits {
		return 1, time.Second, nil
	}
	return 1, 0, nil
}

func (*boundaryGraphQLLedger) SettleGraphQLTime(context.Context, int64, time.Duration) error {
	return nil
}

func (l *boundaryGraphQLLedger) CancelGraphQLWait(ctx context.Context, id int64) error {
	l.canceled, l.cancelErr = id, ctx.Err()
	return l.cancelErr
}

func TestGraphQLBudgetLogsElapsedWaitOncePerRefusedQuery(t *testing.T) {
	for _, row := range []struct {
		name       string
		waitCount  int
		slept      time.Duration
		wantWait   time.Duration
		cancelWait bool
	}{
		{name: "immediate admission"},
		{name: "two refused takes", waitCount: 2, slept: 2 * time.Second, wantWait: 4 * time.Second},
		{name: "canceled in a refused take", waitCount: 1, slept: 100 * time.Millisecond, wantWait: 100 * time.Millisecond, cancelWait: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var logs logtest.Buffer
			logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
			ctx, cancel := context.WithCancel(githubrate.WithCaller(t.Context(), "merge_window"))
			defer cancel()
			clock := measuredGraphQLSleep{Fake: clocktest.New(time.Unix(0, 0)), slept: row.slept}
			if row.cancelWait {
				clock.cancel = cancel
			}
			ledger := &boundaryGraphQLLedger{waits: row.waitCount}
			ledger.held = "unused"
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/graphql" {
					githubtest.Unexpected(t, w, r)
					return
				}
				_, _ = io.WriteString(w, `{"data":{"rateLimit":{"cost":1}}}`)
			}})
			_, pem := githubtest.Key(t)
			client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pem}, base, WithLimits(ledger), WithRateLimitClock(clock))
			if err != nil {
				t.Fatal(err)
			}
			_, status, _, err := client.GraphQL(ctx, "installation-token", "query { rateLimit { cost } }", nil)
			if row.cancelWait && (status != 0 || !errors.Is(err, context.Canceled)) || !row.cancelWait && (status != http.StatusOK || err != nil) {
				t.Fatalf("GraphQL returned status %d and %v, want cancellation=%t", status, err, row.cancelWait)
			}
			var waits []map[string]any
			for _, line := range logtest.JSONLines(t, logs.String()) {
				if line["msg"] == "dispatch githubapp: GraphQL budget wait" {
					waits = append(waits, line)
				}
			}
			if row.waitCount == 0 {
				if len(waits) != 0 {
					t.Fatalf("a query that did not wait logged %v", waits)
				}
				return
			}
			if len(waits) != 1 || waits[0]["wait"] != float64(row.wantWait) || waits[0]["canceled"] != row.cancelWait || waits[0]["caller"] != "merge_window" {
				t.Fatalf("budget wait logs %v; want one wait of %s for merge_window, canceled=%t", waits, row.wantWait, row.cancelWait)
			}
		})
	}
}

type measuredGraphQLSleep struct {
	*clocktest.Fake
	slept  time.Duration
	cancel context.CancelFunc
}

func (c measuredGraphQLSleep) Sleep(ctx context.Context, _ time.Duration) error {
	c.Advance(c.slept)
	if c.cancel != nil {
		c.cancel()
	}
	return ctx.Err()
}

//go:build testhooks

package embed

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed/embedtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/retry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"golang.org/x/time/rate"
)

type countingEmbedder struct {
	errs  []error
	calls []time.Time
}

func (c *countingEmbedder) Identity() string { return "counting" }
func (c *countingEmbedder) Limits() Limits {
	return Limits{MaxBatchTexts: 3, BackgroundTokensPerMinute: 7}
}

func (c *countingEmbedder) Embed(_ context.Context, texts []string, _ InputType) ([][]float32, error) {
	c.calls = append(c.calls, time.Now())
	var err error
	if i := len(c.calls) - 1; i < len(c.errs) {
		err = c.errs[i]
	}
	if err != nil {
		return nil, err
	}
	return make([][]float32, len(texts)), nil
}

func (r *RateLimitedEmbedder) setInterval(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.interval = d
	r.limiter.SetLimitAt(r.clock.Now(), rate.Every(d))
}

var paceStart = time.Date(2026, time.November, 5, 3, 0, 0, 0, time.UTC)

func embedOnGoroutine(ctx context.Context, limiter *RateLimitedEmbedder) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := limiter.Embed(ctx, []string{"x"}, InputDocument)
		done <- err
	}()
	return done
}

func TestRateLimitedEmbedderPacesSuccessiveCallsAtLeastTheFloorApart(t *testing.T) {
	inner := &countingEmbedder{}
	fake := clocktest.New(paceStart)
	limiter := NewRateLimitedEmbedder(inner, fake)

	ctx := context.Background()
	if _, err := limiter.Embed(ctx, []string{"x"}, InputDocument); err != nil {
		t.Fatalf("first Embed: %v", err)
	}
	for call := 2; call <= 3; call++ {
		done := embedOnGoroutine(ctx, limiter)
		armed := fake.AwaitArmed(t, fmt.Sprintf("call %d's pace", call), 1)
		if gap := armed[0].Sub(fake.Now()); gap != rateLimitFloor {
			t.Fatalf("call %d waits %v after the call before it, want the interval %v", call, gap, rateLimitFloor)
		}
		if len(inner.calls) != call-1 {
			t.Fatalf("%d calls went out while call %d waited out its pace, want %d", len(inner.calls), call, call-1)
		}
		fake.Set(armed[0])
		if err := testwait.Receive(t, fmt.Sprintf("call %d to return once the clock reached its wait's end", call), done); err != nil {
			t.Fatalf("call %d: Embed: %v", call, err)
		}
	}
	if len(inner.calls) != 3 {
		t.Fatalf("calls = %d, want 3", len(inner.calls))
	}
}

func TestAThrottleDoublesTheNextReservationsWaitOnTheSameClock(t *testing.T) {
	t.Parallel()
	throttle := embedtest.FakeThrottleError{Code: "ThrottlingException"}
	inner := &countingEmbedder{errs: []error{throttle}}
	fake := clocktest.New(paceStart)
	limiter := NewRateLimitedEmbedder(inner, fake)

	if _, err := limiter.Embed(context.Background(), []string{"x"}, InputDocument); !errors.Is(err, throttle) {
		t.Fatalf("first Embed error = %v, want the throttle error passed through unchanged", err)
	}
	doubled := 2 * rateLimitFloor
	next := embedOnGoroutine(context.Background(), limiter)
	armed := fake.AwaitArmed(t, "the next call's pace after the throttle", 1)
	if gap := armed[0].Sub(fake.Now()); gap != doubled {
		t.Fatalf("the call after the throttle waits %v on the embedder's clock, want the doubled interval %v", gap, doubled)
	}
	fake.Set(armed[0].Add(-time.Nanosecond))
	if got := fake.Armed(); !slices.Equal(got, armed) || len(inner.calls) != 1 {
		t.Fatalf("with the clock a nanosecond short of the wait's end: armed %v and %d calls made, want the wait still armed at %v and one call",
			got, len(inner.calls), armed[0])
	}
	fake.Set(armed[0])
	if err := testwait.Receive(t, "the call after the throttle to go out once the clock reached its wait's end", next); err != nil {
		t.Fatalf("the call after the throttle: Embed: %v", err)
	}
	if len(inner.calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(inner.calls))
	}
}

func TestRateLimitedEmbedderRecoversGraduallyAfterSuccess(t *testing.T) {
	inner := &countingEmbedder{}
	limiter := NewRateLimitedEmbedder(inner, clock.Real())
	start := rateLimitFloor + time.Second
	limiter.setInterval(start)

	ctx := context.Background()
	if _, err := limiter.Embed(ctx, []string{"x"}, InputDocument); err != nil {
		t.Fatalf("Embed: %v", err)
	}
	got := limiter.Interval()
	if gained := 1/got.Seconds() - 1/start.Seconds(); got >= start || got <= rateLimitFloor || math.Abs(gained-rateLimitRecoveryStep) > 1e-6 {
		t.Errorf("Interval() after one success = %v from %v (the rate up %.6f a second), want it shorter, above the floor, the rate up %.6f", got, start, gained, rateLimitRecoveryStep)
	}
}

func TestRateLimitedEmbedderRecoversFromTheCeilingWithinBoundedCalls(t *testing.T) {
	const (
		maxCalls = 32
		maxWaits = 400 * time.Second
	)
	limiter := NewRateLimitedEmbedder(&countingEmbedder{}, clock.Real())
	throttle := embedtest.FakeThrottleError{Code: "ThrottlingException"}
	for i := range 9 {
		if got := limiter.Interval(); got == retry.MaxDelay {
			t.Fatalf("Interval() = the ceiling after %d throttles, want it after 9", i)
		}
		limiter.adjust(throttle)
	}
	if got := limiter.Interval(); got != retry.MaxDelay {
		t.Fatalf("Interval() after 9 throttles = %v, want the ceiling %v", got, retry.MaxDelay)
	}
	var waited time.Duration
	calls := 0
	for limiter.Interval() != rateLimitFloor {
		if calls == maxCalls {
			t.Fatalf("Interval() = %v after %d untroubled calls that waited %v, want the floor %v", limiter.Interval(), calls, waited, rateLimitFloor)
		}
		waited += limiter.Interval()
		limiter.adjust(nil)
		calls++
	}
	if waited > maxWaits {
		t.Errorf("the %d untroubled calls back to the floor waited %v, want at most %v", calls, waited, maxWaits)
	}
}

func TestRateLimitedEmbedderStaysAtTheCeilingUnderASustainedThrottle(t *testing.T) {
	limiter := NewRateLimitedEmbedder(&countingEmbedder{}, clock.Real())
	throttle := embedtest.FakeThrottleError{Code: "ThrottlingException"}
	for i := range 100 {
		limiter.adjust(throttle)
		if got := limiter.Interval(); i >= 8 && got != retry.MaxDelay {
			t.Fatalf("Interval() after %d throttles = %v, want the ceiling %v", i+1, got, retry.MaxDelay)
		}
	}
}

func TestRateLimitedEmbedderReadsAzuresThrottleOutageAndAnswer(t *testing.T) {
	const start = 2 * time.Second
	for _, tc := range []struct {
		status int
		want   func(time.Duration) bool
		says   string
	}{
		{http.StatusTooManyRequests, func(d time.Duration) bool { return d == 2*start }, "doubled"},
		{http.StatusServiceUnavailable, func(d time.Duration) bool { return d == 2*start }, "doubled"},
		{http.StatusRequestTimeout, func(d time.Duration) bool { return d == start }, "unchanged"},
		{http.StatusInternalServerError, func(d time.Duration) bool { return d == start }, "unchanged"},
		{http.StatusBadGateway, func(d time.Duration) bool { return d == start }, "unchanged"},
		{http.StatusGatewayTimeout, func(d time.Duration) bool { return d == start }, "unchanged"},
		{http.StatusBadRequest, func(d time.Duration) bool { return d < start }, "shorter"},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"error":{"code":"Simulated","message":"simulated"}}`))
			}))
			defer server.Close()
			limiter := NewRateLimitedEmbedder(testAzureClient(t, server, AzureConfig{}), clock.Real())
			limiter.setInterval(start)
			if _, err := limiter.Embed(context.Background(), []string{"x"}, InputDocument); err == nil {
				t.Fatal("Embed: want Azure's error, got nil")
			}
			if got := limiter.Interval(); !tc.want(got) {
				t.Errorf("Interval() after Azure's %d = %v from %v, want it %s", tc.status, got, start, tc.says)
			}
		})
	}
}

func TestRateLimitedEmbedderLeavesThePaceAfterACallThatRanOutOfTime(t *testing.T) {
	const start = 2 * time.Second
	server := hangingServer(t)
	server.Client().Timeout = 100 * time.Millisecond
	limiter := NewRateLimitedEmbedder(testAzureClient(t, server, AzureConfig{}), clock.Real())
	limiter.setInterval(start)
	if _, err := limiter.Embed(context.Background(), []string{"x"}, InputDocument); err == nil {
		t.Fatal("Embed: want the call's timeout, got nil")
	}
	if got := limiter.Interval(); got != start {
		t.Errorf("Interval() after a call that ran out of time = %v from %v, want it unchanged", got, start)
	}
}

func TestRateLimitedEmbedderBackOffHalvesTheRate(t *testing.T) {
	want := []time.Duration{
		750 * time.Millisecond, 1500 * time.Millisecond, 3 * time.Second, 6 * time.Second, 12 * time.Second, 24 * time.Second,
		48 * time.Second, 96 * time.Second, 192 * time.Second, 5 * time.Minute, 5 * time.Minute,
	}
	limiter := NewRateLimitedEmbedder(&countingEmbedder{}, clock.Real())
	var got []time.Duration
	for range want {
		got = append(got, limiter.Interval())
		limiter.BackOff()
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Interval() before each of %d BackOffs = %v, want %v", len(want), got, want)
	}
}

func TestRateLimitedEmbedderNeverRecoversBelowTheFloor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := &countingEmbedder{}
		limiter := NewRateLimitedEmbedder(inner, clock.Real())

		ctx := context.Background()
		for range 5 {
			if _, err := limiter.Embed(ctx, []string{"x"}, InputDocument); err != nil {
				t.Fatalf("Embed: %v", err)
			}
		}
		if got := limiter.Interval(); got != rateLimitFloor {
			t.Errorf("Interval() after 5 successes starting at the floor = %v, want %v (floored)", got, rateLimitFloor)
		}
	})
}

func TestRateLimitedEmbedderStopsWaitingWhenContextEnds(t *testing.T) {
	inner := &countingEmbedder{}
	fake := clocktest.New(paceStart)
	limiter := NewRateLimitedEmbedder(inner, fake)
	if _, err := limiter.Embed(context.Background(), []string{"x"}, InputDocument); err != nil {
		t.Fatalf("first Embed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cancelled := embedOnGoroutine(ctx, limiter)
	armed := fake.AwaitArmed(t, "the pace of the call whose context ends", 1)
	if gap := armed[0].Sub(fake.Now()); gap != rateLimitFloor {
		t.Fatalf("the call waits %v, want the interval %v", gap, rateLimitFloor)
	}
	cancel()
	if err := testwait.Receive(t, "the call to return once its context ended during its pace", cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("Embed error = %v, want context.Canceled", err)
	}
	if len(inner.calls) != 1 {
		t.Error("the inner Embedder was called despite the context ending during pacing")
	}

	next := embedOnGoroutine(context.Background(), limiter)
	armed = fake.AwaitArmed(t, "the pace of the call after the cancelled one", 1)
	if gap := armed[0].Sub(fake.Now()); gap != rateLimitFloor {
		t.Fatalf("the call after the cancelled one waits %v, want the interval %v: the cancelled call gives its reservation back", gap, rateLimitFloor)
	}
	fake.Set(armed[0])
	if err := testwait.Receive(t, "the call after the cancelled one to go out once the clock reached its wait's end", next); err != nil {
		t.Fatalf("the call after the cancelled one: Embed: %v", err)
	}
	if len(inner.calls) != 2 {
		t.Fatalf("calls = %d, want 2: the first and the one after the cancelled one", len(inner.calls))
	}
}

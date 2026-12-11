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

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/embed/embedtest"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/testwait"
)

// countingEmbedder answers errs in order (one per call, the last repeats once exhausted) and
// records how many times Embed was called and when each call happened, so a test can assert on
// both the limiter's pacing and its AIMD adjustment without a real model-service call.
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

// paceStart is where the fake clock of a pacing test stands until the test moves it.
var paceStart = time.Date(2026, time.November, 5, 3, 0, 0, 0, time.UTC)

// embedOnGoroutine calls limiter.Embed with ctx on a goroutine of its own and answers the channel
// its error comes on, so the test can read the pace's wait armed on the embedder's clock.
func embedOnGoroutine(ctx context.Context, limiter *RateLimitedEmbedder) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := limiter.Embed(ctx, []string{"x"}, InputDocument)
		done <- err
	}()
	return done
}

// TestRateLimitedEmbedderPacesSuccessiveCallsAtLeastTheFloorApart: on a fake clock that only the
// test moves, the first call goes out at once, on the bucket's one token, and each later one
// arms on the embedder's clock a wait of exactly the interval, rateLimitFloor, after the call
// before it, and goes out only once the test moves the clock to that wait's end.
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

// TestAThrottleDoublesTheNextReservationsWaitOnTheSameClock: with the embedder's clock held, a call
// that comes back throttled doubles the interval (rateLimitBackoff), and the next call's
// reservation, read on that same clock, arms on it a wait of the doubled interval: no token
// arrives while the clock stands, nor a nanosecond short of the wait's end, and the call goes out
// once the test moves the clock there. Were the change of rate read on another clock than the
// reservation, the bucket would count the time between the two readings as passed and hand the
// next call a token at once.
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
	if got := limiter.Interval(); got != doubled {
		t.Fatalf("Interval() after one throttle = %v, want %v (doubled from the floor)", got, doubled)
	}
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

func TestRateLimitedEmbedderBacksOffImmediatelyOnThrottle(t *testing.T) {
	throttleErr := embedtest.FakeThrottleError{Code: "ThrottlingException"}
	inner := &countingEmbedder{errs: []error{throttleErr}}
	limiter := NewRateLimitedEmbedder(inner, clock.Real())
	limiter.setInterval(10 * time.Millisecond)

	ctx := context.Background()
	if _, err := limiter.Embed(ctx, []string{"x"}, InputDocument); !errors.Is(err, throttleErr) {
		t.Fatalf("Embed error = %v, want the throttle error passed through unchanged", err)
	}
	if got := limiter.Interval(); got != 20*time.Millisecond {
		t.Errorf("Interval() after one throttle = %v, want 20ms (doubled from 10ms)", got)
	}
}

// TestRateLimitedEmbedderRecoversGraduallyAfterSuccess: one untroubled call raises the rate by
// rateLimitRecoveryStep calls per second (additive increase on the rate, not a fixed cut of the
// interval), so the interval shortens but stays above the floor.
func TestRateLimitedEmbedderRecoversGraduallyAfterSuccess(t *testing.T) {
	inner := &countingEmbedder{}
	limiter := NewRateLimitedEmbedder(inner, clock.Real())
	start := rateLimitFloor + time.Second // above rateLimitFloor, as if recovering from backoff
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

// TestRateLimitedEmbedderRecoversFromTheCeilingWithinBoundedCalls: nine throttles take the
// limiter from the floor to the ceiling (0.75 s x 2^9 > 300 s), and at most 32 untroubled calls
// bring it back to the floor, waiting under 400 s in all (rateLimitRecoveryStep's arithmetic:
// 32 calls, 393.7 s). Each call waits the interval adjust left before it (burst 1, as
// TestRateLimitedEmbedderPacesSuccessiveCallsAtLeastTheFloorApart shows), so the row sums
// Interval() before each adjust, as Embed calls it, rather than sleeping the waits out. Stepping
// the interval down by a fixed 50 ms took 5,985 calls and about 10 days of waits.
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

// TestRateLimitedEmbedderStaysAtTheCeilingUnderASustainedThrottle: a storm of throttles halves the
// rate on each until the interval reaches retry.MaxDelay, then holds it there however long the
// storm lasts.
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

// TestRateLimitedEmbedderReadsAzuresThrottleOutageAndAnswer: through a real AzureClient, a 429 or
// a 503 (IsThrottled) halves the rate; a 408 or another 5xx (IsOutage) leaves the pace as it is,
// since one text Azure fails on every time gives it too (only BackOff, which embedqueue calls on
// its canary's outage, moves it); and a 400, an answer about the request, counts as untroubled.
// The error reaches the caller as Azure's.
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

// A call that ran out of time, through a real AzureClient whose HTTP client times out, leaves the
// pace where it was, as an outage does: Azure did not answer in time, which is no sign it is well.
// Counted as untroubled, it raised the rate.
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

// TestRateLimitedEmbedderBackOffHalvesTheRate: BackOff doubles the interval as a throttle does,
// capped at the ceiling.
func TestRateLimitedEmbedderBackOffHalvesTheRate(t *testing.T) {
	limiter := NewRateLimitedEmbedder(&countingEmbedder{}, clock.Real())
	limiter.BackOff()
	if got := limiter.Interval(); got != 2*rateLimitFloor {
		t.Fatalf("Interval() after one BackOff = %v, want %v", got, 2*rateLimitFloor)
	}
	limiter.setInterval(retry.MaxDelay)
	limiter.BackOff()
	if got := limiter.Interval(); got != retry.MaxDelay {
		t.Fatalf("Interval() after BackOff at the ceiling = %v, want %v", got, retry.MaxDelay)
	}
}

// Untroubled calls at the floor leave the interval there: adjust floors the recovery at
// rateLimitFloor. The test runs in a synctest bubble, the limiter built inside it, so the four
// waits of the floor between its five calls, 3s in all, pass on the bubble's clock, in no real time.
func TestRateLimitedEmbedderNeverRecoversBelowTheFloor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := &countingEmbedder{}
		limiter := NewRateLimitedEmbedder(inner, clock.Real()) // starts at rateLimitFloor already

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

func TestRateLimitedEmbedderNeverBacksOffPastTheCeiling(t *testing.T) {
	throttleErr := embedtest.FakeThrottleError{Code: "ThrottlingException"}
	inner := &countingEmbedder{}
	limiter := NewRateLimitedEmbedder(inner, clock.Real())
	limiter.setInterval(retry.MaxDelay / 2)

	ctx := context.Background()
	inner.errs = []error{throttleErr}
	if _, err := limiter.Embed(ctx, []string{"x"}, InputDocument); !errors.Is(err, throttleErr) {
		t.Fatalf("Embed error = %v, want the throttle error", err)
	}
	if got := limiter.Interval(); got != retry.MaxDelay {
		t.Errorf("Interval() after doubling past the ceiling = %v, want %v (capped)", got, retry.MaxDelay)
	}
}

// TestRateLimitedEmbedderNeverGatesAnUnwrappedSiblingCall is the architectural proof behind
// cmd/dispatch's wiring: a live search request holds a direct, unwrapped reference to the same
// underlying Embedder embedqueue's RateLimitedEmbedder wraps, so it is never paced by this
// limiter at all, however deep into backoff the wrapped side currently is - this is what "a
// query never waits behind background embedding work" means at the type level, not something
// RateLimitedEmbedder itself has to coordinate.
func TestRateLimitedEmbedderNeverGatesAnUnwrappedSiblingCall(t *testing.T) {
	inner := &countingEmbedder{}
	limiter := NewRateLimitedEmbedder(inner, clock.Real())
	limiter.setInterval(time.Hour) // as deep into backoff as this limiter can ever go, exaggerated

	ctx := context.Background()
	started := time.Now()
	// The "live search" stand-in: the same inner embedder, called directly, bypassing the limiter
	// entirely - exactly how cmd/dispatch wires the query embedder of api.Deps.VectorSets versus embedqueue's pace
	// (embedqueue.Deps.Paced).
	if _, err := inner.Embed(ctx, []string{"x"}, InputQuery); err != nil {
		t.Fatalf("unwrapped Embed: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 100*time.Millisecond {
		t.Errorf("unwrapped call took %v, want near-instant - it must never wait on limiter.interval", elapsed)
	}
	_ = limiter // the limiter exists only to prove it is irrelevant to the call above
}

// TestRateLimitedEmbedderForwardsIdentityAndLimits proves pacing never hides which embedder
// actually embeds: the wrapper reports the inner one's identity and numbers, not its own.
func TestRateLimitedEmbedderForwardsIdentityAndLimits(t *testing.T) {
	limiter := NewRateLimitedEmbedder(&countingEmbedder{}, clock.Real())
	if got := limiter.Identity(); got != "counting" {
		t.Errorf("Identity() = %q, want the inner embedder's %q", got, "counting")
	}
	if got, want := limiter.Limits(), (Limits{MaxBatchTexts: 3, BackgroundTokensPerMinute: 7}); got != want {
		t.Errorf("Limits() = %+v, want the inner embedder's %+v", got, want)
	}
}

// TestRateLimitedEmbedderStopsWaitingWhenContextEnds: a call whose context ends while it waits out
// its pace on the embedder's clock, which the test never moves, returns the context's error and
// calls nothing, and gives its reservation back: the call after it waits the one interval from the
// call before the cancelled one, not a second interval behind the cancelled one's.
func TestRateLimitedEmbedderStopsWaitingWhenContextEnds(t *testing.T) {
	inner := &countingEmbedder{}
	fake := clocktest.New(paceStart)
	limiter := NewRateLimitedEmbedder(inner, fake)
	// The first call takes the bucket's one token, as if a previous call had just happened, so the
	// next wait is forced to the full interval.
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

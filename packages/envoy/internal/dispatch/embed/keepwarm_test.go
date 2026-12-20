package embed

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keepWarmStandIn is a stand-in for Azure that answers every call at once, sends the deployment
// each keep-warm call names (a query of keepWarmText) on warmed, and counts every other call.
type keepWarmStandIn struct {
	server *httptest.Server
	warmed chan string
	others atomic.Int32
}

func newKeepWarmStandIn(t *testing.T) *keepWarmStandIn {
	t.Helper()
	standIn := &keepWarmStandIn{warmed: make(chan string, 16)}
	standIn.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := readAzureRequest(r)
		if request.InputType == "query" && slices.Equal(request.Input, []string{keepWarmText}) {
			standIn.warmed <- request.Model
		} else {
			standIn.others.Add(1)
		}
		_, _ = w.Write(azureAnswer(0))
	}))
	t.Cleanup(standIn.server.Close)
	return standIn
}

// With no interval, KeepWarm returns at once, arms nothing on its clock and sends no call, however
// far the clock moves.
func TestKeepWarmWithNoIntervalSendsNothing(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 12, 18, 22, 0, 0, 0, time.UTC))
	standIn := newKeepWarmStandIn(t)
	primary := testAzureClient(t, standIn.server, AzureConfig{Clock: fake})
	returned := make(chan struct{})
	go func() {
		KeepWarm(t.Context(), fake, 0, primary, slog.Default())
		close(returned)
	}()
	testwait.Receive(t, "KeepWarm with no interval to return", returned)
	for range 20 {
		fake.Advance(time.Hour)
	}
	if arms, calls := fake.Arms(), len(standIn.warmed)+int(standIn.others.Load()); arms != 0 || calls != 0 {
		t.Errorf("KeepWarm with no interval armed %d waits and sent %d calls, want none", arms, calls)
	}
}

// KeepWarm calls only the deployment it is given, once the host has had no call for its interval
// and again each interval while the host stays idle, and not while other calls keep the host busy:
// here a call every 20 s to the primary deployment holds each 30 s wait short of its end, in both
// arms, since the two deployments share the endpoint's host; once those calls stop, the next idle
// interval brings a keep-warm call again. Each wait is armed for the host's last call plus the
// interval, which the test awaits before it moves the clock, so every keep-warm call the loop made
// before that wait has reached the stand-in.
func TestKeepWarmCallsOnlyItsDeploymentOncePerIdleIntervalAndNotWhileTheHostIsBusy(t *testing.T) {
	t.Parallel()
	const interval = 30 * time.Second
	for arm, target := range map[string]string{"warm-same": "embed-v-4-0", "warm-other": hedgeDeployment} {
		t.Run(arm, func(t *testing.T) {
			t.Parallel()
			start := time.Date(2026, 12, 18, 22, 0, 0, 0, time.UTC)
			fake := clocktest.New(start)
			standIn := newKeepWarmStandIn(t)
			primary := testAzureClient(t, standIn.server, AzureConfig{Clock: fake})
			warmed := primary
			if target == hedgeDeployment {
				warmed = primary.ForDeployment(hedgeDeployment)
			}
			ctx, cancel := context.WithCancel(t.Context())
			returned := make(chan struct{})
			go func() {
				KeepWarm(ctx, fake, interval, warmed, slog.Default())
				close(returned)
			}()
			defer func() {
				cancel()
				testwait.Receive(t, "KeepWarm to return once its context ends", returned)
			}()

			last := start
			for round := range 3 {
				due := last.Add(interval)
				fake.AwaitArmedAt(t, "the keep-warm's wait for an idle interval", due)
				fake.Set(due)
				if got := testwait.Receive(t, fmt.Sprintf("idle interval %d's keep-warm call", round+1), standIn.warmed); got != target {
					t.Errorf("idle interval %d's keep-warm call named %s, want %s alone", round+1, got, target)
				}
				last = due
			}

			for range 5 {
				fake.AwaitArmedAt(t, "the keep-warm's wait for the host's last call plus the interval", last.Add(interval))
				search := last.Add(20 * time.Second)
				fake.Set(search)
				if _, err := primary.Embed(ctx, []string{"sextant"}, InputQuery); err != nil {
					t.Fatalf("a search's call: %v", err)
				}
				fake.Set(last.Add(interval))
				last = search
			}
			fake.AwaitArmedAt(t, "the keep-warm's wait after the last search's call", last.Add(interval))
			if warmed, searches := len(standIn.warmed), standIn.others.Load(); warmed != 0 || searches != 5 {
				t.Fatalf("over three idle intervals and while a call every 20 s kept the host busy, the keep-warm sent %d calls more than one an interval beside the %d searches', want none beside 5", warmed, searches)
			}

			fake.Set(last.Add(interval))
			if got := testwait.Receive(t, "the keep-warm call of the idle interval after the searches stopped", standIn.warmed); got != target {
				t.Errorf("the keep-warm call after the searches stopped named %s, want %s alone", got, target)
			}
		})
	}
}

// failingKeepWarmTokens counts sign-in attempts and refuses each before Azure sends an HTTP call.
// cancel, where set, ends the keep-warm's context during its first sign-in attempt.
type failingKeepWarmTokens struct {
	attempted chan struct{}
	calls     atomic.Int32
	clock     *clocktest.Fake
	cancel    context.CancelFunc
}

func (s *failingKeepWarmTokens) Token(context.Context) (string, error) {
	s.calls.Add(1)
	if s.clock != nil {
		s.clock.Advance(5 * time.Second)
	}
	if s.cancel != nil {
		s.cancel()
	}
	select {
	case s.attempted <- struct{}{}:
	default:
	}
	return "", errors.New("the model sign-in is unavailable")
}

// A sign-in failure posts no call and leaves the host's idle record unchanged, but the keep-warm
// still waits a full interval after the failed attempt before trying again.
func TestKeepWarmWaitsAnIntervalAfterSignInFails(t *testing.T) {
	t.Parallel()
	const interval = 30 * time.Second
	start := time.Date(2026, 12, 18, 22, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	standIn := newKeepWarmStandIn(t)
	tokens := &failingKeepWarmTokens{attempted: make(chan struct{}, 1), clock: fake}
	primary := testAzureClient(t, standIn.server, AzureConfig{Clock: fake, Tokens: tokens})
	ctx, cancel := context.WithCancel(t.Context())
	returned := make(chan struct{})
	go func() {
		KeepWarm(ctx, fake, interval, primary, slog.New(slog.NewTextHandler(io.Discard, nil)))
		close(returned)
	}()
	defer func() {
		// A failing implementation can spin without waiting. Holding a call in flight lets that
		// implementation reach its context wait too, so a failed assertion leaves no goroutine.
		primary.activity.begin(nil, "")
		cancel()
		testwait.Receive(t, "KeepWarm to return after the failed sign-in", returned)
		primary.activity.end()
	}()
	for attempt := 1; attempt <= 2; attempt++ {
		due := start.Add(time.Duration(attempt)*interval + time.Duration(attempt-1)*5*time.Second)
		fake.AwaitArmedAt(t, "the keep-warm's next attempt after sign-in failed", due)
		if got := tokens.calls.Load(); got != int32(attempt-1) {
			t.Fatalf("before attempt %d's interval ended, sign-in was attempted %d times", attempt, got)
		}
		fake.Set(due)
		testwait.Receive(t, "the keep-warm's sign-in attempt", tokens.attempted)
	}
	fake.AwaitArmedAt(t, "the interval after the second failed sign-in", start.Add(3*interval+10*time.Second))
	if last, quiet := primary.activity.quiet(); !last.IsZero() || !quiet {
		t.Errorf("failed sign-ins changed the host's activity to %v, quiet %v, want no call recorded", last, quiet)
	}
	if got := len(standIn.warmed) + int(standIn.others.Load()); got != 0 {
		t.Errorf("failed sign-ins sent %d HTTP calls, want none", got)
	}
}

// A context ended during sign-in stops the keep-warm immediately, even though no HTTP call moved
// the host's idle clock and the interval that started the attempt has already passed.
func TestKeepWarmStopsWhenSignInEndsItsContext(t *testing.T) {
	t.Parallel()
	const interval = 30 * time.Second
	start := time.Date(2026, 12, 18, 22, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	standIn := newKeepWarmStandIn(t)
	ctx, cancel := context.WithCancel(t.Context())
	tokens := &failingKeepWarmTokens{attempted: make(chan struct{}, 1), cancel: cancel}
	primary := testAzureClient(t, standIn.server, AzureConfig{Clock: fake, Tokens: tokens})
	returned := make(chan struct{})
	go func() {
		KeepWarm(ctx, fake, interval, primary, slog.New(slog.NewTextHandler(io.Discard, nil)))
		close(returned)
	}()
	defer func() {
		primary.activity.begin(nil, "")
		cancel()
		testwait.Receive(t, "KeepWarm's goroutine to end", returned)
		primary.activity.end()
	}()
	due := start.Add(interval)
	fake.AwaitArmedAt(t, "the keep-warm's first idle interval", due)
	fake.Set(due)
	testwait.Receive(t, "KeepWarm to return when sign-in ends its context", returned)
	if got := tokens.calls.Load(); got != 1 {
		t.Errorf("sign-in was attempted %d times after its context ended, want one attempt", got)
	}
}

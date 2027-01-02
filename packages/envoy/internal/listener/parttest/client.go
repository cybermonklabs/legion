// Package parttest holds what the tests of the listener and of its parts share: a bus client whose waits
// end with the test, and readers of the log.
package parttest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// UntilGiveUp is the time left until the test gives up, and longer than any test where it never does.
func UntilGiveUp(t testing.TB) time.Duration {
	t.Helper()
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return time.Duration(1 << 60)
	}
	left := end.Sub(testwait.Now())
	if left <= 0 {
		t.Fatalf("the test's give-up (%s) has already passed: no request wait left", end.Format(time.RFC3339Nano))
	}
	return left
}

// WaitFor polls cond for at most WaitBound.
func WaitFor(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	testwait.WithinPolling(t, WaitBound(t), 50*time.Millisecond, desc, cond)
}

// WaitBound is how long a test waits for a listener, less where the test gives up sooner.
func WaitBound(t *testing.T) time.Duration {
	return testwait.Bounded(t, time.Minute, time.Second)
}

// AnsweredRequests has each request of a client wait for its answer until the test gives up.
func AnsweredRequests(t testing.TB) bus.ConnectOption {
	return bus.WithRequestWait(UntilGiveUp(t))
}

// StartGuard has the guard of a client's start wait until the test gives up.
func StartGuard(t testing.TB) bus.ConnectOption {
	return bus.WithStartHangGuard(UntilGiveUp(t))
}

// Client connects to a NATS server of the test's own and makes what a listener needs there.
func Client(t *testing.T, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	return ClientOn(t, testnats.URL(t), options...)
}

// ClientOn is Client on the server at uri.
func ClientOn(t *testing.T, uri string, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	options = append(ClientOptions(t, bus.WithReplicas(1)), options...)
	client, err := bus.ConnectOwningStream([]string{uri}, options...)
	if err != nil {
		t.Fatalf("failed to connect bus: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(func() { bustest.Close(t, client) })
	return client
}

// ClientOptions are the options of a client whose bounds end when the test gives up, so that a slow
// machine fails no request.
func ClientOptions(t testing.TB, options ...bus.ConnectOption) []bus.ConnectOption {
	t.Helper()
	return append([]bus.ConnectOption{
		AnsweredRequests(t),
		StartGuard(t),
		bus.WithClock(&heldBounds{Fake: bustest.MovedAtTheGiveUp(t, clocktest.Held())}),
		bus.WithPublishAcknowledgementClock(clocktest.New(time.Now())),
		bus.WithPullClock(clocktest.New(time.Now())),
	}, options...)
}

type heldBounds struct {
	*clocktest.Fake
}

func (c *heldBounds) Sleep(ctx context.Context, d time.Duration) error {
	return clock.Real().Sleep(ctx, d)
}

func (c *heldBounds) After(d time.Duration) <-chan time.Time { return clock.Real().After(d) }

func (c *heldBounds) NewTimer(d time.Duration) clock.Timer { return clock.Real().NewTimer(d) }

func (c *heldBounds) NewTimerAt(at time.Time) clock.Timer {
	return clock.Real().NewTimer(at.Sub(c.Now()))
}

func (c *heldBounds) AfterFunc(d time.Duration, f func()) clock.Timer {
	return clock.Real().AfterFunc(d, f)
}

// Clock reads At until Advance moves it.
type Clock struct {
	mu sync.Mutex
	At time.Time
}

func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.At
}

func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.At = c.At.Add(d)
}

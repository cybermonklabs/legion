package envoy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestACallDeadlineEndsAHeldSendAtItsOwnMoment(t *testing.T) {
	held, reached := make(chan struct{}), make(chan struct{}, 3)
	listener := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		reached <- struct{}{}
		<-held
	}))
	defer func() {
		close(held)
		listener.Close()
	}()
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	deadline := start.Add(2 * CallWindow)
	send := func(ctx context.Context, client *Client) <-chan error {
		answered := make(chan error, 1)
		go func() {
			_, err := client.Send(ctx, SendInput{TargetSession: "s1", Message: "held", IdempotencyKey: "held:steer"})
			answered <- err
		}()
		return answered
	}

	t.Run("a moment", func(t *testing.T) {
		fake := clocktest.New(start)
		answered := send(context.Background(), New(listener.URL, WithClock(fake), WithCallDeadline(clock.DeadlineAt(deadline, true))))
		testwait.Receive(t, "the held send to reach the listener", reached)
		if armed := fake.AwaitArmed(t, "the send's window", 1); !armed[0].Equal(deadline) {
			t.Fatalf("the send's window ends at %v, want the deadline %v", armed[0], deadline)
		}
		fake.Advance(CallWindow)
		if armed := fake.Armed(); len(armed) != 1 || !armed[0].Equal(deadline) {
			t.Fatalf("a CallWindow after the send began, its clock holds %v armed, want its window at the deadline %v alone", armed, deadline)
		}
		fake.Set(deadline)
		err := testwait.Receive(t, "the held send to end at the deadline", answered)
		if !errors.Is(err, ErrReceiptTimeout) {
			t.Fatalf("a send held to its deadline = %v, want ErrReceiptTimeout", err)
		}
		if end := "the end " + deadline.Format(time.RFC3339Nano); !errors.Is(err, ErrCallWindow) || !strings.Contains(err.Error(), end) {
			t.Fatalf("a send held to its deadline = %v, want ErrCallWindow naming %q", err, end)
		}
	})

	for _, row := range []struct {
		name    string
		options []Option
		armed   []time.Time
	}{
		{name: "a moment beside WithTimeout", options: []Option{WithCallDeadline(clock.DeadlineAt(deadline, true)), WithTimeout(CallWindow / 2)}, armed: []time.Time{deadline}},
		{name: "no end", options: []Option{WithCallDeadline(clock.DeadlineAt(time.Time{}, false))}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := clocktest.New(start)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			answered := send(ctx, New(listener.URL, append([]Option{WithClock(fake)}, row.options...)...))
			testwait.Receive(t, "the held send to reach the listener", reached)
			// The window is armed before the request leaves (roundTrip), so a send at the listener
			// has armed whatever window it has.
			if armed := fake.Armed(); !slices.EqualFunc(armed, row.armed, time.Time.Equal) {
				t.Fatalf("a send armed %v on its clock, want %v", armed, row.armed)
			}
			cancel()
			if err := testwait.Receive(t, "the held send to end with its context", answered); !errors.Is(err, context.Canceled) {
				t.Fatalf("a send whose window was not reached, its context cancelled = %v, want the context's error", err)
			}
		})
	}
}

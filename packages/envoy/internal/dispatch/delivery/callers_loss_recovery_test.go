package delivery

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// takeOverLossRig is the delivery intake of a row of
// TestATakeOverReadLostWithItsConnectionEndsTheAttemptAndTheNextAttemptBinds, on a client that
// connects through a hold (testnats.ReplyHold), so the row can lose the reply of one of the
// take-over's reads with its connection, and the lines its intake writes.
type takeOverLossRig struct {
	hold *testnats.ReplyHold
	conn *natsgo.Conn
	d    *heldDurable
	logs func() []map[string]any
}

func newTakeOverLossRig(t *testing.T) *takeOverLossRig {
	t.Helper()
	pool, _ := deliveryTestPool(t)
	logs := captureIntakeLogs(t)
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1), bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the reply hold: %v", err)
	}
	t.Cleanup(client.Close)
	intake := newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), nil, events.NewBroker(), nil, unrenamed())
	d := &intake.heldDurable
	t.Cleanup(func() {
		stopping, cancel := context.WithTimeout(context.Background(), intakeStopBudget)
		defer cancel()
		d.stop(stopping)
	})
	return &takeOverLossRig{hold: hold, conn: client.Connection(), d: d, logs: logs}
}

// lose holds the replies to the requests whose subject starts with prefix, runs step, waits until
// the hold has withheld its reply, cuts the connection, and waits for step to return, which it must
// while the hold still refuses every reconnect: a step that waited for the reconnect never returns,
// and the row gives up. It then restores the hold and waits for the client to reconnect, for the
// attempt after it.
func (r *takeOverLossRig) lose(t *testing.T, prefix string, step func()) {
	t.Helper()
	held := r.hold.Hold(prefix)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		step()
	}()
	testwait.Until(t, "the hold to withhold the reply of a request on "+prefix, func() (struct{}, bool) {
		select {
		case <-held.Withheld():
			return struct{}{}, true
		case <-returned:
			t.Fatalf("the step returned before the hold withheld a reply on %s", prefix)
		default:
		}
		return struct{}{}, false
	})
	r.hold.Cut()
	testwait.Receive(t, "the step whose reply on "+prefix+" the drop lost to return", returned)
	r.hold.Restore()
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return r.conn.Status().String(), r.conn.IsConnected()
	})
}

// loggedError is the error of the first line the intake wrote with msg, and false when it wrote
// none.
func (r *takeOverLossRig) loggedError(msg string) (string, bool) {
	for _, record := range r.logs() {
		if record["msg"] == msg {
			return fmt.Sprint(record["error"]), true
		}
	}
	return "", false
}

// bound requires the intake to deliver from its durable: the attempt after the lost read took it
// over.
func (r *takeOverLossRig) bound(t *testing.T) {
	t.Helper()
	if r.d.subject == "" {
		t.Fatalf("the intake delivers nothing after the attempt made once the connection was back, want it bound; its lines: %v", r.logs())
	}
}

// A take-over's read whose reply the drop of its connection lost ends the attempt it is part of
// while the connection is still down, holding nothing and binding nothing, and the next attempt,
// once the connection is back, takes the durable over: the attempt's read of the durable
// (heldDurable.lookupDurable) goes on to the take-over, whose own read is refused while the
// connection is down and ends it; the take-over's read of the durable (heldDurable.takeOver) and of
// the stream's ends (heldDurable.readStreamEnds) end it at ERROR, naming the loss. Each row's hold
// withholds one reply, then cuts the connection and refuses every reconnect until the attempt has
// returned, so an attempt that waited for the reconnect never returns and the row gives up.
func TestATakeOverReadLostWithItsConnectionEndsTheAttemptAndTheNextAttemptBinds(t *testing.T) {
	t.Parallel()
	durableRead := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + bus.DispatchDeliveryDurable
	lost := bus.ErrRequestLostWithConnection.Error()
	for _, row := range []struct {
		name string
		run  func(t *testing.T, r *takeOverLossRig)
	}{
		{"heldDurable.lookupDurable, under attempt", func(t *testing.T, r *takeOverLossRig) {
			ctx := testwait.Context(t)
			r.lose(t, durableRead, func() { r.d.attempt(ctx) })
			if r.d.subject != "" {
				t.Fatalf("the attempt whose lookup the drop lost bound the durable at %s", r.d.subject)
			}
			if got, ok := r.loggedError("dispatch delivery: look up NATS consumer"); !ok || !strings.Contains(got, bus.ErrReconnecting.Error()) {
				t.Fatalf("the take-over after the lost lookup logged its read's failure %q (%v), want it ended by its read refused while the connection was down", got, ok)
			}
			r.d.attempt(ctx)
			r.bound(t)
		}},
		{"heldDurable.takeOver's read of the durable", func(t *testing.T, r *takeOverLossRig) {
			ctx := testwait.Context(t)
			if r.d.takeHold(ctx); !r.d.holds() {
				t.Fatal("take the intake's hold, though the test's database is its own")
			}
			r.lose(t, durableRead, func() { r.d.takeOver(ctx) })
			if got, ok := r.loggedError("dispatch delivery: look up NATS consumer"); !ok || !strings.Contains(got, lost) || r.d.subject != "" {
				t.Fatalf("the take-over whose read of the durable the drop lost logged %q (%v) and bound %q, want an ERROR naming %q and nothing bound", got, ok, r.d.subject, lost)
			}
			r.d.takeOver(ctx)
			r.bound(t)
		}},
		{"heldDurable.readStreamEnds", func(t *testing.T, r *takeOverLossRig) {
			ctx := testwait.Context(t)
			if r.d.takeHold(ctx); !r.d.holds() {
				t.Fatal("take the intake's hold, though the test's database is its own")
			}
			r.lose(t, "$JS.API.STREAM.INFO."+bus.Stream, func() { r.d.takeOver(ctx) })
			if got, ok := r.loggedError("dispatch delivery: read the stream's ends to take NATS consumer over"); !ok || !strings.Contains(got, lost) || r.d.subject != "" {
				t.Fatalf("the take-over whose read of the stream's ends the drop lost logged %q (%v) and bound %q, want an ERROR naming %q and nothing bound", got, ok, r.d.subject, lost)
			}
			r.d.takeOver(ctx)
			r.bound(t)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t, newTakeOverLossRig(t))
		})
	}
}

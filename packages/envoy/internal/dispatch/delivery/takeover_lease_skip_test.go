package delivery

import (
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A take-over that holds its consumer lease across a lost connection -- finishTakeOver's delete,
// whose lost try waits for the connection under the lease (retryHeld) -- lets another taker of the
// lease skip it at once: that taker's try (duty.Exclusive) logs its skip and answers that it did not
// take the lease while the take-over still holds the lease and the connection is still down, so it
// did not wait for the lease to be given back. The hold withholds the delete's answer, then cuts the
// connection and refuses every reconnect until the other taker has answered; the intake's hold
// clock, a fake the row never moves, ends no wait of the take-over meanwhile.
//
// The control is another taker that waits for the lease (pg_advisory_lock in place of the lease's
// pg_try_advisory_lock): it answers only once the take-over gives the lease back, which comes only
// after the row restores the connection, and the row gives up waiting for its answer.
func TestATakeOverHoldingItsLeaseAcrossALostConnectionLetsAnotherTakerSkipAtOnce(t *testing.T) {
	t.Parallel()
	r := newLeaseLossRig(t)
	ctx := testwait.Context(t)
	deployed := startingAt(r.d.config(r.d.tuning), 1)
	if _, err := r.d.nats.JS().AddConsumer(bus.Stream, &deployed); err != nil {
		t.Fatalf("create the durable the take-over deletes: %v", err)
	}
	attempted := r.cutAt(t, ctx, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+r.d.name)

	var lines lockedBuffer
	answered := make(chan bool, 1)
	go func() { answered <- r.tryLease(ctx, slog.New(slog.NewJSONHandler(&lines, nil))) }()
	took := testwait.Receive(t, "another taker's try of the consumer lease to answer while the take-over holds it across the lost connection", answered)
	if took {
		t.Fatal("another taker took the consumer lease while the take-over held it across the lost connection")
	}
	if !loggedMessage(loggedRecords(&lines), "dispatch duty: leased pass skipped") {
		t.Fatalf("the other taker did not take the lease and logged %v, want its skip", loggedMessages(loggedRecords(&lines)))
	}
	select {
	case <-attempted:
		t.Fatalf("control: the take-over returned while the connection was down; its lines: %v", loggedMessages(r.logs()))
	default:
	}
	if held, err := duty.LeaseHeld(ctx, r.pool, consumerLease(r.d.name)); err != nil || !held {
		t.Fatalf("control: the take-over's consumer lease read held=%t (%v) as the other taker answered, want it held", held, err)
	}
	if r.conn.IsConnected() {
		t.Fatal("control: the connection came back before the row restored it")
	}

	r.hold.Restore()
	testwait.Receive(t, "the take-over to end once the connection was back", attempted)
	if r.d.subject == "" {
		t.Fatalf("the intake delivers nothing after the take-over, want it bound; its lines: %v", loggedMessages(r.logs()))
	}
}

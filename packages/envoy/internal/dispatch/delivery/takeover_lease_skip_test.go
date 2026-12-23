package delivery

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A take-over that holds its consumer lease across a lost connection -- finishTakeOver's delete,
// whose lost try waits for the connection under the lease (retryHeld) -- lets another taker of the
// lease skip it at once (requireAnotherTakerSkips). The hold withholds the delete's answer, then
// cuts the connection and refuses every reconnect until the other taker has answered; the intake's
// hold clock, a fake the row never moves, ends no wait of the take-over meanwhile.
//
// The control is another taker that waits for the lease (pg_advisory_lock in place of the lease's
// pg_try_advisory_lock): it answers only once the take-over gives the lease back, which comes only
// after the row restores the connection, and the row gives up waiting for its answer; or, where
// the taker's own lease call (5 s, duty.Exclusive) ends its blocked lock first, the row fails at its
// check of the skip.
func TestATakeOverHoldingItsLeaseAcrossALostConnectionLetsAnotherTakerSkipAtOnce(t *testing.T) {
	t.Parallel()
	r := newLeaseLossRig(t)
	ctx := testwait.Context(t)
	deployed := startingAt(r.d.config(r.d.tuning), 1)
	if _, err := r.d.nats.JS().AddConsumer(bus.Stream, &deployed); err != nil {
		t.Fatalf("create the durable the take-over deletes: %v", err)
	}
	attempted := r.cutAt(t, ctx, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+r.d.name)
	r.requireAnotherTakerSkips(t, ctx, attempted, "across the lost connection")
	if r.conn.IsConnected() {
		t.Fatal("control: the connection came back before the row restored it")
	}

	r.hold.Restore()
	testwait.Receive(t, "the take-over to end once the connection was back", attempted)
	if r.d.subject == "" {
		t.Fatalf("the intake delivers nothing after the take-over, want it bound; its lines: %v", loggedMessages(r.logs()))
	}
}

// A take-over that holds its consumer lease at a step before its delete -- its write of its start
// to the hold's token (takeOver) -- lets another taker of the lease skip it at once
// (requireAnotherTakerSkips), the durable left as it was. The row holds the write as it takes its
// connection of the intake's lease pool (leaseHeldAcquire), before any statement of it reaches the
// database, so neither the statement_timeout the write would send nor its context, on the intake's
// hold clock, a fake the row never moves, ends it until the row lets it go; then the take-over goes
// on and binds the durable.
//
// The control is the control of TestATakeOverHoldingItsLeaseAcrossALostConnectionLetsAnotherTakerSkipAtOnce:
// another taker that waits for the lease answers only once the row lets the write go and the
// take-over ends, and the row gives up waiting for its answer, or fails at its check of the skip
// where the taker's own lease call ends its blocked lock first.
func TestATakeOverHoldingItsLeaseBeforeItsDeleteLetsAnotherTakerSkipAtOnce(t *testing.T) {
	t.Parallel()
	gate := newLeaseHeldAcquire(consumerLease(bus.DispatchDeliveryDurable))
	r := newLeaseLossRigOn(t, gate.leases)
	ctx := testwait.Context(t)
	deployed := startingAt(r.d.config(r.d.tuning), 1)
	if _, err := r.d.nats.JS().AddConsumer(bus.Stream, &deployed); err != nil {
		t.Fatalf("create the durable the take-over deletes: %v", err)
	}
	before, err := r.d.nats.JS().ConsumerInfo(bus.Stream, r.d.name)
	if err != nil {
		t.Fatalf("read the durable: %v", err)
	}
	gate.armed.Store(true)
	attempted := make(chan struct{})
	go func() {
		defer close(attempted)
		r.d.attempt(ctx)
	}()
	testwait.Receive(t, "the take-over's token write to take its connection while the take-over holds its lease", gate.held)
	r.requireAnotherTakerSkips(t, ctx, attempted, "at its token write before the delete")
	if info, err := r.d.nats.JS().ConsumerInfo(bus.Stream, r.d.name); err != nil || !info.Created.Equal(before.Created) {
		t.Fatalf("the durable while the take-over held its lease at its token write = %+v (%v), want it as it was, created at %s", info, err, before.Created)
	}

	close(gate.release)
	testwait.Receive(t, "the take-over to end once its token write went on", attempted)
	r.requireBoundOnce(t, r.d.config(r.d.tuning))
}

// leaseHeldAcquire is a lease pool that, once armed, holds the first connection taken from it
// while the lease named lease is held, until release is closed, and closes held as it starts to
// hold it. On a take-over's path to its delete, the one connection taken while its consumer lease
// is held is its token write's (duty.Hold.SetToken): the lease's own is taken before the lock
// is, and the hold's renewal runs on the hold clock, which the rows that use this never move.
type leaseHeldAcquire struct {
	DurableLeases
	pool    *store.Pool
	lease   string
	armed   atomic.Bool
	held    chan struct{}
	release chan struct{}
}

func newLeaseHeldAcquire(lease string) *leaseHeldAcquire {
	return &leaseHeldAcquire{lease: lease, held: make(chan struct{}), release: make(chan struct{})}
}

// leases is the rig's lease pool over pool (newLeaseLossRigOn), wrapped.
func (l *leaseHeldAcquire) leases(t *testing.T, pool *store.Pool) DurableLeases {
	t.Helper()
	l.DurableLeases, l.pool = deliveryTestLeases(t, pool), pool
	return l
}

func (l *leaseHeldAcquire) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	if l.armed.Load() {
		if held, err := duty.LeaseHeld(ctx, l.pool, l.lease); err == nil && held && l.armed.CompareAndSwap(true, false) {
			close(l.held)
			select {
			case <-l.release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	return l.DurableLeases.Acquire(ctx)
}

// requireAnotherTakerSkips requires another process's try of the consumer lease (duty.Exclusive),
// made while the take-over, attempted until it returns, holds the lease where says, to log its
// skip and answer that it did not take the lease while the take-over still holds the lease, so the
// try did not wait for the lease to be given back.
func (r *leaseLossRig) requireAnotherTakerSkips(t *testing.T, ctx context.Context, attempted <-chan struct{}, where string) {
	t.Helper()
	var lines lockedBuffer
	answered := make(chan bool, 1)
	go func() { answered <- r.tryLease(ctx, slog.New(slog.NewJSONHandler(&lines, nil))) }()
	took := testwait.Receive(t, "another taker's try of the consumer lease to answer while the take-over holds it "+where, answered)
	if took {
		t.Fatalf("another taker took the consumer lease while the take-over held it %s", where)
	}
	if !loggedMessage(loggedRecords(&lines), "dispatch duty: leased pass skipped") {
		t.Fatalf("the other taker did not take the lease and logged %v, want its skip", loggedMessages(loggedRecords(&lines)))
	}
	select {
	case <-attempted:
		t.Fatalf("control: the take-over returned before the other taker answered; its lines: %v", loggedMessages(r.logs()))
	default:
	}
	if held, err := duty.LeaseHeld(ctx, r.pool, consumerLease(r.d.name)); err != nil || !held {
		t.Fatalf("control: the take-over's consumer lease read held=%t (%v) as the other taker answered, want it held", held, err)
	}
}

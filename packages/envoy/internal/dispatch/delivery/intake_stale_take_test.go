package delivery

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A standby takes its durable's hold in two statements: a read of the hold's token, which finds
// the hold free, and then the take (heldDurable.takeHold). Between them another process can take
// the hold, record its take-over's start as the token, delete the durable and stop before any
// create succeeds, which lapses its hold with that start still recorded (heldDurable.stop). The
// standby's take then finds the row lapsed. It must not replace the start with the older token
// its read found: with no start recorded, its take-over creates the durable after the stream's
// last message, and every message from the recorded start to the stream's end is never
// delivered. The take keeps the start, and the standby creates the durable there and is handed
// each unacknowledged message once.
//
// The standby's take statement waits, once its read has found no row, until the other process
// has stopped (heldTake): the gap between the two statements, stretched for as long as the row
// needs. The standby's hold clock is a fake (holdTries) that stands still while the take waits,
// so the take's own bound, intakeHoldRenew on that clock, never runs out. The other process is
// its statements, in the order heldDurable.takeOver and heldDurable.stop send them: it takes the
// hold, records the start its take-over would create the durable at (the stream sequence after
// the floor, takeOverStart's), deletes the durable and lapses the hold. Its hold renews at no
// moment of the test, so its row stays as its lapse left it until the standby's take. The row
// then lets the take go and moves the standby through its tries until one delivers.
func TestAStandbysTakeAfterAnotherProcessRecordedAStartKeepsThatStart(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)
	const acknowledged, unacknowledged = 5, 4
	durablePartWayThrough(t, ctx, publisher, acknowledged, unacknowledged)
	floor, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable's ack floor: %v", err)
	}
	start := floor.AckFloor.Stream + 1
	holdName := intakeHoldName(bus.DispatchDeliveryDurable)

	gate := &heldTake{reached: make(chan struct{}), release: make(chan struct{})}
	tries := newHoldTries()
	standby := startIntakeProcessWith(t, pool, natsURL, nil, func(intake *Intake) {
		tries.on(intake)
		gate.DurableLeases = intake.leases
		intake.leases = gate
	})
	release := sync.OnceFunc(func() { close(gate.release) })
	t.Cleanup(release)
	testwait.Receive(t, "the standby's take of the hold, sent once its read found the hold free", gate.reached)
	var absent bool
	if err := pool.QueryRow(ctx, "select not exists (select 1 from duty_holds where name = $1)", holdName).Scan(&absent); err != nil || !absent {
		t.Fatalf("the hold's row as the standby's take was sent: absent %t, error %v; want none, as the read before the take found", absent, err)
	}

	other, err := duty.TryHold(ctx, deliveryTestLeases(t, pool), holdName, uuid.New(), duty.HoldOptions{
		TTL: testwait.PastTheRun, Renew: testwait.PastTheRun / 2, Margin: intakeHoldMargin, TakeIdle: takeIdleTestOff,
	})
	if err != nil || other == nil {
		t.Fatalf("the other process's take of the free hold = %v, %v; want its hold", other, err)
	}
	// Ends the other process's renewals when the row fails before the lapse; after the standby's
	// take, the release finds no row of the other process's.
	t.Cleanup(func() { _ = other.Release(context.Background()) })
	if err := other.SetToken(ctx, intakeHoldToken{start: start}.String()); err != nil {
		t.Fatalf("record the other process's take-over start: %v", err)
	}
	if err := publisher.JS().DeleteConsumer(bus.Stream, bus.DispatchDeliveryDurable); err != nil {
		t.Fatalf("delete the durable as the other process's take-over does: %v", err)
	}
	if err := other.Lapse(ctx); err != nil {
		t.Fatalf("lapse the other process's hold as its stop does: %v", err)
	}
	token, left, err := duty.HoldToken(ctx, pool, holdName)
	if err != nil || left > 0 || parseIntakeHoldToken(token).start != start {
		t.Fatalf("the hold the other process left: token %q, %s left, error %v; want it lapsed, recording start %d", token, left, err, start)
	}

	release()
	if !tries.first(t, "the standby's try as its run started, whose take waited for the other process to stop") {
		tries.untilDelivering(t, "the standby's tries after its first, until one delivers")
	}
	created, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable the standby created: %v", err)
	}
	// Created after the stream's last message, as a durable with no start recorded is, it never
	// delivers the messages from the recorded start to that end.
	if created.Config.OptStartSeq != start {
		t.Fatalf("the standby created the durable at stream sequence %d, want %d, the start the other process recorded; %s",
			created.Config.OptStartSeq, start, consumerState(publisher))
	}
	requireDeliveredFromTheFloor(t, publisher, standby, acknowledged, unacknowledged)
}

// heldTake is one process's lease pool whose first take of a hold waits, once the process sends
// it, until the row closes release: it closes reached as the take arrives. duty.TryHold sends the
// take in a transaction of its own (BeginTx), so the wait is inside that transaction, before the
// take's statement; the process's idle-transaction bound is the long test one (tuningFor). Every
// other statement goes straight through.
type heldTake struct {
	DurableLeases
	reached, release chan struct{}
	once             sync.Once
}

func (h *heldTake) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := h.DurableLeases.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return heldTakeTx{Tx: tx, gate: h}, nil
}

// heldTakeTx is a take's transaction whose first take statement waits at its heldTake.
type heldTakeTx struct {
	pgx.Tx
	gate *heldTake
}

func (tx heldTakeTx) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	held := false
	if dutytest.IsTake(sql) {
		tx.gate.once.Do(func() { held = true })
	}
	if held {
		close(tx.gate.reached)
		select {
		case <-tx.gate.release:
		case <-ctx.Done():
			return pgconn.CommandTag{}, ctx.Err()
		}
	}
	return tx.Tx.Exec(ctx, sql, arguments...)
}

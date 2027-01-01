package delivery

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func TestAStandbysTakeAfterAnotherProcessRecordedAStartKeepsThatStart(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)
	const acknowledged, unacknowledged = 5, 4
	durablePartWayThrough(t, ctx, publisher, acknowledged, unacknowledged)
	floor, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable's ack floor: %v", err)
	}
	start := floor.AckFloor.Stream + 1
	holdName := intakeHoldName(consumernames.DispatchDeliveryDurable)

	reached, resume := make(chan struct{}), make(chan struct{})
	gate := storetest.NewStatementGate()
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return strings.HasPrefix(data.SQL, holdTake) }, func(ctx context.Context, _ *pgx.Conn) {
		close(reached)
		select {
		case <-resume:
		case <-ctx.Done():
		}
	})
	// Opened before the process, so that the process stops before these close.
	leases := deliveryTestLeases(t, storetest.Traced(t, pool, gate, nil))
	tries := newHoldTries()
	standby := startIntakeProcessWith(t, pool, natsURL, nil, func(intake *Intake) {
		tries.on(intake)
		intake.leases = leases
	})
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	testwait.Receive(t, "the standby's take of the hold, held back once its read found the hold free", reached)
	var absent bool
	if err := pool.QueryRow(ctx, "select not exists (select 1 from duty_holds where name = $1)", holdName).Scan(&absent); err != nil || !absent {
		t.Fatalf("the hold's row as the standby's take was sent: absent %t, error %v; want none, as the read before the take found", absent, err)
	}

	other, err := duty.TryHold(ctx, deliveryTestLeases(t, pool), holdName, uuid.New(), duty.HoldOptions{
		TTL: testwait.PastTheRun, Renew: testwait.PastTheRun / 2, Margin: intakeHoldMargin,
	})
	if err != nil || other == nil {
		t.Fatalf("the other process's take of the free hold = %v, %v; want its hold", other, err)
	}
	t.Cleanup(func() { _ = other.Release(context.Background()) })
	if err := other.SetToken(ctx, intakeHoldToken{start: start}.String()); err != nil {
		t.Fatalf("record the other process's take-over start: %v", err)
	}
	if err := publisher.JS().DeleteConsumer(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable); err != nil {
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
	created, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable the standby created: %v", err)
	}
	if created.Config.OptStartSeq != start {
		t.Fatalf("the standby created the durable at stream sequence %d, want %d, the start the other process recorded; %s",
			created.Config.OptStartSeq, start, consumerState(publisher))
	}
	requireDeliveredFromTheFloor(t, publisher, standby, acknowledged, unacknowledged)
}

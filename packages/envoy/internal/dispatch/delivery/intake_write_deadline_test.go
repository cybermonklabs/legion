package delivery

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	frozenWriteMessageTimeout = time.Second
	frozenWriteAckLanding     = time.Second
)

// If this test fails because it is brittle, delete it.
func TestAWriteFrozenPastTheIntakesWriteDeadlineReconnectsAndLosesNoMessage(t *testing.T) {
	t.Parallel()
	tuning := tuningFor(t)
	tuning.messageTimeout, tuning.ackLanding = frozenWriteMessageTimeout, frozenWriteAckLanding
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	link := testnats.StartHandshakeHold(t, natsURL)
	t.Cleanup(link.Restore)
	publisher := intakeTestClient(t)
	holder := startIntakeProcessWith(t, pool, link.URL(), nil, func(intake *Intake) { intake.clock = fakeIntakeClock() },
		envoybustest.WithWriteDeadline(IntakeWriteDeadline))
	conn := holder.client.Connection()
	if got := conn.Opts.FlusherTimeout; got != IntakeWriteDeadline {
		t.Fatalf("the holder's NATS connection writes with a deadline of %s (Opts.FlusherTimeout), want production's IntakeWriteDeadline (%s): the holder was not connected with bus.WithWriteDeadline(IntakeWriteDeadline)", got, IntakeWriteDeadline)
	}
	awaitBoundDurable(t, publisher)
	var reconnected atomic.Int64
	onReconnect := conn.ReconnectHandler()
	conn.SetReconnectHandler(func(nc *natsgo.Conn) {
		reconnected.Add(1)
		if onReconnect != nil {
			onReconnect(nc)
		}
	})

	numbers := []int{1, 2, 3, 4}
	for _, number := range numbers[:2] {
		publishMergedPullRequest(t, publisher, number)
	}
	awaitEverythingAcknowledged(t, publisher)

	disconnected := make(chan error, 1)
	var firstDisconnect sync.Once
	reported := conn.DisconnectErrHandler()
	conn.SetDisconnectErrHandler(func(nc *natsgo.Conn, err error) {
		firstDisconnect.Do(func() { disconnected <- err })
		if reported != nil {
			reported(nc, err)
		}
	})
	frozen := link.FreezeWrite(t, conn)
	if t.Failed() {
		return
	}
	publishMergedPullRequest(t, publisher, numbers[2])
	writeEnded := make(chan error, 1)
	go func() {
		writeEnded <- testwait.InHelper("the frozen-write row", "the holder's connection to stop reading connected once its frozen write ended",
			func() bool { return !conn.IsConnected() })
	}()
	if err := testwait.Receive(t, "the frozen write to end and the holder's connection to stop reading connected", writeEnded); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "nats.go's report of the frozen write's disconnect (DisconnectedErrCB)", disconnected); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the holder's connection disconnected with %v, want the write deadline's error (os.ErrDeadlineExceeded): its frozen write ended by another cause than the deadline", err)
	}
	frozen.Thaw()
	waitFor(t, func() bool { return reconnected.Load() >= 1 && conn.IsConnected() }, func() string {
		return fmt.Sprintf("the holder's connection did not reconnect once the link thawed: nats.go reported %d reconnect(s) done (ReconnectedCB), and the connection reads %s",
			reconnected.Load(), conn.Status())
	})
	publishMergedPullRequest(t, publisher, numbers[3])

	waitFor(t, func() bool {
		for _, number := range numbers {
			if holder.fetches(number) == 0 {
				return false
			}
		}
		return true
	}, func() string {
		return fmt.Sprintf("the holder did not handle every message: fetches %v; %s", fetchesOf(holder, numbers), consumerState(publisher))
	})
	awaitEverythingAcknowledged(t, publisher)
	for _, number := range numbers {
		if got := holder.fetches(number); got != 1 {
			t.Errorf("the holder handled pull request %d %d times, want once: fetches %v", number, got, fetchesOf(holder, numbers))
		}
	}
	if got := reconnected.Load(); got != 1 {
		t.Errorf("nats.go reported the holder's connection reconnected %d times (ReconnectedCB), want once", got)
	}
}

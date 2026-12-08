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

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The frozen-write row's ack wait (intakeTuning.ackWait): its holder's maxAckPending (4) times
// frozenWriteMessageTimeout, plus frozenWriteAckLanding, 5 s. The third message comes back to the
// holder only at the server's redelivery once that ack wait has passed, which is the row's claim,
// and the row counts each message handled once, so the ack wait stays far above one handling and
// its acknowledgement's trip: about 717 ms together at the largest docs/testing.md records ("A test
// asserts no count of work a broker may repeat"). Both are the server's span, which no clock of
// this module reaches (INFRA-3149's item 8). The handlers' own deadline is on the holder's clock, a
// fake the row never moves, so frozenWriteMessageTimeout cuts no handling short.
const (
	frozenWriteMessageTimeout = time.Second
	frozenWriteAckLanding     = time.Second
)

// A write to a frozen link outside any stop holds the intake's connection lock only until the
// client's write deadline, and no message is lost: the deadline ends the write, nats.go closes that
// socket and reconnects the same connection once the link takes it, and each message published
// around the freeze is handled once.
//
// The row runs a holder whose client writes with production's write deadline, as cmd/dispatch
// connects an intake's client (bus.WithWriteDeadline at IntakeWriteDeadline, which
// TestAnIntakeClientWritesWithProductionsWriteDeadline pins), through a link (testnats.HandshakeHold),
// and first requires that the deadline in force is that one, from the holder's own NATS connection
// (its Opts.FlusherTimeout, which the option sets). Two messages are handled before the freeze. The
// link then freezes with a write of nats.go's own stalled in the holder's socket (HoldStalledWrite),
// and a third message is published while it is frozen: the server pushes it to the frozen socket,
// which never hands it to the holder. The row waits for the write to end, so the connection is no
// longer connected, and requires that what ended it was the write deadline, by its cause: the error
// nats.go reported for that disconnect, read from the holder's own connection (its
// DisconnectedErrCB, which the row wraps), is the deadline's (os.ErrDeadlineExceeded); a link that
// closed rather than stalled ends the write with another error. Then it thaws the link, requires the
// same connection to reconnect, by the reconnects nats.go reported done (its ReconnectedCB, which the
// row wraps too), and publishes a fourth message.
// It requires that each of the four messages is handled once and acknowledged: the third comes back
// to the reconnected holder after the durable's ack wait (frozenWriteMessageTimeout and
// frozenWriteAckLanding), since the server counted it delivered to the socket that went. No message
// is handed back outside a stop here: the GitHub intake hands one back only when a head write or an
// acknowledgement fails. What the row waits out is the write deadline, a socket's, and the server's
// redelivery after the ack wait, which is its claim; no verdict reads a clock (INFRA-3149's answer,
// dispatch://INFRA-3149/comment/3bd2a3bb-89d9-41e9-9fc9-243cd4e5b5e0). How soon the deadline ends
// the write in wall time is a service level this row does not measure: if one is wanted, it belongs
// to the opt-in benchtime lane.
//
// Control: a holder connected with no bus.WithWriteDeadline writes with nats.go's default deadline
// of a minute (DefaultFlusherTimeout), and the row fails by name at its first check, the deadline in
// force.
func TestAWriteFrozenPastTheIntakesWriteDeadlineReconnectsAndLosesNoMessage(t *testing.T) {
	// Parallel: no verdict reads a clock, and production's 5 s deadline leaves HoldStalledWrite room
	// to prove the write stalled for good (each of its tries reads every goroutine's stack and the
	// kernel's account of the sockets) before the deadline ends it, with the package's other tests
	// running beside it.
	t.Parallel()
	testnats.RequireSocketQueues(t)
	tuning := tuningFor(t)
	tuning.messageTimeout, tuning.ackLanding = frozenWriteMessageTimeout, frozenWriteAckLanding
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	link := testnats.StartHandshakeHold(t, natsURL)
	t.Cleanup(link.Restore)
	publisher := intakeTestClient(t)
	holder := startIntakeProcessWith(t, pool, link.URL(), nil, func(intake *Intake) { intake.clock = fakeIntakeClock() },
		bus.WithWriteDeadline(IntakeWriteDeadline))
	conn := holder.client.Connection()
	// The deadline in force, from the program's own record: the holder's connection's options, whose
	// FlusherTimeout bus.WithWriteDeadline sets and nats.go sets as each write's socket deadline.
	if got := conn.Opts.FlusherTimeout; got != IntakeWriteDeadline {
		t.Fatalf("the holder's NATS connection writes with a deadline of %s (Opts.FlusherTimeout), want production's IntakeWriteDeadline (%s): the holder was not connected with bus.WithWriteDeadline(IntakeWriteDeadline)", got, IntakeWriteDeadline)
	}
	awaitBoundDurable(t, publisher)
	// nats.go calls the connection's ReconnectedCB, the bus's, only once a reconnect has succeeded,
	// its handshake and the restore of its subscriptions included (nats.go v1.55.0 doReconnect,
	// nats.go:3621). Its Stats().Reconnects counts each redial whose TCP connect succeeds, before the
	// handshake (:3578), and a redial whose handshake then fails, on a link still stalled or a server
	// slow to answer, counts there and dials again: so that count can pass one for a single
	// reconnect, and this one cannot. The row's wrap counts each reconnect nats.go reports done from
	// here on, which is where the row's count begins, and then calls the bus's as before.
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

	// nats.go reports each disconnect's error to the connection's DisconnectedErrCB, the bus's,
	// which logs only its class; the row's wrap hands the first one from here on, the frozen
	// write's, to the row and then calls the bus's as before.
	disconnected := make(chan error, 1)
	var firstDisconnect sync.Once
	reported := conn.DisconnectErrHandler()
	conn.SetDisconnectErrHandler(func(nc *natsgo.Conn, err error) {
		firstDisconnect.Do(func() { disconnected <- err })
		if reported != nil {
			reported(nc, err)
		}
	})
	thaw := link.HoldStalledWrite(t, conn)
	publishMergedPullRequest(t, publisher, numbers[2])
	// The read waits for nats.go's lock, which the frozen write holds, so it runs on a goroutine of
	// its own, through the shared wait's form for a helper, and the row waits for its answer.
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
	thaw()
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

// An intake's client writes with production's write deadline, IntakeWriteDeadline, 5 s: the value
// cmd/dispatch connects every intake's client with (bus.WithWriteDeadline), which the bus hands
// nats.go as the deadline of each write to the socket (FlusherTimeout). The frozen-write row above
// writes with it too, and reads it back from its holder's connection; this row pins production's
// value, and that a client connected with it, as cmd/dispatch connects an intake's, writes with it.
func TestAnIntakeClientWritesWithProductionsWriteDeadline(t *testing.T) {
	t.Parallel()
	if IntakeWriteDeadline != 5*time.Second {
		t.Errorf("IntakeWriteDeadline = %s, want production's 5s", IntakeWriteDeadline)
	}
	client := intakeTestClient(t, bus.WithName(intakeConnectionName), bus.WithWriteDeadline(IntakeWriteDeadline))
	if got := client.Connection().Opts.FlusherTimeout; got != IntakeWriteDeadline {
		t.Errorf("a client connected with bus.WithWriteDeadline(IntakeWriteDeadline) writes with a deadline of %s, want %s", got, IntakeWriteDeadline)
	}
}

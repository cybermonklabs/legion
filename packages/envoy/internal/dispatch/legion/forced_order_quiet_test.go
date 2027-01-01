//go:build odatrace && testhooks

package legion

import (
	"fmt"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, in signalHeld), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderQuietWaitsForAStoredMessageTheDurableHasNotCounted(t *testing.T) {
	m, stored, finish := signalHeld(t)
	if state, quiet := m.rig.quiet(); quiet {
		t.Fatalf("the rig is quiet while the stream holds the message it acknowledged at stream sequence %d and has not signalled the intake's durable of: %+v",
			stored, state)
	}
	finish()
}

//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, in signalHeld), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderJudgedOrWaitingWaitsForAStoredMessageTheDurableHasNotCounted(t *testing.T) {
	m, stored, finish := signalHeld(t)
	if read, judged := m.rig.judgedOrWaiting("INFRA"); judged {
		t.Fatalf("judgedOrWaiting answers that every message is judged or waiting on INFRA's runner while the stream holds the message it acknowledged at stream sequence %d and has not signalled the intake's durable of: %s",
			stored, read)
	}
	finish()
}

//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, in holdSignals), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderTheWindowOfAProjectPastTheCapWaitsForItsLastMessages(t *testing.T) {
	skipWithoutStreamSignal(t)
	read := startGoodReadPastTheCap(t)
	rig := read.rig
	read.publishPastCap(31)
	read.awaitWindow()
	signal, let := holdSignals(t, rig)
	read.publishPastCap(32)
	held := rig.storedSeq()
	read.publishPastCap(33)
	if reached := signal.Reached(t); reached.Seq != held {
		t.Fatalf("the hold parked the signal of stream sequence %d (%s), want %d, the sequence the stream acknowledged 32 at",
			reached.Seq, reached, held)
	}
	if state := rig.state(); state.pending != 0 || state.ackPending != 17 || state.parked != 1 || state.deliveredStream >= held ||
		len(rig.logRecords(heldLine)) != 1 {
		t.Fatalf("with the stream's signal of stream sequence %d held, the rig's state is %+v, want nothing pending, 17 messages waiting for an ack, 31 parked and gone back once, and nothing delivered through that sequence: the hold did not make the order",
			held, state)
	}
	if window, wanted := read.window(); wanted {
		t.Fatalf("the window read answers the window the test wants while the stream holds 32 and 33, which it acknowledged through stream sequence %d, unsignalled: %s",
			rig.storedSeq(), window)
	}
	let()
	read.awaitWindow()
	read.finish()
}

func signalHeld(t *testing.T) (m *readRuleModel, stored uint64, finish func()) {
	t.Helper()
	skipWithoutStreamSignal(t)
	m = newReadRuleModel(t, readRuleRow{seed: 29, steps: 1})
	m.settle()
	signal, let := holdSignals(t, m.rig)

	d, s := m.setting, m.setting.store
	events := m.commit(s, 1)
	m.record("%s commits %s and publishes it, its stream's signal of the durable held", d.name, span(s, events))
	m.publish(s, false, events...)
	reached := signal.Reached(t)
	state := m.rig.state()
	if reached.Seq != state.stored {
		t.Fatalf("the hold parked the signal of stream sequence %d (%s), want %d, the sequence the stream acknowledged the message at",
			reached.Seq, reached, state.stored)
	}
	if state.pending != 0 || state.ackPending != 0 || state.parked != 0 || state.busy || state.wakesHandled != state.wakesSent ||
		state.wakesWaiting != 0 || state.deliveredStream >= state.stored || state.acknowledgedStream >= state.stored {
		t.Fatalf("with the stream's signal of stream sequence %d held, the rig's state is %+v, want nothing pending, waiting for an ack, parked or in hand, every wake handled, and nothing delivered or acknowledged through that sequence: the hold did not make the order",
			state.stored, state)
	}

	finish = func() {
		t.Helper()
		let()
		m.settle()
		requireLastSeq(t, m.rig.database, "INFRA", int64(s.seq))
		if phase := JSONString([]byte(currentValues(t, m.rig.database, "INFRA")["INFRA-1/"+FieldPhase])); phase != s.phase {
			t.Fatalf("INFRA-1's phase is %q once the rig is quiet, want %q, s0's at %d", phase, s.phase, s.seq)
		}
		m.checkIdleCursor(0)
	}
	return m, state.stored, finish
}

const streamSignal = testnats.Point("stream.signal")

func skipWithoutStreamSignal(t *testing.T) {
	t.Helper()
	if ok, why := streamSignal.Exists(); !ok {
		t.Skipf("nats-server %s has no %s: %s", natsserver.VERSION, streamSignal, why)
	}
}

func holdSignals(t *testing.T, rig *intakeRig) (signal *testnats.Hold, let func()) {
	t.Helper()
	hooks := testnats.Hook(t)
	js, err := jetstream.New(rig.publisher.Connection())
	if err != nil {
		t.Fatalf("open JetStream on the rig's publisher: %v", err)
	}
	paused, err := js.PauseConsumer(testwait.Context(t), testnatsstream.NotificationsStream, envoybustest.DispatchLegionStateDurable, time.Now().Add(24*time.Hour))
	if err != nil || !paused.Paused {
		t.Fatalf("pause the intake's durable: %+v, %v", paused, err)
	}
	stored := rig.storedSeq()
	signal = hooks.Hold(streamSignal, testnats.Stream(testnatsstream.NotificationsStream), testnats.Subject(contracts.LegionStateSubject("infra")),
		testnats.Where(fmt.Sprintf("stream sequence after %d", stored), func(e testnats.Event) bool { return e.Seq > stored }))
	let = func() {
		t.Helper()
		resumed, err := js.ResumeConsumer(testwait.Context(t), testnatsstream.NotificationsStream, envoybustest.DispatchLegionStateDurable)
		if err != nil || resumed.Paused {
			t.Fatalf("resume the intake's durable: %+v, %v", resumed, err)
		}
		signal.Release()
	}
	return signal, let
}

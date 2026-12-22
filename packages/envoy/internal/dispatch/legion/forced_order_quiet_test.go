//go:build odatrace

// The forced-order regressions of the rig's waits for the durable to take each message the stream
// acknowledged (intakeRig.quiet with rigState.received, intakeRig.judgedOrWaiting, and the window
// read of goodReadPastTheCap): each holds the hooked nats-server where a message is stored and its
// publish acknowledged, and the stream has not signalled the intake's durable of it yet, the order
// nats-server's own scheduling gives only sometimes. packages/envoy/scripts/forced-order.sh runs
// them, on the nats-server the module links.

package legion

import (
	"fmt"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestForcedOrderQuietWaitsForAStoredMessageTheDurableHasNotCounted: the rig is not quiet while
// the stream holds a message of the rig's that it acknowledged and has not signalled the intake's
// durable of (signalHeld). In that window every count quiet reads but rigState.received says
// quiet.
//
// With the signal held it checks that quiet answers false, once, and then lets the step settle
// (signalHeld's finish). With rigState.received taken out of rigState.idle, quiet answers true
// while the signal is held, and the test fails there.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, in signalHeld), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderQuietWaitsForAStoredMessageTheDurableHasNotCounted(t *testing.T) {
	m, stored, finish := signalHeld(t)
	if state, quiet := m.rig.quiet(); quiet {
		t.Fatalf("the rig is quiet while the stream holds the message it acknowledged at stream sequence %d and has not signalled the intake's durable of: %+v",
			stored, state)
	}
	finish()
}

// TestForcedOrderJudgedOrWaitingWaitsForAStoredMessageTheDurableHasNotCounted: judgedOrWaiting
// does not answer that every message is judged or waiting while the stream holds a message of the
// rig's that it acknowledged and has not signalled the intake's durable of (signalHeld). In that
// window nothing is pending, nothing waits for an ack and nothing waits on the runner.
//
// With the signal held it checks that judgedOrWaiting answers false, once, and then lets the step
// settle (signalHeld's finish). With its delivered stream sequence's condition taken out,
// judgedOrWaiting answers true while the signal is held, and the test fails there.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, in signalHeld), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderJudgedOrWaitingWaitsForAStoredMessageTheDurableHasNotCounted(t *testing.T) {
	m, stored, finish := signalHeld(t)
	if read, judged := m.rig.judgedOrWaiting("INFRA"); judged {
		t.Fatalf("judgedOrWaiting answers that every message is judged or waiting on INFRA's runner while the stream holds the message it acknowledged at stream sequence %d and has not signalled the intake's durable of: %s",
			stored, read)
	}
	finish()
}

// TestForcedOrderTheWindowOfAProjectPastTheCapWaitsForItsLastMessages: the window read of
// TestAProjectPastTheCapDuringAGoodReadThatGoesQuietIsReadWithinTheMinute
// (goodReadPastTheCap.window) does not answer the window the test wants while the stream holds 32
// and 33, which it acknowledged and has not signalled the intake's durable of (holdSignals). In
// that window 31 has gone back holding the gap read and INFRA holds 17 messages, 16 on its runner
// and 31, so every count the read takes but the durable's delivered stream sequence says 32 and 33
// have joined 31's hold.
//
// With the signals held it checks that window answers false, once, and then lets them go and runs
// the scenario to its end as the test does. With window's judgedOrWaiting replaced by the count of
// messages pending, the read the test made before, window answers true while the signals are held,
// and the test fails there.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, in holdSignals), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderTheWindowOfAProjectPastTheCapWaitsForItsLastMessages(t *testing.T) {
	skipWithoutStreamSignal(t)
	read := startGoodReadPastTheCap(t)
	rig := read.rig
	// The control: with 31 alone past the cap, the window read answers the window the test wants.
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

// signalHeld runs the first step of seed 29's sequence of the read rule, A committing s0 11 and
// publishing it, with the stream's signal of that message to the intake's durable held
// (stream.signal), and returns once the publish is acknowledged and the signal held. It
// answers the model, the stream sequence the stream acknowledged the message at, and finish.
//
// nats-server acknowledges a publish before it signals the stream's consumers of the message, and
// a consumer counts the message as pending only at that signal (rigState.received), so with the
// signal held (holdSignals) the durable answers nothing pending, nothing waiting for its ack and
// nothing delivered past the message before, and the intake has nothing in hand. signalHeld checks
// that the rig's state is that window's.
//
// finish lets the signal go (holdSignals' let). The step then settles as the seeds' steps do: the
// message is applied, the cursor is at 11 with INFRA-1's phase s0's at 11, and checkIdleCursor
// passes. A test that calls signalHeld is not parallel, and it skips where the linked nats-server
// has no stream.signal.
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

// streamSignal is the hold point of a stream's signal of a stored message to its consumers.
const streamSignal = testnats.Point("stream.signal")

// skipWithoutStreamSignal skips t where the linked nats-server has no stream.signal.
func skipWithoutStreamSignal(t *testing.T) {
	t.Helper()
	if ok, why := streamSignal.Exists(); !ok {
		t.Skipf("nats-server %s has no %s: %s", natsserver.VERSION, streamSignal, why)
	}
}

// holdSignals pauses the intake's durable past the test's end and arms a hold on the stream's
// signal of INFRA's next message to the durable (stream.signal), and answers the hold and let. From
// then on the stream stores INFRA's messages and acknowledges their publishes while the durable
// counts none of them: the stream's loop that signals its consumers is parked on the first, and
// every later one waits behind it. The paused durable delivers nothing whatever wakes it, so the
// messages reach the intake only through the signals held.
//
// let resumes the durable and then releases the hold: a pause request changes the durable's
// configuration and wakes nothing, so the signal the release lets go is what wakes the durable, and
// a paused durable would go back to waiting. holdSignals installs the process's hook, so a test that
// calls it is not parallel.
func holdSignals(t *testing.T, rig *intakeRig) (signal *testnats.Hold, let func()) {
	t.Helper()
	hooks := testnats.Hook(t)
	js, err := jetstream.New(rig.publisher.Connection())
	if err != nil {
		t.Fatalf("open JetStream on the rig's publisher: %v", err)
	}
	// A day is past any deadline of the test, so the pause's own timer never ends it: let's resume
	// does, and nothing waits for the pause to pass.
	paused, err := js.PauseConsumer(testwait.Context(t), bus.Stream, bus.DispatchLegionStateDurable, time.Now().Add(24*time.Hour))
	if err != nil || !paused.Paused {
		t.Fatalf("pause the intake's durable: %+v, %v", paused, err)
	}
	// Only these tests hook the server in the package's forced-order run, one at a time, and only
	// the running one's account holds streams then, so the stream's name and the message's subject
	// pick its signal out. A consumer can deliver a stored message before that message's signal
	// runs, so the hold excludes every message the rig has already published.
	stored := rig.storedSeq()
	signal = hooks.Hold(streamSignal, testnats.Stream(bus.Stream), testnats.Subject(contracts.LegionStateSubject("infra")),
		testnats.Where(fmt.Sprintf("stream sequence after %d", stored), func(e testnats.Event) bool { return e.Seq > stored }))
	let = func() {
		t.Helper()
		resumed, err := js.ResumeConsumer(testwait.Context(t), bus.Stream, bus.DispatchLegionStateDurable)
		if err != nil || resumed.Paused {
			t.Fatalf("resume the intake's durable: %+v, %v", resumed, err)
		}
		signal.Release()
	}
	return signal, let
}

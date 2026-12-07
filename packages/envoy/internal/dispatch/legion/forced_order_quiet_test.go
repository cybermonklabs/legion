//go:build odatrace

// The forced-order regression of the rig's quiet (intakeRig.quiet, rigState.received): it holds
// the hooked nats-server where a message is stored and its publish acknowledged, and the stream
// has not signalled the intake's durable of it yet, the order nats-server's own scheduling gives
// only sometimes. packages/envoy/scripts/forced-order.sh runs it, on the nats-server the module
// links.

package legion

import (
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// TestForcedOrderQuietWaitsForAStoredMessageTheDurableHasNotCounted: the rig is not quiet while
// the stream holds a message of the rig's that it acknowledged and has not signalled the intake's
// durable of (testnats.ConsumerSignal). Seed 29 of the read rule
// (TestAnySequenceOfInputsAppliesNoOtherStoreCatchesUpHoldsNoMessageLongAndReadsOnceAMinute)
// failed in CI at its first message, the stream's first delivery: settle found the rig quiet, and
// checkIdleCursor then found that message delivered, not acknowledged and in the intake's hands.
// nats-server acknowledges a publish before it signals the stream's consumers of the message, and
// a consumer counts the message as pending only at that signal, so between the two the durable
// answers nothing pending, nothing waiting for its ack and nothing delivered past the message
// before, and the intake has nothing in hand: every count quiet read but rigState.received says
// quiet.
//
// The test runs that sequence's first step, A committing s0 11 and publishing it, with the
// stream's signal of that message held. It first pauses the durable past the test's end, so the
// durable delivers nothing whatever wakes it, and the message reaches the intake only through the
// signal the test holds. With the signal held and the publish acknowledged, it checks that the
// durable's counts are those of the window, and that quiet answers false, once. It then resumes
// the durable and releases the signal, and the step settles as the seeds' steps do: the message is
// applied, the cursor is at 11 with INFRA-1's phase s0's at 11, and checkIdleCursor passes.
//
// With rigState.received taken out of rigState.idle, quiet answers true while the signal is held,
// and the test fails there.
func TestForcedOrderQuietWaitsForAStoredMessageTheDurableHasNotCounted(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook), a process-wide
	// CompareAndSwap that refuses a second test hooking the server at once.
	if ok, why := testnats.ConsumerSignal.Exists(); !ok {
		t.Skipf("nats-server %s has no %s: %s", natsserver.VERSION, testnats.ConsumerSignal, why)
	}
	m := newReadRuleModel(t, readRuleRow{seed: 29, steps: 1})
	m.settle()
	hooks := testnats.Hook(t)
	js, err := jetstream.New(m.rig.publisher.Connection())
	if err != nil {
		t.Fatalf("open JetStream on the rig's publisher: %v", err)
	}
	// A day is past any deadline of the test, so the pause's own timer never ends it: the resume
	// below does, and nothing waits for the pause to pass.
	paused, err := js.PauseConsumer(t.Context(), bus.Stream, bus.DispatchLegionStateDurable, time.Now().Add(24*time.Hour))
	if err != nil || !paused.Paused {
		t.Fatalf("pause the intake's durable: %+v, %v", paused, err)
	}
	// Only this test hooks the server in the package's forced-order run, and only its account holds
	// streams then, so the stream's name and the message's subject pick its signal out.
	signal := hooks.Hold(testnats.ConsumerSignal, testnats.Stream(bus.Stream), testnats.Subject(contracts.LegionStateSubject("infra")))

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
	if state, quiet := m.rig.quiet(); quiet {
		t.Fatalf("the rig is quiet while the stream holds the message it acknowledged at stream sequence %d and has not signalled the intake's durable of: %+v",
			state.stored, state)
	}

	// The resume comes first: a pause request changes the durable's configuration and wakes
	// nothing, so the signal the release lets go is what wakes the durable, and a paused durable
	// would go back to waiting.
	resumed, err := js.ResumeConsumer(t.Context(), bus.Stream, bus.DispatchLegionStateDurable)
	if err != nil || resumed.Paused {
		t.Fatalf("resume the intake's durable: %+v, %v", resumed, err)
	}
	signal.Release()
	m.settle()
	requireLastSeq(t, m.rig.database, "INFRA", int64(s.seq))
	if phase := JSONString([]byte(currentValues(t, m.rig.database, "INFRA")["INFRA-1/"+FieldPhase])); phase != s.phase {
		t.Fatalf("INFRA-1's phase is %q once the rig is quiet, want %q, s0's at %d", phase, s.phase, s.seq)
	}
	m.checkIdleCursor(0)
}

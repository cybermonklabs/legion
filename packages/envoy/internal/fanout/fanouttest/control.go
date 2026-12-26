//go:build unix

package fanouttest

import (
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// LiftControlByteLimit takes ENVOY_CONTROL's byte limit away as the operators ops, as an operator
// gives the full stream room: it takes writes again and keeps every message it held.
func LiftControlByteLimit(t testing.TB, ops Operators) {
	t.Helper()
	config := configOf(t, ops, topology.ControlStream)
	config["max_bytes"] = json.RawMessage("-1")
	apiRequest(t, ops.Conn(topology.ControlStream), "$JS.API.STREAM.UPDATE."+topology.ControlStream, config)
}

// AgeOutControl takes from ENVOY_CONTROL by age every message it stored by the time
// ENVOY_NOTIFICATIONS stored its message at seq-1, reading and configuring both as the operators
// ops. ENVOY_CONTROL's age is below ENVOY_NOTIFICATIONS', so by the time age takes
// ENVOY_NOTIFICATIONS' messages below seq (AgeOut) it has taken ENVOY_CONTROL's older ones, the
// copies of those messages' passes among them; a copy left past the pass it copies stops partition
// 0's next owner at a broken lead. It shortens ENVOY_CONTROL's age, and its duplicate window with
// it, to between the ages of ENVOY_NOTIFICATIONS' messages at seq-1 and at seq, as AgeOut does,
// waits until the stream, read at its leader, holds no message stored by the time of the one at
// seq-1, and gives the stream its age and window back. The test calls it before AgeOut, while
// ENVOY_NOTIFICATIONS holds both messages; it stored the one at seq AgeGap or more after the one at
// seq-1 (AwaitAgeGap), and stores nothing on ENVOY_CONTROL from the one at seq-1 on until it
// returns.
func AgeOutControl(t testing.TB, ops Operators, seq uint64) {
	t.Helper()
	ctx := testnats.Context(t)
	notifications := ops.Leader(bus.Stream)
	taken, err := notifications.MessageAt(ctx, bus.Stream, seq-1)
	if err != nil {
		t.Fatalf("read %s's message at %d at its leader: %v", bus.Stream, seq-1, err)
	}
	kept, err := notifications.MessageAt(ctx, bus.Stream, seq)
	if err != nil {
		t.Fatalf("read %s's message at %d at its leader: %v", bus.Stream, seq, err)
	}
	leader := ops.Leader(topology.ControlStream)
	declared := configOf(t, ops, topology.ControlStream)
	short := maps.Clone(declared)
	age := time.Since(kept.Time) + AgeGap/2
	short["max_age"] = nanoseconds(age)
	short["duplicate_window"] = nanoseconds(age)
	apiRequest(t, ops.Conn(topology.ControlStream), "$JS.API.STREAM.UPDATE."+topology.ControlStream, short)
	testwait.Until(t, "age to take "+topology.ControlStream+"'s messages stored by "+bus.Stream+"'s at "+strconv.FormatUint(seq-1, 10), func() (uint64, bool) {
		status, err := leader.StreamStatus(ctx, topology.ControlStream, "")
		if err != nil {
			t.Fatalf("read %s at its leader: %v", topology.ControlStream, err)
		}
		if status.FirstSequence > status.LastSequence {
			return status.FirstSequence, true
		}
		first, err := leader.MessageAt(ctx, topology.ControlStream, status.FirstSequence)
		switch {
		case errors.Is(err, bus.ErrNoMessage):
			return status.FirstSequence, false
		case err != nil:
			t.Fatalf("read %s's first message at %d at its leader: %v", topology.ControlStream, status.FirstSequence, err)
		}
		return status.FirstSequence, first.Time.After(taken.Time)
	})
	apiRequest(t, ops.Conn(topology.ControlStream), "$JS.API.STREAM.UPDATE."+topology.ControlStream, declared)
}

package legion

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// stateAckLines is each envoy.durable_ack line lines holds for the state durable's message at seq,
// in the order written, as "<subject_family> <outcome> <delivery_count>".
func stateAckLines(t *testing.T, lines *eventlinetest.Lines, seq uint64) []string {
	t.Helper()
	var got []string
	for _, entry := range lines.Entries(t) {
		if entry["event"] == "envoy.durable_ack" && entry["durable"] == bus.DispatchLegionStateDurable && entry["stream_seq"] == float64(seq) {
			got = append(got, fmt.Sprintf("%v %v %v", entry["subject_family"], entry["outcome"], entry["delivery_count"]))
		}
	}
	return got
}

// awaitStateAckLines waits for the lines of the state durable's message at seq (stateAckLines) to
// be want, and fails naming the lines there are when they never come to it: a line is written once
// its answer is sent, so the server can have taken the answer a moment before.
func awaitStateAckLines(t *testing.T, lines *eventlinetest.Lines, seq uint64, want []string) {
	t.Helper()
	var got []string
	testwait.Until(t, fmt.Sprintf("the lines of the state message at %d to be %q", seq, want), func() (string, bool) {
		got = stateAckLines(t, lines, seq)
		return fmt.Sprintf("%q", got), slices.Equal(got, want)
	})
}

// A message that went back to the stream stateMaxHolds times holding its project's owed read is
// acknowledged at its next delivery, and that acknowledgement gives the message up: it writes a
// give_up line and no ack line, after the nak line of each hand-back. INFRA's daemon refuses every
// read after its good starting read, as in TestAHeldReadThatKeepsFailingLetsItsMessageGoAfterTenHandBacks.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAMessageLetGoAfterItsHoldsWritesAGiveUpLine(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	daemon.refuses(http.StatusServiceUnavailable)
	rig.clock.jumps(ReadRetryAfter - holdAtLeast)
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "merging")))
	holder := rig.lastStreamSeq()
	var info *natsgo.ConsumerInfo
	if !rig.runUntil(func() bool {
		info = rig.consumerInfo()
		return info.AckFloor.Stream >= holder && info.NumAckPending == 0 && info.NumPending == 0
	}, stateMaxHolds*holdAtLeast, time.Minute) {
		t.Fatalf("the message that holds INFRA's read is not acknowledged after %d hand-backs: %+v", len(rig.logRecords(heldLine)), info)
	}

	var want []string
	for delivery := range stateMaxHolds {
		want = append(want, fmt.Sprintf("legion nak %d", delivery+1))
	}
	want = append(want, fmt.Sprintf("legion give_up %d", stateMaxHolds+1))
	awaitStateAckLines(t, lines, holder, want)
}

// A message whose hold of its project's owed read a write of the project's Legion setting ended is
// acknowledged unapplied at its next delivery: the write supersedes it, so its acknowledgement
// writes an ack line, after the nak line of its one hand-back, and no give_up line. The setting
// names a second URL that serves INFRA's own store, as in
// TestAHeldMessageOfTheStoreASettingNamedBeforeWritesNothingWhenTheNewURLServesThatStore.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAMessageAWriteOfTheSettingReleasedWritesAnAckLine(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	daemon.stalls(func() { rig.clock.advance(RequestTimeout) })
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "merging")))
	holder := rig.lastStreamSeq()
	rig.waitFor(time.Minute, func() bool { return rig.handBacksOf()[holder] >= 1 }, func() string {
		return fmt.Sprintf("the gap's message never went back to the stream holding INFRA's read: %v", rig.logRecords(heldLine))
	})

	relocated := newFakeDaemon(t, daemonState("INFRA", 13, inPhase("implementing")))
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", relocated.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("point INFRA at the URL its daemon moved to: %v", err)
	}
	rig.wakeUp()
	if !rig.runUntil(rig.finishedThrough(holder), holdAtLeast, time.Minute) {
		t.Fatalf("the held message is not finished a minute after the write: %+v", rig.consumerInfo())
	}
	if released := rig.awaitLogRecords(writeReleasedLine, 1); len(released) != 1 || released[0]["streamSeq"] != float64(holder) {
		t.Fatalf("the releases logged = %v, want one naming the held message at %d", released, holder)
	}
	awaitStateAckLines(t, lines, holder, []string{"legion nak 1", "legion ack 2"})
}

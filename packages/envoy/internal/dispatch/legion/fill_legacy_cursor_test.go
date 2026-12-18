package legion

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// This file holds the fill's tests of a legacy cursor, one with no stream position, whose backlog
// and restored run the stream holds, and of messages of the run before the cursor's below its
// stream position.

// TestALegacyCursorFillsItsRetainedBacklogBeforeAnOwedRead: a first-upgrade cursor has no
// stream position, but its more-than-cap retained transitions must not become one snapshot.
func TestALegacyCursorFillsItsRetainedBacklogBeforeAnOwedRead(t *testing.T) {
	t.Parallel()
	rig, _, want := busProjectAt11(t, 41)
	rig.stop()
	want = append(want, rig.publishMoves(12, 41)...)
	if _, err := rig.database.Pool.Exec(t.Context(), `update legion_event_cursors
		set stream_seq = null, stream_subject = null, read_reasons = '{gap}' where project = 'INFRA'`); err != nil {
		t.Fatal(err)
	}
	rig.start()
	if !rig.runUntil(rig.acknowledgedAll, 2*ReadRetryAfter, 30*time.Second) {
		t.Fatal("legacy backlog never acknowledged")
	}
	rig.drained("INFRA")
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("legacy cursor rows = %v, want %v", got, want)
	}
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 1 {
		t.Errorf("legacy cursor reads = %v, want the starting read alone", reads)
	}
	requireCaughtUp(t, rig.database, 41)
}

// TestALegacyCursorAnchorsItsRestoredRunBeforeTakingHigherRetainedSequences: the old run's
// 51..200 remain retained after the same store was restored to run B at 50. Only B's 51..80
// belong after the restored cursor; the durable's later replay of A must not apply A's 81..200.
func TestALegacyCursorAnchorsItsRestoredRunBeforeTakingHigherRetainedSequences(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 50, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	rig.stop()
	want := storedRows(t, rig.database, "INFRA")
	rig.publishMoves(51, 200)
	for seq := 51; seq <= 80; seq++ {
		phase := fmt.Sprintf("restored %d", seq)
		rig.publishMessage("INFRA", map[string]any{"project": "INFRA", "stateId": rigStateID,
			"run": otherRun, "firstSeq": seq, "seq": seq, "at": time.Now().UTC(),
			"events": []map[string]any{change(seq, "INFRA-1", moved("phase", phase))}})
		want = append(want, fmt.Sprintf("INFRA-1/phase=%q", phase))
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `update legion_event_cursors set run = $1,
		stream_seq = null, stream_subject = null, read_reasons = '{gap}' where project = 'INFRA'`, otherRun); err != nil {
		t.Fatal(err)
	}
	rig.start()
	if !rig.runUntil(rig.acknowledgedAll, 2*ReadRetryAfter, 30*time.Second) {
		t.Fatal("restored-run backlog never acknowledged")
	}
	rig.drained("INFRA")
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("restored rows = %v, want %v", got, want)
	}
	requireCaughtUp(t, rig.database, 80)
}

// TestAPredecessorRunPastTheCapBelowTheStreamPositionHoldsNoRead: a bootstrap fill left INFRA's
// cursor at 80 of a restored run, at a stream position past 40 messages of the run before it that
// the stream still holds. Behind INFRA's held runner, 16 of those messages wait on the runner and
// the rest pass the cap. Each one beside the runner is finished as the runner finishes it: none owes
// a read or goes back to the stream, and none is applied.
func TestAPredecessorRunPastTheCapBelowTheStreamPositionHoldsNoRead(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 50, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	rig.settled()
	want := storedRows(t, rig.database, "INFRA")
	info, err := rig.publisher.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	position := int64(info.State.LastSeq) + 40
	if _, err := rig.database.Pool.Exec(t.Context(), `update legion_event_cursors set run = $1, last_seq = 80,
		stream_seq = $2, stream_subject = $3, read_reasons = '{}' where project = 'INFRA'`, otherRun, position, infraLane); err != nil {
		t.Fatal(err)
	}
	letRunner := rig.holdRunner("INFRA")
	rig.publishMoves(81, 120)
	rig.waitFor(20*time.Second, func() bool {
		_, judged := rig.judgedOrWaiting("INFRA")
		return judged && rig.waitingOn("INFRA") == stateMaxWaiting
	}, func() string {
		read, _ := rig.judgedOrWaiting("INFRA")
		return "control: the run before the cursor's has not passed the cap behind INFRA's held runner: " + read
	})
	if holds := rig.logRecords(heldLine); len(holds) != 0 {
		t.Errorf("messages of the run before the cursor's went back to the stream holding a read: %v", holds)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.readOwed || c.readHolder != nil {
		t.Errorf("INFRA's cursor is %s beside its held runner, want it owing nothing with no holder", c)
	}
	letRunner()
	if !rig.runUntil(rig.acknowledgedAll, 2*ReadRetryAfter, 30*time.Second) {
		t.Fatal("the run before the cursor's never acknowledged")
	}
	rig.drained("INFRA")
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's rows are %v, want %v: no message of the run before the cursor's applied", got, want)
	}
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 1 {
		t.Errorf("INFRA's whole reads are %v, want the starting read alone", reads)
	}
	requireCaughtUp(t, rig.database, 80)
}

// TestAPredecessorRunHolderBelowTheStreamPositionMakesItsHeldRead: INFRA's cursor owes the gap read,
// and the message that holds it is of the run before the cursor's, below the cursor's stream
// position, as a message judged beside the runner before the position passed it leaves it. Its
// delivery is never applied, but it still makes the read it holds: the fill made first finds
// nothing past the position and takes the gap read out with its holder, so no snapshot is read.
func TestAPredecessorRunHolderBelowTheStreamPositionMakesItsHeldRead(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 50, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	rig.stop()
	want := storedRows(t, rig.database, "INFRA")
	rig.publishMove(200)
	holder := int64(rig.storedSeq())
	if _, err := rig.database.Pool.Exec(t.Context(), `update legion_event_cursors set run = $1, last_seq = 80,
		stream_seq = $2, stream_subject = $3, read_reasons = '{gap}', read_holder = $2, read_holds = 1
		where project = 'INFRA'`, otherRun, holder, infraLane); err != nil {
		t.Fatal(err)
	}
	rig.start()
	if !rig.runUntil(rig.acknowledgedAll, 2*ReadRetryAfter, 30*time.Second) {
		t.Fatal("the holder of the run before the cursor's never acknowledged")
	}
	rig.drained("INFRA")
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's rows are %v, want %v: the holder of the run before the cursor's not applied", got, want)
	}
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 1 {
		t.Errorf("INFRA's whole reads are %v, want the starting read alone", reads)
	}
	requireCaughtUp(t, rig.database, 80)
}

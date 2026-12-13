package legion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	natsserver "github.com/nats-io/nats-server/v2/server"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// infraLane is the state lane the rig publishes INFRA's messages on (publishMessage).
var infraLane = contracts.LegionStateSubject("infra")

// streamPositionOf is project's cursor's stream position and the lane beside it (stream_seq,
// stream_subject), each nil for none.
func streamPositionOf(t *testing.T, database *store.Store, project string) (*int64, *string) {
	t.Helper()
	var seq *int64
	var lane *string
	if err := database.Pool.QueryRow(t.Context(), `
		select stream_seq, stream_subject from legion_event_cursors where project = $1
	`, project).Scan(&seq, &lane); err != nil {
		t.Fatalf("read where %s's cursor stands in the stream: %v", project, err)
	}
	return seq, lane
}

// fillLinesOf is every fill line (fillLine) the rig's intakes logged of project, in order.
func (r *intakeRig) fillLinesOf(project string) []map[string]any {
	return slices.DeleteFunc(r.logRecords(fillLine), func(line map[string]any) bool { return line["project"] != project })
}

// requireFilledLast fails unless the last fill line the rig logged of INFRA says the fill took every
// message the stream holds past the cursor.
func (r *intakeRig) requireFilledLast() {
	r.t.Helper()
	if fills := r.fillLinesOf("INFRA"); len(fills) == 0 || fills[len(fills)-1]["result"] != fillFilled.String() {
		r.t.Errorf("INFRA's fill lines are %v, want the last one filled", fills)
	}
}

// awaitPastTheCap waits for every message of the rig's to be delivered, each the durable has not
// acknowledged waiting on INFRA's runner or parked (judgedOrWaiting), and for one past the cap to
// have been acknowledged beside the runner (crowdedLine): the burst has passed the cap.
func (r *intakeRig) awaitPastTheCap() {
	r.t.Helper()
	r.waitFor(20*time.Second, func() bool {
		_, judged := r.judgedOrWaiting("INFRA")
		return judged && len(r.logRecords(crowdedLine)) >= 1
	}, func() string {
		read, _ := r.judgedOrWaiting("INFRA")
		return fmt.Sprintf("control: the burst has not passed the cap behind INFRA's held runner: %s, %d messages acknowledged beside it",
			read, len(r.logRecords(crowdedLine)))
	})
}

// requireCaughtUp fails unless INFRA's cursor stands at seq owing nothing, with no holder.
func requireCaughtUp(t *testing.T, database *store.Store, seq int64) {
	t.Helper()
	if c := cursorOf(t, database, "INFRA"); c.lastSeq == nil || *c.lastSeq != seq || c.readOwed || c.readHolder != nil {
		t.Errorf("INFRA's cursor is %s, want it at %d with nothing owed and no holder", c, seq)
	}
}

// publishGhostOnTheLane publishes, on INFRA's lane, a state message of GHOST, a key that is no
// Dispatch project, at seq in the rig's store and run: one a fill of INFRA's cursor reads and skips.
func (r *intakeRig) publishGhostOnTheLane(seq int) {
	r.t.Helper()
	r.publishMessage("INFRA", map[string]any{"project": "GHOST", "run": rigRun, "stateId": rigStateID, "firstSeq": seq, "seq": seq,
		"at": time.Now().UTC().Format("2006-01-02T15:04:05.000000Z"), "events": []map[string]any{change(seq, "GHOST-1", moved("phase", "testing"))}})
}

// busProjectAt11 opens a rig whose INFRA has no address and whose daemon answers the snapshot
// request: its move at 11 makes the starting read, at 10, and is applied after it. The daemon then
// answers each request with a state at answerSeq, and the intake's clock moves past the starting
// read's minute, so a message past the cap that holds a read goes back for holdAtLeast. Each stop of
// its intakes gives the handlers still running up at once (intakeRig.stopBudget), so a stop with
// INFRA's runner held does not wait out production's budget. It answers the rig, the responder and
// the rows stored by then.
func busProjectAt11(t *testing.T, answerSeq int) (*intakeRig, *snapshotDaemons, []string) {
	t.Helper()
	rig := newIntakeRig(t)
	rig.acceptBound = 20 * time.Second
	rig.stopBudget = -1
	seedProject(t, rig.database, "INFRA")
	daemons := rig.snapshotDaemons()
	daemons.answer("INFRA", wholeAnswer(t, daemonState("INFRA", 10, planning("INFRA")), 10, 1))
	rig.start()
	rig.publishMove(11)
	rig.settled()
	requireWholeRead(t, rig.awaitWholeReadsOf("INFRA", 1)[0], ReadReasonStart, true)
	daemons.answer("INFRA", wholeAnswer(t, daemonState("INFRA", answerSeq, inPhase(fmt.Sprintf("move %d", answerSeq))), answerSeq, 1))
	rig.clock.advance(ReadRetryAfter + time.Second)
	return rig, daemons, storedRows(t, rig.database, "INFRA")
}

// TestABurstPastTheCapWithNoReadInFlightLosesNoMove: a burst of a project's moves past the cap, with
// no read in flight, is applied in its order, each move its own change, with no whole read. INFRA
// has no address, and its move at 11 made its starting read (busProjectAt11). Work the test queues
// holds INFRA's runner (holdRunner), so the runner falls behind as a busy one does, while INFRA
// publishes 30 moves back to back, 12 to 41: 16 wait on the runner, and the rest pass the cap, the
// first holding a gap read and the others acknowledged beside the runner (crowdedLine). The runner
// is let go. Every move is in the stored history in order, INFRA's daemon was asked for the
// starting read alone, the last fill line says the stream filled the cursor, and the cursor stands
// at 41 owing nothing. Without the fill, the moves past the cap would have left a gap read owed,
// whose snapshot records their last value alone.
func TestABurstPastTheCapWithNoReadInFlightLosesNoMove(t *testing.T) {
	t.Parallel()
	rig, daemons, want := busProjectAt11(t, 41)

	letRunner := rig.holdRunner("INFRA")
	want = append(want, rig.publishMoves(12, 41)...)
	rig.awaitPastTheCap()
	letRunner()
	if !rig.runUntil(func() bool {
		return rig.acknowledgedAll() && lastSeqOf(t, rig, "INFRA") == 41
	}, 3*holdAtLeast, 30*time.Second) {
		t.Fatalf("INFRA's cursor is %s and the durable is %+v: the burst was never taken", cursorOf(t, rig.database, "INFRA"), rig.consumerInfo())
	}
	rig.drained("INFRA")

	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
	}
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 1 {
		t.Errorf("INFRA's whole reads are %v, want the starting read alone", reads)
	}
	if requests := daemons.requestsOf("INFRA"); len(requests) != 1 {
		t.Errorf("INFRA's daemon was asked %d times, want the starting read's request alone", len(requests))
	}
	rig.requireFilledLast()
	var pastCap float64
	for _, line := range rig.fillLinesOf("INFRA") {
		count, ok := line["pastCap"].(float64)
		if !ok {
			t.Errorf("INFRA's fill line has no pastCap count: %v", line)
		}
		pastCap += count
	}
	if pastCap <= 0 || pastCap > 30 {
		t.Errorf("INFRA's fills count %v messages past the cap, want above 0 and at most the 30 published", pastCap)
	}
	requireCaughtUp(t, rig.database, 41)
}

// TestABacklogPastTheCapAtATakeOverOfATypedAddressLosesNoMove: a backlog past the cap that a
// take-over replays, for a project whose address is typed, is applied in its order, and the address
// retires at its read with no gap read. INFRA's address is typed and read at 10 while its daemon
// answers no snapshot request, and the intake stops. INFRA's daemon makes 30 moves, 11 to 40, while
// no intake runs, and takes the release that answers the request, whole at 40. The test locks
// INFRA's cursor row, so the take-over's replay waits on it and piles up as it does behind a slow
// database: 16 moves wait on the runner and the rest wait beside it, past the cap. The lock goes,
// and the rig runs, its clock moving to each hand-back it parks, two minutes at the most. Every
// move is in the stored history in order, the address retired, INFRA's whole reads are the starting
// read and the address read, the take-over's, which a hold of a read past the cap defers to that
// message, or a cut, and the cursor stands at 40 owing nothing. Without the fill, the moves past the
// cap would have been acknowledged unapplied and a gap read owed, whose snapshot records their last
// value alone.
func TestABacklogPastTheCapAtATakeOverOfATypedAddressLosesNoMove(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedTypedProject(t, rig.database, "INFRA", daemon.URL)
	daemons := rig.snapshotDaemons()
	rig.start()
	rig.awaitStartingRead("INFRA")
	read := storedRows(t, rig.database, "INFRA")
	rig.stop()

	want := append(slices.Clone(read), rig.publishMoves(11, 40)...)
	daemons.answer("INFRA", wholeAnswer(t, daemonState("INFRA", 40, inPhase("move 40")), 40, 1))
	rig.acceptBound = 20 * time.Second
	lock, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("open the transaction that holds INFRA's cursor: %v", err)
	}
	t.Cleanup(func() { _ = lock.Rollback(context.Background()) })
	if _, err := lock.Exec(t.Context(), `select 1 from legion_event_cursors where project = 'INFRA' for update`); err != nil {
		t.Fatalf("hold INFRA's cursor: %v", err)
	}
	rig.start()
	last := rig.lastStreamSeq()
	rig.waitFor(20*time.Second, func() bool {
		return rig.consumerInfo().Delivered.Stream >= last && rig.waitingOn("INFRA") == stateMaxWaiting
	}, func() string {
		return fmt.Sprintf("control: %d of INFRA's messages wait on its runner and the durable is %+v, want %d waiting and the backlog delivered",
			rig.waitingOn("INFRA"), rig.consumerInfo(), stateMaxWaiting)
	})
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatalf("let INFRA's cursor go: %v", err)
	}
	if !rig.runUntil(func() bool {
		c := cursorOf(t, rig.database, "INFRA")
		return rig.acknowledgedAll() && retiredAt(t, rig.database, "INFRA") != nil && c.lastSeq != nil && *c.lastSeq == 40 && !c.readOwed
	}, 2*ReadRetryAfter, 60*time.Second) {
		t.Fatalf("INFRA's cursor is %s, its address retired at %v and the durable is %+v: the backlog was never taken whole",
			cursorOf(t, rig.database, "INFRA"), retiredAt(t, rig.database, "INFRA"), rig.consumerInfo())
	}
	rig.drained("INFRA")

	if crowded := rig.logRecords(crowdedLine); len(crowded) == 0 {
		t.Errorf("control: no message of the backlog passed the cap")
	}
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
	}
	if reasons := rig.wholeReadReasons("INFRA"); !slices.Equal(reasons, []string{ReadReasonStart, ReadReasonAddress}) {
		t.Errorf("INFRA's whole reads are %v, want the starting read and the address read alone", reasons)
	}
	requireCaughtUp(t, rig.database, 40)
}

// TestAGapTheStreamDoesNotHoldStopsTheFillAndIsReadWhole: a fill takes the messages the stream
// holds up to a gap it does not hold, and stops there; the gap read is then made, and records its
// snapshot; and a fill that finds the cursor where the last one stopped reads the stream no more.
// INFRA is read at 10. Work the test queues holds INFRA's runner while INFRA's lane carries 11, 12,
// a state message of GHOST, and 14: 13 never reaches the stream. A fill of INFRA's cursor from its
// lane takes 11 and 12, skips GHOST's message, stops at 14, answers fillGap and logs so. The runner
// is let go: 14 calls for the gap read, its own fill finding the cursor where the last one stopped,
// with no read of the stream and so no line, and the read records INFRA's daemon's state at 15.
// INFRA-1's phase history is the starting read's, 11's and 12's moves, and the read's move 15. A
// fill that read the stream again would have skipped GHOST's message once more and logged it.
func TestAGapTheStreamDoesNotHoldStopsTheFillAndIsReadWhole(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	want := storedRows(t, rig.database, "INFRA")
	daemon.serves(daemonState("INFRA", 15, inPhase("move 15")))

	letRunner := rig.holdRunner("INFRA")
	want = append(want, rig.publishMoves(11, 12)...)
	rig.publishGhostOnTheLane(13)
	rig.publishMove(14)
	awaitWaiting(t, rig, "INFRA", 3)
	if result, err := rig.intake.fill(t.Context(), nil, "INFRA", infraLane, 0); err != nil || result != fillGap {
		t.Fatalf("the fill of INFRA's cursor came to %s, %v, want a gap the stream does not hold", result, err)
	}
	requireLastSeq(t, rig.database, "INFRA", 12)
	if fills := rig.fillLinesOf("INFRA"); len(fills) != 1 || fills[0]["taken"] != float64(2) || fills[0]["skipped"] != float64(1) ||
		fills[0]["result"] != fillGap.String() || fills[0]["subject"] != infraLane {
		t.Errorf("INFRA's fill lines are %v, want one on its lane that took 2, skipped 1 and stopped at the gap", fills)
	}
	letRunner()
	rig.settled()

	reads := wholeReadsOf(t, rig.database, "INFRA")
	if len(reads) != 2 {
		t.Fatalf("INFRA's whole reads are %v, want the starting read and the gap read", reads)
	}
	requireWholeRead(t, reads[1], ReadReasonGap, true)
	want = append(want, `INFRA-1/phase="move 14"`, `INFRA-1/phase="move 15"`)
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
	}
	if fills := rig.fillLinesOf("INFRA"); len(fills) != 1 {
		t.Errorf("INFRA's fill lines are %v, want the first alone: 14's fill found the cursor where the gap stood", fills)
	}
	requireCaughtUp(t, rig.database, 15)
}

// TestAFillSkipsAnotherProjectsMessagesAndSnapshotPartsOnTheLane: a fill takes the project's state
// messages from its lane and skips every other message stored there: another key's state message
// and a part of a snapshot answer, which shares the lane. INFRA is read at 10. Work the test queues
// holds INFRA's runner while INFRA's lane carries 11 and 12, a state message of GHOST, a part 0 of
// an answer no read waits for, and 13 and 14. A fill of INFRA's cursor from its lane takes the four
// moves in order, skips the two others, and logs it; once the runner is let go, every message is
// acknowledged and the history is unchanged, with no read beyond the starting read.
func TestAFillSkipsAnotherProjectsMessagesAndSnapshotPartsOnTheLane(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	want := storedRows(t, rig.database, "INFRA")

	letRunner := rig.holdRunner("INFRA")
	want = append(want, rig.publishMoves(11, 12)...)
	rig.publishGhostOnTheLane(13)
	rig.mustPublishSnapshot("INFRA", partZero(snapshotRequestSeen{project: "INFRA", id: uuid.NewString()}, rigRun))
	want = append(want, rig.publishMoves(13, 14)...)
	awaitWaiting(t, rig, "INFRA", 4)
	if result, err := rig.intake.fill(t.Context(), nil, "INFRA", infraLane, 0); err != nil || result != fillFilled {
		t.Fatalf("the fill of INFRA's cursor came to %s, %v, want it filled", result, err)
	}
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows after the fill are\n%v\nwant\n%v", got, want)
	}
	if fills := rig.fillLinesOf("INFRA"); len(fills) != 1 || fills[0]["taken"] != float64(4) || fills[0]["skipped"] != float64(2) ||
		fills[0]["result"] != fillFilled.String() {
		t.Errorf("INFRA's fill lines are %v, want one that took the 4 moves, skipped the 2 others and filled", fills)
	}
	letRunner()
	rig.settled()
	rig.drained("INFRA")
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
	}
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 1 {
		t.Errorf("INFRA's whole reads are %v, want the starting read alone", reads)
	}
	requireCaughtUp(t, rig.database, 14)
}

// TestATakeOverAfterAStopBeforeTheFillRanFillsTheOwedGapReadFromTheStream: a gap read that messages
// past the cap left owed, whose fill a stop dropped before it ran, is filled from the stream once
// it is due, and no daemon is read. INFRA has no address and was read at 10 (busProjectAt11). Work
// the test queues holds INFRA's runner while INFRA publishes 20 moves, 12 to 31: 16 wait on the
// runner and the rest pass the cap, the first holding the gap read, and the fill they queue waits
// behind the held runner. The intake stops: the cursor stands at 11 owing the gap read, no fill has
// run, and a second intake takes the durable over, the read due. The replay applies the moves in
// their order, the gap read is filled from the stream rather than made, every move is in the
// stored history in order, INFRA's daemon was asked for the starting read alone, and the cursor
// stands at 31 owing nothing.
func TestATakeOverAfterAStopBeforeTheFillRanFillsTheOwedGapReadFromTheStream(t *testing.T) {
	t.Parallel()
	rig, daemons, want := busProjectAt11(t, 31)

	letRunner := rig.holdRunner("INFRA")
	want = append(want, rig.publishMoves(12, 31)...)
	rig.awaitPastTheCap()
	rig.waitFor(20*time.Second, func() bool { return len(rig.logRecords(heldLine)) >= 1 }, func() string {
		return "control: the first move past the cap did not go back holding the gap read"
	})
	if c := cursorOf(t, rig.database, "INFRA"); c.lastSeq == nil || *c.lastSeq != 11 || !slices.Equal(c.readReasons, []string{ReadReasonGap}) ||
		c.readHolder == nil {
		t.Fatalf("control: INFRA's cursor before the stop is %s, want it at 11 owing the gap read, held", c)
	}
	rig.stop()
	letRunner()
	if fills := rig.fillLinesOf("INFRA"); len(fills) != 0 {
		t.Fatalf("control: a fill ran before the stop: %v", fills)
	}

	rig.start()
	if !rig.runUntil(func() bool {
		c := cursorOf(t, rig.database, "INFRA")
		return rig.acknowledgedAll() && c.lastSeq != nil && *c.lastSeq == 31 && !c.readOwed
	}, 3*holdAtLeast, 30*time.Second) {
		t.Fatalf("INFRA's cursor is %s and the durable is %+v: the moves past the cap were never taken", cursorOf(t, rig.database, "INFRA"), rig.consumerInfo())
	}
	rig.drained("INFRA")

	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
	}
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 1 {
		t.Errorf("INFRA's whole reads are %v, want the starting read alone", reads)
	}
	if requests := daemons.requestsOf("INFRA"); len(requests) != 1 {
		t.Errorf("INFRA's daemon was asked %d times, want the starting read's request alone", len(requests))
	}
	rig.requireFilledLast()
	requireCaughtUp(t, rig.database, 31)
}

// TestAWholeReadAndABatchSetTheStreamPositionAndAWriteOfTheSettingClearsIt: where a cursor stands in
// the stream follows what moves it. A message of GHOST, a key that is no project, is stored before
// INFRA's take-over: the take-over's starting read sets INFRA's stream position to the stream's last
// sequence on the state lanes as the read began, GHOST's, with no lane. INFRA's move at 11 moves the
// position to its own sequence and names INFRA's lane. A write of the setting naming another daemon
// resets the cursor, and clears both.
func TestAWholeReadAndABatchSetTheStreamPositionAndAWriteOfTheSettingClearsIt(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.publish("GHOST", change(1, "GHOST-1", moved("phase", "planning")))
	floor := int64(rig.lastStreamSeq())
	rig.start()
	rig.awaitStartingRead("INFRA")
	if seq, lane := streamPositionOf(t, rig.database, "INFRA"); seq == nil || *seq != floor || lane != nil {
		t.Errorf("INFRA's stream position after its starting read is %s on %s, want %d, the stream's last state message as the read began, on none",
			orNone(seq), orNone(lane), floor)
	}

	rig.publishMove(11)
	rig.settled()
	at := int64(rig.lastStreamSeq())
	if seq, lane := streamPositionOf(t, rig.database, "INFRA"); seq == nil || *seq != at || lane == nil || *lane != infraLane {
		t.Errorf("INFRA's stream position after its move at 11 is %s on %s, want %d on %s", orNone(seq), orNone(lane), at, infraLane)
	}

	other := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", other.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("point INFRA at another daemon: %v", err)
	}
	if seq, lane := streamPositionOf(t, rig.database, "INFRA"); seq != nil || lane != nil {
		t.Errorf("INFRA's stream position after a write of another daemon is %s on %s, want none", orNone(seq), orNone(lane))
	}
}

// TestWhatAReadLeavesOfTheCursorsStreamPosition: cursor.afterRead's rule for the stream position. A
// cursor at 20 of the rig's store stands at stream sequence 41 on INFRA's lane, and the stream's
// last state sequence before each read began is 57: a good read that moves the cursor sets 57 and
// keeps the lane; one that finds another store sets 57 and no lane; one whose stream sequence was
// not read sets none and keeps the lane; a read that keeps the cursor, and a failed read of the
// daemon the cursor follows, keep 41 on the lane; a failed read of another daemon sets neither; and
// a write of the setting resets both to none (cursor.reset).
func TestWhatAReadLeavesOfTheCursorsStreamPosition(t *testing.T) {
	t.Parallel()
	const address, otherAddress = "http://daemon.internal.example", "http://other.internal.example"
	run, store, otherStore, lane := rigRun, rigStateID, otherStateID, infraLane
	at, stream, floor := int64(20), int64(41), int64(57)
	current := emptyCursor()
	current.exists, current.stateURL, current.run, current.lastSeq, current.stateID = true, address, &run, &at, &store
	current.streamSeq, current.streamSubject = &stream, &lane
	read := func(source, stateID string, stateSeq int64, failure error, floor *int64) *wholeRead {
		return &wholeRead{source: source, stateSeq: &stateSeq, stateID: &stateID, stateRun: &run, started: time.Now(), failure: failure, floor: floor}
	}
	for _, tc := range []struct {
		name  string
		owed  owedRead
		read  *wholeRead
		reset bool
		seq   *int64
		lane  *string
	}{
		{name: "a good read that moves the cursor", owed: readOf(ReadSource{Project: "INFRA", StateURL: address}, ReadReasonGap),
			read: read(address, store, 30, nil, &floor), seq: &floor, lane: &lane},
		{name: "a good read that finds another store", owed: readOf(ReadSource{Project: "INFRA", StateURL: address}, ReadReasonStore),
			read: read(address, otherStore, 30, nil, &floor), seq: &floor},
		{name: "a good read whose stream sequence was not read", owed: readOf(ReadSource{Project: "INFRA", StateURL: address}, ReadReasonGap),
			read: read(address, store, 30, nil, nil), lane: &lane},
		{name: "a read that keeps the cursor", owed: readOf(ReadSource{Project: "INFRA", StateURL: address}, ReadReasonAddress),
			read: read(address, store, 30, nil, &floor), seq: &stream, lane: &lane},
		{name: "a failed read of the daemon the cursor follows", owed: readOf(ReadSource{Project: "INFRA", StateURL: address}, ReadReasonGap),
			read: read(address, store, 30, ErrNoStateID, &floor), seq: &stream, lane: &lane},
		{name: "a failed read of another daemon", owed: readOf(ReadSource{Project: "INFRA", StateURL: otherAddress}, ReadReasonStart),
			read: read(otherAddress, store, 30, ErrNoStateID, &floor)},
		{name: "a write of the setting", reset: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var left cursor
			if tc.reset {
				left = current.reset(otherAddress)
			} else {
				left = current.afterRead(tc.owed, tc.read)
			}
			if orNone(left.streamSeq) != orNone(tc.seq) || orNone(left.streamSubject) != orNone(tc.lane) {
				t.Errorf("the cursor's stream position is %s on %s, want %s on %s",
					orNone(left.streamSeq), orNone(left.streamSubject), orNone(tc.seq), orNone(tc.lane))
			}
		})
	}
}

// TestAnUpdateThatTakesTheCursorBackOrMovesItsStoreClearsItsStreamPosition: the trigger of migration
// 20261212184321 (legion_event_cursors_stream_seq_stale) clears a cursor's stream position and its
// lane where an update, a write of a build that names neither, takes last_seq back, to a lower value
// or to none, or changes state_id or state_url, and leaves stream_seq as it was. INFRA's cursor
// stands at 20 of a store, at stream sequence 7 on a lane, before each update. An update that moves
// last_seq forward keeps both; one that takes it back with a different stream position keeps that
// position; one that takes it back while writing the same stream position clears both.
func TestAnUpdateThatTakesTheCursorBackOrMovesItsStoreClearsItsStreamPosition(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedProject(t, database, "INFRA")
	seven, nine, lane := int64(7), int64(9), infraLane
	for _, tc := range []struct {
		name   string
		update string
		seq    *int64
		lane   *string
	}{
		{name: "last_seq forward", update: `last_seq = 21`, seq: &seven, lane: &lane},
		{name: "last_seq back", update: `last_seq = 19`},
		{name: "last_seq to none", update: `last_seq = null`},
		{name: "another store", update: `state_id = 'store-b'`},
		{name: "another daemon", update: `state_url = ''`},
		{name: "last_seq back with a stream position of its own", update: `last_seq = 19, stream_seq = 9`, seq: &nine, lane: &lane},
		{name: "last_seq back writing the stream position it holds", update: `last_seq = 19, stream_seq = 7`},
		{name: "an owed read", update: `read_reasons = '{gap}'`, seq: &seven, lane: &lane},
	} {
		if _, err := database.Pool.Exec(t.Context(), `delete from legion_event_cursors where project = 'INFRA'`); err != nil {
			t.Fatalf("%s: delete INFRA's cursor: %v", tc.name, err)
		}
		if _, err := database.Pool.Exec(t.Context(), `
			insert into legion_event_cursors (project, state_url, last_seq, state_id, stream_seq, stream_subject)
			values ('INFRA', 'http://daemon.internal.example', 20, 'store-a', 7, $1)
		`, lane); err != nil {
			t.Fatalf("%s: write INFRA's cursor: %v", tc.name, err)
		}
		if _, err := database.Pool.Exec(t.Context(), `update legion_event_cursors set `+tc.update+` where project = 'INFRA'`); err != nil {
			t.Fatalf("%s: update INFRA's cursor: %v", tc.name, err)
		}
		if seq, got := streamPositionOf(t, database, "INFRA"); orNone(seq) != orNone(tc.seq) || orNone(got) != orNone(tc.lane) {
			t.Errorf("%s: INFRA's stream position is %s on %s, want %s on %s", tc.name, orNone(seq), orNone(got), orNone(tc.seq), orNone(tc.lane))
		}
	}
}

// TestTheEndOfAFillReadsTheStreamAgainUnderTheCursorsLock: a fill that reached the stream's end
// takes the gap read out of what is owed only where the stream holds no message past that end once
// the cursor is locked (fillEnd), so a message stored between the fill's last read and its end is
// read on rather than lost with the gap read it owes. INFRA is read at 10 and owes the gap read.
// Work the test queues holds INFRA's runner while INFRA publishes 11. An end of a fill at 11's
// stream sequence finds 11 and answers that the fill reads on, the gap read still owed; an end one
// past it takes the gap read out and answers fillFilled.
func TestTheEndOfAFillReadsTheStreamAgainUnderTheCursorsLock(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	letRunner := rig.holdRunner("INFRA")
	rig.publishMove(11)
	stored := rig.lastStreamSeq()
	awaitWaiting(t, rig, "INFRA", 1)
	if _, err := rig.database.Pool.Exec(t.Context(), `update legion_event_cursors set read_reasons = '{gap}' where project = 'INFRA'`); err != nil {
		t.Fatalf("owe INFRA's gap read: %v", err)
	}

	if _, more, err := rig.intake.fillEnd(t.Context(), "INFRA", daemon.URL, infraLane, stored); err != nil || !more {
		t.Fatalf("the end of a fill at stream sequence %d, which holds 11, = more %v, %v; want it to read on", stored, more, err)
	}
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonGap}) {
		t.Errorf("INFRA's cursor after an end that read on is %s, want the gap read still owed", c)
	}
	if result, more, err := rig.intake.fillEnd(t.Context(), "INFRA", daemon.URL, infraLane, stored+1); err != nil || more || result != fillFilled {
		t.Fatalf("the end of a fill past the stream's last message = %s, more %v, %v; want it filled", result, more, err)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.readOwed {
		t.Errorf("INFRA's cursor after the fill's end is %s, want the gap read owed no more", c)
	}
	letRunner()
	rig.settled()
	requireCaughtUp(t, rig.database, 11)
}

// TestAMessageTheDatabaseRefusesForGoodIsSkippedWithoutLosingLaterRetainedMoves: a fill
// advances over the refused message without its events and owes a refused read. Every later
// retained transition is applied separately before the snapshot, not merged into its last value.
func TestAMessageTheDatabaseRefusesForGoodIsSkippedWithoutLosingLaterRetainedMoves(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	want := storedRows(t, rig.database, "INFRA")
	daemon.serves(daemonState("INFRA", 30, inPhase("move 30")))

	letRunner := rig.holdRunner("INFRA")
	want = append(want, rig.publishMoves(11, 26)...)
	rig.publish("INFRA", change(27, "INFRA-1", moved("phase", "awaiting_person"),
		moved("waitingOn", json.RawMessage(`{"kind":"ask","detail":"\ud800"}`))))
	want = append(want, rig.publishMoves(28, 30)...)
	rig.awaitPastTheCap()
	letRunner()
	if !rig.runUntil(func() bool {
		c := cursorOf(t, rig.database, "INFRA")
		return rig.acknowledgedAll() && c.lastSeq != nil && *c.lastSeq == 30 && !c.readOwed
	}, 3*holdAtLeast, 30*time.Second) {
		t.Fatalf("INFRA's cursor is %s and the durable is %+v: the refused message held the runner", cursorOf(t, rig.database, "INFRA"), rig.consumerInfo())
	}
	rig.drained("INFRA")

	for _, line := range rig.logRecords("legion intake: a database step failed; trying it again") {
		if line["project"] == "INFRA" {
			t.Errorf("a database step of INFRA was tried again in place: %v", line)
		}
	}
	if reasons := rig.wholeReadReasons("INFRA"); !slices.Equal(reasons, []string{ReadReasonStart, ReadReasonRefused}) {
		t.Errorf("INFRA's whole reads are %v, want the starting read and the refused read", reasons)
	}
	if line := rig.wholeReadLinesOf("INFRA", 2)[1]; line["reasons"] != ReadReasonRefused {
		t.Errorf("the refused read's line = %v, want only the refusal after the fill recovered the gap", line)
	}
	if fills := rig.fillLinesOf("INFRA"); len(fills) == 0 || fills[0]["taken"] != float64(20) || fills[0]["result"] != fillFilled.String() {
		t.Errorf("INFRA's fill lines are %v, want the first to advance through the refusal and recover all later moves", fills)
	}
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
	}
	if served := daemon.served(); served != 2 {
		t.Errorf("INFRA's daemon served %d reads, want the starting read and the read past the refusal", served)
	}
	requireCaughtUp(t, rig.database, 30)
}

// TestABootThatHoldsAGapReadAndMovesTheSchemaFillsFirstAndKeepsTheCursor: a read that a gap joins
// fills the cursor from the stream before it is made, and a read left for a reason made where no
// sequence gap stands then keeps the cursor. INFRA is read at 10. Work the test queues holds
// INFRA's runner while INFRA publishes 11 to 26 and then a boot at 27 whose store's schema moved,
// all inside the minute of the starting read: the boot passes the cap and holds the read it owes,
// the gap read, since the stream holds what lies before it, until that minute ends. The runner is
// let go and applies 11 to 26, none of which makes the read, not due. The intake's clock passes the
// minute, and the boot comes back on the runner, where it calls for the schema read beside the owed
// gap read. The fill takes the boot, the gap read goes, and the read is made for the schema alone,
// which INFRA's daemon holds while INFRA publishes 28 to 30, and answers at 30 with a tree its
// migration rewrote. The read keeps the cursor: the moves 28 to 30 are each their own change, and
// the rewritten tree lands after them. A read made for the gap and the schema would have recorded
// its snapshot at 30, and the moves 28 and 29 with it; and a boot past the cap that owed a boot
// read would have left that catch-up read owed.
func TestABootThatHoldsAGapReadAndMovesTheSchemaFillsFirstAndKeepsTheCursor(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitWholeReads(1)
	requireWholeRead(t, wholeReadsOf(t, rig.database, "INFRA")[0], ReadReasonStart, true)
	want := storedRows(t, rig.database, "INFRA")

	letRunner := rig.holdRunner("INFRA")
	want = append(want, rig.publishMoves(11, 26)...)
	rig.publish("INFRA", booted(27, stateSchema+1, 2))
	boot := rig.lastStreamSeq()
	rig.waitFor(20*time.Second, func() bool { return len(rig.logRecords(heldLine)) >= 1 }, func() string {
		return "control: the boot past the cap did not go back holding a read"
	})
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonGap}) || c.readHolder == nil || uint64(*c.readHolder) != boot {
		t.Errorf("INFRA's cursor with the boot past the cap is %s, want it owing the gap read, held by the boot (stream sequence %d)", c, boot)
	}
	release := daemon.holds(t)
	daemon.serves(strings.Replace(daemonState("INFRA", 30,
		strings.Replace(inPhase("move 30"), `"tree":"INFRA-1"`, `"tree":"INFRA-root"`, 1)),
		fmt.Sprintf(`"schemaVersion":%d`, stateSchema), fmt.Sprintf(`"schemaVersion":%d`, stateSchema+1), 1))
	letRunner()
	rig.waitFor(20*time.Second, func() bool { return lastSeqOf(t, rig, "INFRA") == 26 }, func() string {
		return fmt.Sprintf("INFRA's cursor is %s, want 11 to 26 applied", cursorOf(t, rig.database, "INFRA"))
	})
	// The boot's hand-back is armed on the rig's clock for what was left of the starting read's minute.
	rig.clock.advance(ReadRetryAfter + time.Second)
	daemon.awaitServed(t, "the boot's read to reach INFRA's daemon", 2)
	want = append(want, rig.publishMoves(28, 30)...)
	release()
	rig.settled()
	rig.drained("INFRA")

	want = append(want, `INFRA-1/tree="INFRA-root"`)
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
	}
	if reasons := rig.wholeReadReasons("INFRA"); !slices.Equal(reasons, []string{ReadReasonStart, ReadReasonSchema}) {
		t.Errorf("INFRA's whole reads are %v, want the starting read and the schema read", reasons)
	}
	if line := rig.wholeReadLinesOf("INFRA", 2)[1]; line["reasons"] != ReadReasonSchema {
		t.Errorf("the boot's read line = %v, want it made for the schema alone", line)
	}
	if seq, found := pendingSeqOf(t, rig.database, "INFRA"); found {
		t.Errorf("INFRA's snapshot is still pending at %d, want it recorded and gone", seq)
	}
	requireCaughtUp(t, rig.database, 30)
}

// TestAStoreReadThatFindsTheCursorsStoreUnchangedKeepsTheCursor: a read made for a message of
// another store that finds the cursor's own store past the cursor keeps the cursor where it stands,
// as a read made where no sequence gap stands does, and marks that message's store. INFRA is read at
// 10. A message of another store makes the store read, which INFRA's daemon holds while INFRA
// publishes 11 to 13, and answers at 13 in the store the cursor holds. The moves are each their own
// change, the snapshot writes nothing they did not, nothing is left pending, and the other store is
// marked as no daemon of INFRA. A store read that recorded its snapshot at 13 would have kept move
// 13 alone.
func TestAStoreReadThatFindsTheCursorsStoreUnchangedKeepsTheCursor(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	want := storedRows(t, rig.database, "INFRA")

	release := daemon.holds(t)
	daemon.serves(daemonState("INFRA", 13, inPhase("move 13")))
	rig.publishOf("INFRA", "1b9e4c7a-3d2f-4e81-a6b5-0c9d8e7f6a52", time.Now().UTC().Truncate(time.Microsecond),
		change(5, "INFRA-1", moved("phase", "testing")))
	daemon.awaitServed(t, "the store read to reach INFRA's daemon", 2)
	want = append(want, rig.publishMoves(11, 13)...)
	release()
	rig.settled()
	rig.drained("INFRA")

	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
	}
	if reasons := rig.wholeReadReasons("INFRA"); !slices.Equal(reasons, []string{ReadReasonStart, ReadReasonStore}) {
		t.Errorf("INFRA's whole reads are %v, want the starting read and the store read", reasons)
	}
	if seq, found := pendingSeqOf(t, rig.database, "INFRA"); found {
		t.Errorf("INFRA's snapshot is still pending at %d, want it recorded and gone", seq)
	}
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Contains(c.foreignStateIDs, otherStateID) {
		t.Errorf("INFRA's cursor is %s, want the other store marked as no daemon of INFRA", c)
	}
	requireCaughtUp(t, rig.database, 13)
}

// TestAMessageAtOrBelowTheCursorPastTheCapOwesNothing: a message of the cursor's store at or below
// the cursor that reaches the crowded key with no whole read in flight, as a take-over's replay can
// deliver one, is finished with nothing owed, and queues no fill. INFRA is read at 30. Work the
// test queues holds INFRA's runner while INFRA publishes 31 to 46, which wait there, and then a
// replay of 20, past the cap. It is acknowledged beside the runner with no read owed, no hand-back
// and no drop logged; the runner is let go, the moves are applied, and no fill and no read beyond
// the starting read is made.
func TestAMessageAtOrBelowTheCursorPastTheCapOwesNothing(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 30, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	want := storedRows(t, rig.database, "INFRA")

	letRunner := rig.holdRunner("INFRA")
	want = append(want, rig.publishMoves(31, 30+stateMaxWaiting)...)
	awaitWaiting(t, rig, "INFRA", stateMaxWaiting)
	rig.publish("INFRA", change(20, "INFRA-1", moved("phase", "replayed")))
	rig.waitFor(20*time.Second, func() bool {
		_, judged := rig.judgedOrWaiting("INFRA")
		return judged
	}, func() string {
		read, _ := rig.judgedOrWaiting("INFRA")
		return fmt.Sprintf("the replay of 20 was not judged beside INFRA's runner: %s", read)
	})
	if c := cursorOf(t, rig.database, "INFRA"); c.readOwed || c.readHolder != nil {
		t.Errorf("INFRA's cursor after the replay past the cap is %s, want nothing owed and no holder", c)
	}
	if held, crowded := rig.logRecords(heldLine), rig.logRecords(crowdedLine); len(held) != 0 || len(crowded) != 0 {
		t.Errorf("the replay went back %v and was logged dropped %v, want neither", held, crowded)
	}
	letRunner()
	rig.settled()
	rig.drained("INFRA")

	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
	}
	if fills := rig.fillLinesOf("INFRA"); len(fills) != 0 {
		t.Errorf("INFRA's fill lines are %v, want none", fills)
	}
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 1 {
		t.Errorf("INFRA's whole reads are %v, want the starting read alone", reads)
	}
	requireCaughtUp(t, rig.database, 30+stateMaxWaiting)
}

// TestAStartingPointFillsAnOwedGapReadFromTheCursorsLane: a starting point that finds a gap read
// owed, due and held by no message fills the cursor first, from the lane its messages came on, and
// makes no read where the stream holds every message past the cursor. INFRA is read at 10 and
// applies 11, which names INFRA's lane on the cursor. Work the test queues holds INFRA's runner
// while INFRA publishes 12 to 14, and the cursor is made to owe the gap read with no holder. The
// starting point takes 12 to 14 from INFRA's lane, takes the gap read out of what is owed, and reads
// no daemon.
func TestAStartingPointFillsAnOwedGapReadFromTheCursorsLane(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	rig.publishMove(11)
	rig.settled()
	want := storedRows(t, rig.database, "INFRA")

	letRunner := rig.holdRunner("INFRA")
	want = append(want, rig.publishMoves(12, 14)...)
	awaitWaiting(t, rig, "INFRA", 3)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update legion_event_cursors set read_reasons = '{gap}', read_holder = null, read_holds = 0 where project = 'INFRA'
	`); err != nil {
		t.Fatalf("owe INFRA's gap read: %v", err)
	}
	rig.intake.startingPoint(t.Context(), "INFRA", false, false)

	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows after the starting point are\n%v\nwant\n%v", got, want)
	}
	if fills := rig.fillLinesOf("INFRA"); len(fills) != 1 || fills[0]["subject"] != infraLane || fills[0]["result"] != fillFilled.String() {
		t.Errorf("INFRA's fill lines are %v, want one on INFRA's lane, filled", fills)
	}
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 1 || daemon.served() != 1 {
		t.Errorf("INFRA's whole reads are %v and its daemon served %d, want the starting read alone", reads, daemon.served())
	}
	letRunner()
	rig.settled()
	requireCaughtUp(t, rig.database, 14)
}

// TestATakeOversAddressReadThatJoinsAHeldGapReadIsMadeOnceTheFillTakesTheGap: a take-over's call
// for the read of a typed address that finds the read held by a message joins that hold and records
// the address read owed, so the fill that takes the held gap read out of what is owed leaves the
// address read to be made, and the address retires. INFRA's address is typed and read at 10 while
// its daemon answers no snapshot request; its daemon then takes the release that answers, whole at
// 30. Work the test queues holds INFRA's runner while INFRA publishes 11 to 30: 16 wait there and
// the rest pass the cap, 27 holding the gap read. The call a take-over makes for INFRA's starting
// point (address set) finds the read held, makes none, and leaves the gap and the address owed.
// The runner is let go: the fill takes every move from the stream and the gap read out of what is
// owed, and the address read is made: cut as it registers behind the full runner, owed again, and
// made by 27's redelivery once its minute ends, which retires the address. Every move is in the
// stored history in order, and INFRA's whole reads are the starting read and the address read. A
// call that joined the hold with no record of the address read would have left no read to make
// once the gap went, and the address typed.
func TestATakeOversAddressReadThatJoinsAHeldGapReadIsMadeOnceTheFillTakesTheGap(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedTypedProject(t, rig.database, "INFRA", daemon.URL)
	daemons := rig.snapshotDaemons()
	rig.start()
	rig.awaitStartingRead("INFRA")
	want := storedRows(t, rig.database, "INFRA")
	daemons.answer("INFRA", wholeAnswer(t, daemonState("INFRA", 30, inPhase("move 30")), 30, 1))

	letRunner := rig.holdRunner("INFRA")
	want = append(want, rig.publishMoves(11, 30)...)
	rig.awaitPastTheCap()
	rig.waitFor(20*time.Second, func() bool { return len(rig.logRecords(heldLine)) >= 1 }, func() string {
		return "control: the first move past the cap did not go back holding the gap read"
	})
	rig.intake.startingPoint(t.Context(), "INFRA", false, true)
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonGap, ReadReasonAddress}) || c.readHolder == nil {
		t.Errorf("INFRA's cursor after the take-over's call is %s, want the gap and the address owed, still held", c)
	}
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 1 {
		t.Errorf("INFRA's whole reads after the take-over's call are %v, want the starting read alone: the call joins the hold", reads)
	}
	letRunner()
	if !rig.runUntil(func() bool {
		c := cursorOf(t, rig.database, "INFRA")
		return rig.acknowledgedAll() && retiredAt(t, rig.database, "INFRA") != nil && c.lastSeq != nil && *c.lastSeq == 30 && !c.readOwed
	}, 2*ReadRetryAfter, 60*time.Second) {
		t.Fatalf("INFRA's cursor is %s and its address retired at %v: the address read was never made",
			cursorOf(t, rig.database, "INFRA"), retiredAt(t, rig.database, "INFRA"))
	}
	rig.drained("INFRA")
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
	}
	if reasons := rig.wholeReadReasons("INFRA"); !slices.Equal(reasons, []string{ReadReasonStart, ReadReasonAddress}) {
		t.Errorf("INFRA's whole reads are %v, want the starting read and the address read alone", reasons)
	}
	requireCaughtUp(t, rig.database, 30)
}

// attemptAt reads a real retained message into an attempt so a test can schedule separate
// applyMessage calls around another message's crowded judgement without racing the runner.
func (r *intakeRig) attemptAt(seq uint64) *messageAttempt {
	r.t.Helper()
	stored, err := r.publisher.NextStoredMessage(r.t.Context(), infraLane, seq)
	if err != nil {
		r.t.Fatal(err)
	}
	envelope, _, _ := payloadHead(stored.Data)
	message, err := decodeStateMessage(envelope, stored.Data)
	if err != nil {
		r.t.Fatal(err)
	}
	return &messageAttempt{message: message, bytes: len(stored.Data), seq: int64(stored.Sequence),
		msg: &natsgo.Msg{Subject: stored.Subject, Data: stored.Data}}
}

// TestANewGapAfterACompletedFillIsFilledBeforeTheSameDeliveryReads: the same delivery must
// refill if a later message owes a gap after fillEnd returned. The runner is held so the test
// schedules that judgement exactly, rather than hoping to win the interval between two attempts.
func TestANewGapAfterACompletedFillIsFilledBeforeTheSameDeliveryReads(t *testing.T) {
	t.Parallel()
	rig, _, want := busProjectAt11(t, 15)
	letRunner := rig.holdRunner("INFRA")
	want = append(want, rig.publishMoves(12, 13)...)
	awaitWaiting(t, rig, "INFRA", 2)
	attempt := rig.attemptAt(rig.lastStreamSeq() - 1)
	if result, err := rig.intake.fillFirst(t.Context(), attempt); err != nil || result != outcomeAgain {
		t.Fatalf("first fill = %v, %v", result, err)
	}
	want = append(want, rig.publishMoves(14, 15)...)
	awaitWaiting(t, rig, "INFRA", 4)
	crowded := rig.attemptAt(rig.lastStreamSeq())
	if _, err := rig.intake.judgeCrowded(t.Context(), crowded); err != nil {
		t.Fatal(err)
	}
	if crowded.back == 0 {
		t.Fatal("the later message did not hold its newly owed gap read")
	}
	if result, err := rig.intake.applyMessage(t.Context(), attempt); err != nil || result != outcomeAgain {
		t.Fatalf("the same delivery after a newly owed gap = %v, %v", result, err)
	}
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("rows after the second fill = %v, want %v", got, want)
	}
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 1 {
		t.Errorf("reads = %v, want only the starting read", reads)
	}
	letRunner()
	rig.settled()
	requireCaughtUp(t, rig.database, 15)
}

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
	holder := int64(rig.lastStreamSeq())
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

// TestAMessageOfADroppedStorePastTheStreamPositionEndsWhileAStoreReadIsOwed: INFRA's cursor
// owes a store read and marks a store as no daemon of the project, and a message of that marked
// store arrives past the cursor's stream position. The fill that rechecks the stream before taking
// a message past that position leaves the marked store's message to its delivery, so the stream
// position stays where it was. The delivery must still end, unapplied, rather than ask for that
// fill again and again on the project's runner.
func TestAMessageOfADroppedStorePastTheStreamPositionEndsWhileAStoreReadIsOwed(t *testing.T) {
	t.Parallel()
	const marked = "6e2a9c41-0b7d-4f53-a8e6-3d1c5b9f7a20"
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
	if _, err := rig.database.Pool.Exec(t.Context(), `update legion_event_cursors set stream_seq = $1,
		stream_subject = $2, read_reasons = '{store}', foreign_state_ids = array[$3]
		where project = 'INFRA'`, int64(info.State.LastSeq), infraLane, marked); err != nil {
		t.Fatal(err)
	}
	rig.publishMessage("INFRA", map[string]any{"project": "INFRA", "stateId": marked, "run": otherRun,
		"firstSeq": 71, "seq": 71, "at": time.Now().UTC(),
		"events": []map[string]any{change(71, "INFRA-1", moved("phase", "marked store"))}})
	if !rig.runUntil(rig.acknowledgedAll, 2*ReadRetryAfter, 30*time.Second) {
		t.Fatal("the message of the marked store was never acknowledged")
	}
	rig.drained("INFRA")
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's rows are %v, want %v: no event of the marked store applied", got, want)
	}
}

type interceptedStoredMessages struct {
	storedMessages
	next func(context.Context, string, uint64) (bus.StoredMessage, error)
	last func(context.Context, string) (uint64, error)
}

func (s interceptedStoredMessages) NextStoredMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
	return s.next(ctx, subject, seq)
}

func (s interceptedStoredMessages) LastStoredSequence(ctx context.Context, subject string) (uint64, error) {
	if s.last != nil {
		return s.last(ctx, subject)
	}
	return s.storedMessages.LastStoredSequence(ctx, subject)
}

// TestATemporaryStoredMessageFailureRetriesWithoutReadingOverRetainedMoves: a failed stream
// request proves no gap. The runner retries it before making any snapshot read.
func TestATemporaryStoredMessageFailureRetriesWithoutReadingOverRetainedMoves(t *testing.T) {
	t.Parallel()
	rig, _, want := busProjectAt11(t, 41)
	letRunner := rig.holdRunner("INFRA")
	want = append(want, rig.publishMoves(12, 41)...)
	rig.awaitPastTheCap()
	reader := rig.intake.stored
	var calls atomic.Int32
	rig.intake.stored = interceptedStoredMessages{storedMessages: reader,
		next: func(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
			if calls.Add(1) <= 2 {
				return bus.StoredMessage{}, errors.New("temporary stream-get failure")
			}
			return reader.NextStoredMessage(ctx, subject, seq)
		}}
	letRunner()
	if !rig.runUntil(rig.acknowledgedAll, 2*ReadRetryAfter, 30*time.Second) {
		t.Fatal("temporary stream-get failure did not recover")
	}
	rig.drained("INFRA")
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("rows after recovery = %v, want %v", got, want)
	}
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 1 {
		t.Errorf("reads during temporary stream failure = %v, want starting read alone", reads)
	}
	if calls.Load() < 3 || len(rig.logRecords(fillReadFailedLine)) < 2 {
		t.Errorf("stream calls = %d, warnings = %v, want two failures then recovery", calls.Load(), rig.logRecords(fillReadFailedLine))
	}
	requireCaughtUp(t, rig.database, 41)
}

// TestAGoodGapSnapshotReplaysRetainedMovesPastTheMissingSequence: 11 is absent, but 12 and13
// are retained distinct transitions. Snapshot13 authorizes the hole, not merging those moves.
func TestAGoodGapSnapshotReplaysRetainedMovesPastTheMissingSequence(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	want := storedRows(t, rig.database, "INFRA")
	daemon.serves(daemonState("INFRA", 13, inPhase("move 13")))
	rig.clock.advance(ReadRetryAfter + time.Second)
	want = append(want, rig.publishMoves(12, 13)...)
	rig.settled()
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("rows across missing11 = %v, want %v", got, want)
	}
	requireCaughtUp(t, rig.database, 13)
}

// TestASnapshotReplaysMovesCommittedAfterItsPreReadFill: 14 and15 arrive while the daemon
// holds its answer, after the pre-read fill stopped at missing11. All four moves stay distinct.
func TestASnapshotReplaysMovesCommittedAfterItsPreReadFill(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	want := storedRows(t, rig.database, "INFRA")
	daemon.serves(daemonState("INFRA", 15, inPhase("move 15")))
	release := daemon.holds(t)
	rig.clock.advance(ReadRetryAfter + time.Second)
	want = append(want, rig.publishMoves(12, 13)...)
	daemon.awaitServed(t, "the gap read", 2)
	want = append(want, rig.publishMoves(14, 15)...)
	release()
	rig.settled()
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("rows arriving during fetch = %v, want %v", got, want)
	}
	requireCaughtUp(t, rig.database, 15)
}

// TestAGoodSnapshotRecordsSurvivingSplitPartsAcrossAMissingPart: the first committed part
// remains held at11, its continuation12 is absent, and13 is a later transaction. Snapshot13
// completes the authority to record11 before13, rather than deleting the surviving part.
func TestAGoodSnapshotRecordsSurvivingSplitPartsAcrossAMissingPart(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	want := storedRows(t, rig.database, "INFRA")
	daemon.serves(daemonState("INFRA", 13, inPhase("move 13")))
	rig.publishIn("INFRA", rigRun, rigStateID, time.Now(), true, change(11, "INFRA-1", moved("phase", "move 11")))
	rig.settled()
	rig.clock.advance(ReadRetryAfter + time.Second)
	rig.publishMove(13)
	rig.settled()
	want = append(want, `INFRA-1/phase="move 11"`, `INFRA-1/phase="move 13"`)
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("rows with missing split part = %v, want %v", got, want)
	}
	requireCaughtUp(t, rig.database, 13)
}

// TestAFailedStoreReadKeepsItsReasonAndItsCursorOnRetry: changing a failed store read into
// retry would let its later answer jump over retained moves in the unchanged store.
func TestAFailedStoreReadKeepsItsReasonAndItsCursorOnRetry(t *testing.T) {
	t.Parallel()
	seq, stateID := int64(10), rigStateID
	current := emptyCursor()
	current.exists, current.stateURL, current.lastSeq, current.stateID = true, BusIdentity, &seq, &stateID
	source := ReadSource{Project: "INFRA"}
	owed := readOf(source, ReadReasonStore)
	failed := &wholeRead{source: BusIdentity, started: time.Now(), failure: errors.New("temporary daemon failure")}
	after := current.afterRead(owed, failed)
	if !slices.Equal(after.readReasons, []string{ReadReasonStore}) {
		t.Fatalf("failed store read owes %v, want store rather than retry", after.readReasons)
	}
	answerSeq := int64(20)
	good := &wholeRead{source: BusIdentity, started: failed.started.Add(ReadRetryAfter),
		stateID: &stateID, stateSeq: &answerSeq}
	retry := readOf(source, after.readReasons[0])
	if !after.keeps(retry, good) {
		t.Fatal("the store read's successful retry would move over retained transitions")
	}
}

func TestALegacyCursorWithNoRetainedRunAnchorRecordsNoSnapshot(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	state := strings.Replace(daemonState("INFRA", 50, planning("INFRA")), rigRun, otherRun, 1)
	daemon := newFakeDaemon(t, state)
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	rig.stop()
	want := storedRows(t, rig.database, "INFRA")
	rig.publishMoves(51, 80)
	if _, err := rig.database.Pool.Exec(t.Context(), `update legion_event_cursors
		set stream_seq = null, stream_subject = null, read_reasons = '{gap}' where project = 'INFRA'`); err != nil {
		t.Fatal(err)
	}
	daemon.serves(strings.Replace(state, `"stateId":"`+rigStateID+`",`, "", 1))
	rig.clock.advance(ReadRetryAfter + time.Second)
	rig.start()
	rig.awaitWholeReadsOf("INFRA", 2)
	last := rig.lastStreamSeq()
	// A message past the cap can hold the owed read before the runner makes it, and the first one
	// past the cap during that read takes the hold of the read after it (cursor.readFor). The holder
	// it replaced stays parked on the rig's clock until its hand-back is due, and its redelivery is
	// acknowledged.
	if !rig.runUntil(func() bool {
		info, c, parked := rig.consumerInfo(), cursorOf(t, rig.database, "INFRA"), rig.parked()
		if c.readHolder == nil || len(parked) != 1 {
			return false
		}
		_, holds := parked[uint64(*c.readHolder)]
		return holds && info.Delivered.Stream >= last && info.NumPending == 0 && info.NumAckPending == 1
	}, ReadRetryAfter, 30*time.Second) {
		t.Fatalf("the failed authority did not settle with its holder alone in hand: cursor %s, parked %v, durable %+v",
			cursorOf(t, rig.database, "INFRA"), rig.parked(), rig.consumerInfo())
	}
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Fatalf("a failed authority wrote %v, want unchanged %v", got, want)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.lastSeq == nil || *c.lastSeq != 50 ||
		c.run == nil || *c.run != otherRun || !c.readOwed {
		t.Fatalf("a failed authority moved the legacy baseline: %s", c)
	}
	letRunner := rig.holdRunner("INFRA")
	sequence, stateID, run := int64(60), rigStateID, rigRun
	ambiguous := &wholeRead{source: daemon.URL, stateSeq: &sequence, stateID: &stateID, stateRun: &run}
	if err := rig.intake.replaySnapshot(t.Context(), readOf(ReadSource{Project: "INFRA", StateURL: daemon.URL}, ReadReasonGap), ambiguous); err == nil {
		t.Fatal("a different snapshot run ordered the legacy baseline without a retained anchor")
	}
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Fatalf("an ambiguous authority wrote %v, want unchanged %v", got, want)
	}
	letRunner()
	daemon.serves(strings.Replace(daemonState("INFRA", 55, inPhase("verified baseline")), rigRun, otherRun, 1))
	if !rig.runUntil(func() bool {
		return lastSeqOf(t, rig, "INFRA") == 55 && rig.acknowledgedAll()
	}, 2*ReadRetryAfter, 30*time.Second) {
		t.Fatalf("the verified current run never established its baseline: %s", cursorOf(t, rig.database, "INFRA"))
	}
	want = append(want, `INFRA-1/phase="verified baseline"`)
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("verified legacy history = %v, want %v", got, want)
	}
	requireCaughtUp(t, rig.database, 55)
}

func TestARestoredSnapshotPreservesBothRunsAcrossAMissingSequence(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 200, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	want := storedRows(t, rig.database, "INFRA")
	daemon.serves(strings.Replace(daemonState("INFRA", 50, inPhase("restored baseline")), rigRun, otherRun, 1))
	release := daemon.holds(t)
	rig.clock.advance(ReadRetryAfter + time.Second)
	want = append(want, rig.publishMoves(202, 202)...)
	daemon.awaitServed(t, "the restored run's gap read", 2)
	want = append(want, rig.publishMoves(203, 210)...)
	for seq := 48; seq <= 50; seq++ {
		phase := fmt.Sprintf("restored %d", seq)
		rig.publishIn("INFRA", otherRun, rigStateID, time.Now().UTC(), false,
			change(seq, "INFRA-1", moved("phase", phase)))
		want = append(want, fmt.Sprintf("INFRA-1/phase=%q", phase))
	}
	release()
	rig.settled()
	want = append(want, `INFRA-1/phase="restored baseline"`)
	rig.publishIn("INFRA", otherRun, rigStateID, time.Now().UTC(), false,
		change(51, "INFRA-1", moved("phase", "live restored 51")))
	rig.settled()
	want = append(want, `INFRA-1/phase="live restored 51"`)
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("rollover history =\n%v\nwant\n%v", got, want)
	}
	requireCaughtUp(t, rig.database, 51)
	if c := cursorOf(t, rig.database, "INFRA"); c.run == nil || *c.run != otherRun {
		t.Errorf("rollover cursor = %s, want the restored run", c)
	}
}

// TestAThirdRunOfTheCursorsStoreIsRecordedBeforeARestoredSnapshotsPrefix: the stream holds the
// cursor's run at 202, a third run's 1 in the same store, then the restored run's 48 to 50, and the
// snapshot is the restored run at 50. Each retained message is recorded once where the stream holds
// it, before the snapshot's remaining values. The third run moves no baseline counter, and the
// stream position ends at the restored run's 50, so a new intake drains the deliveries and takes the
// next live move.
func TestAThirdRunOfTheCursorsStoreIsRecordedBeforeARestoredSnapshotsPrefix(t *testing.T) {
	t.Parallel()
	const thirdRun = "b7e3c1d9-4f2a-4c6e-9a8b-5d0f3e2c1a74"
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 200, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	rig.stop()
	want := append(storedRows(t, rig.database, "INFRA"), rig.publishMoves(202, 202)...)
	rig.publishIn("INFRA", thirdRun, rigStateID, time.Now().UTC(), false, change(1, "INFRA-1", moved("phase", "third run 1")))
	want = append(want, `INFRA-1/phase="third run 1"`)
	for seq := 48; seq <= 50; seq++ {
		phase := fmt.Sprintf("restored %d", seq)
		rig.publishIn("INFRA", otherRun, rigStateID, time.Now().UTC(), false, change(seq, "INFRA-1", moved("phase", phase)))
		want = append(want, fmt.Sprintf("INFRA-1/phase=%q", phase))
	}
	at50 := int64(rig.lastStreamSeq())
	daemon.serves(daemonStateIn("INFRA", 50, inPhase("restored baseline"), rigStateID, otherRun))
	first := newIntake(rig.database.Pool, nil)
	first.clock, first.log, first.stored = rig.clock, rig.logger, rig.publisher
	var pending *wholeRead
	read, err := first.readWhole(t.Context(), readOf(ReadSource{Project: "INFRA", StateURL: daemon.URL}, ReadReasonGap), &pending)
	if err != nil || read == nil || read.failure != nil {
		t.Fatalf("the restored run's read = %+v, %v", read, err)
	}
	want = append(want, `INFRA-1/phase="restored baseline"`)
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Fatalf("history across a third run =\n%v\nwant\n%v", got, want)
	}
	position, _ := streamPositionOf(t, rig.database, "INFRA")
	if c := cursorOf(t, rig.database, "INFRA"); c.lastSeq == nil || *c.lastSeq != 50 || c.run == nil || *c.run != otherRun ||
		position == nil || *position != at50 {
		t.Fatalf("the cursor is %s at stream position %s, want the restored run at 50 at stream position %d", c, orNone(position), at50)
	}

	rig.start()
	rig.publishIn("INFRA", otherRun, rigStateID, time.Now().UTC(), false, change(51, "INFRA-1", moved("phase", "live restored 51")))
	rig.settled()
	want = append(want, `INFRA-1/phase="live restored 51"`)
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("history after a new intake's live move =\n%v\nwant\n%v", got, want)
	}
	requireCaughtUp(t, rig.database, 51)
}

// TestAThirdRunAfterARestoredRunsLiveMoveIsLeftToItsDeliveryAndThenRecorded: the restored run's 51
// above the snapshot, then a third run's 1, arrive while the restored run's snapshot at 50 is
// fetched. The read records the prefix and the snapshot, and its stream position stays at the
// restored run's 50, short of both. A new intake takes 51 live; the third run's delivery owes a boot
// read, whose replay records it as its own change and leaves the restored run's baseline.
func TestAThirdRunAfterARestoredRunsLiveMoveIsLeftToItsDeliveryAndThenRecorded(t *testing.T) {
	t.Parallel()
	const thirdRun = "b7e3c1d9-4f2a-4c6e-9a8b-5d0f3e2c1a74"
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 200, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	rig.stop()
	want := append(storedRows(t, rig.database, "INFRA"), rig.publishMoves(202, 202)...)
	for seq := 48; seq <= 50; seq++ {
		phase := fmt.Sprintf("restored %d", seq)
		rig.publishIn("INFRA", otherRun, rigStateID, time.Now().UTC(), false, change(seq, "INFRA-1", moved("phase", phase)))
		want = append(want, fmt.Sprintf("INFRA-1/phase=%q", phase))
	}
	at50 := int64(rig.lastStreamSeq())
	daemon.serves(daemonStateIn("INFRA", 50, inPhase("restored baseline"), rigStateID, otherRun))
	release := daemon.holds(t)
	first := newIntake(rig.database.Pool, nil)
	first.clock, first.log, first.stored = rig.clock, rig.logger, rig.publisher
	recorded := make(chan error, 1)
	go func() {
		var pending *wholeRead
		read, err := first.readWhole(t.Context(), readOf(ReadSource{Project: "INFRA", StateURL: daemon.URL}, ReadReasonGap), &pending)
		if err == nil && (read == nil || read.failure != nil) {
			err = fmt.Errorf("the restored run's read = %+v", read)
		}
		recorded <- err
	}()
	daemon.awaitServed(t, "the restored run's snapshot captured before its live move", 2)
	rig.publishIn("INFRA", otherRun, rigStateID, time.Now().UTC(), false, change(51, "INFRA-1", moved("phase", "live restored 51")))
	rig.publishIn("INFRA", thirdRun, rigStateID, time.Now().UTC(), false, change(1, "INFRA-1", moved("phase", "third run 1")))
	release()
	if err := testwait.Receive(t, "the restored run's read", recorded); err != nil {
		t.Fatal(err)
	}
	want = append(want, `INFRA-1/phase="restored baseline"`)
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Fatalf("history before the live move =\n%v\nwant\n%v", got, want)
	}
	position, _ := streamPositionOf(t, rig.database, "INFRA")
	if c := cursorOf(t, rig.database, "INFRA"); c.lastSeq == nil || *c.lastSeq != 50 || position == nil || *position != at50 {
		t.Fatalf("the cursor is %s at stream position %s, want 50 at stream position %d, short of the live move and the third run", c, orNone(position), at50)
	}

	daemon.serves(daemonStateIn("INFRA", 51, inPhase("live restored 51"), rigStateID, otherRun))
	rig.start()
	if !rig.runUntil(func() bool {
		c := cursorOf(t, rig.database, "INFRA")
		return rig.acknowledgedAll() && c.lastSeq != nil && *c.lastSeq == 51 && !c.readOwed
	}, 2*ReadRetryAfter, 30*time.Second) {
		t.Fatalf("the third run's delivery did not settle: %s", cursorOf(t, rig.database, "INFRA"))
	}
	want = append(want, `INFRA-1/phase="live restored 51"`, `INFRA-1/phase="third run 1"`, `INFRA-1/phase="live restored 51"`)
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("history after the third run's read =\n%v\nwant\n%v", got, want)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.run == nil || *c.run != otherRun {
		t.Errorf("the cursor is %s, want the restored run's baseline", c)
	}
	if served := daemon.served(); served != 3 {
		t.Errorf("the daemon served %d reads, want the starting read, the restored run's and the third run's boot read", served)
	}
	requireCaughtUp(t, rig.database, 51)
}

// TestAnotherRunOfTheSnapshotsChangedStoreIsRecordedWhereTheStreamHoldsIt: the cursor is the rig's
// run in the rig's store at 200 with a stream position, the stream holds the other store's run at 5,
// a third run's 1 in that store, and the other store's run at 6 to 8, and the snapshot is the other
// store's run at 8. Each of those messages is recorded once where the stream holds it, before the
// snapshot's remaining values. The third run moves no baseline counter: the cursor ends at the
// other store's run at 8 with the stream position at its message, so a new intake drains the
// deliveries and takes the next live move with no read. Where the third run's message is a part
// whose continuation the stream does not hold, that part is recorded as its own change all the same.
// Where the cursor marked the snapshot's store as no daemon of the project before the read, the good
// read's own store is recorded all the same and unmarked, while a message of another marked store
// between its messages stays skipped.
func TestAnotherRunOfTheSnapshotsChangedStoreIsRecordedWhereTheStreamHoldsIt(t *testing.T) {
	t.Parallel()
	const (
		thirdRun     = "6a2f9d14-8c3b-4e7a-b1d5-0e9c7f3a2b68"
		droppedStore = "d41e7b93-0a6c-4f25-8e1b-3c9f5a7d2e06"
		droppedRun   = "2c8b5e1f-7d3a-4b96-a0e4-9f1d6c3b8a57"
	)
	for _, tc := range []struct {
		name          string
		marked, split bool
	}{
		{name: "changed store"},
		{name: "a third run's part whose continuation is missing", split: true},
		{name: "changed store the cursor marked as no daemon of the project", marked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIntakeRig(t)
			daemon := newFakeDaemon(t, daemonState("INFRA", 200, planning("INFRA")))
			seedLegionProject(t, rig.database, "INFRA", daemon.URL)
			rig.start()
			rig.awaitStartingRead("INFRA")
			rig.stop()
			if position, _ := streamPositionOf(t, rig.database, "INFRA"); position == nil {
				t.Fatal("control: the starting read left INFRA's cursor no stream position")
			}
			if tc.marked {
				if _, err := rig.database.Pool.Exec(t.Context(), `
					update legion_event_cursors set foreign_state_ids = $2 where project = $1
				`, "INFRA", []string{otherStateID, droppedStore}); err != nil {
					t.Fatal(err)
				}
			}
			want := storedRows(t, rig.database, "INFRA")
			publish := func(run, store string, seq int, phase string) {
				rig.publishIn("INFRA", run, store, time.Now().UTC(), false, change(seq, "INFRA-1", moved("phase", phase)))
			}
			publish(otherRun, otherStateID, 5, "new store 5")
			rig.publishIn("INFRA", thirdRun, otherStateID, time.Now().UTC(), tc.split, change(1, "INFRA-1", moved("phase", "third run 1")))
			want = append(want, `INFRA-1/phase="new store 5"`, `INFRA-1/phase="third run 1"`)
			if tc.marked {
				publish(droppedRun, droppedStore, 3, "dropped store 3")
			}
			for seq := 6; seq <= 8; seq++ {
				phase := fmt.Sprintf("new store %d", seq)
				publish(otherRun, otherStateID, seq, phase)
				want = append(want, fmt.Sprintf("INFRA-1/phase=%q", phase))
			}
			at8 := int64(rig.lastStreamSeq())
			daemon.serves(daemonStateIn("INFRA", 8, inPhase("new store baseline"), otherStateID, otherRun))
			first := newIntake(rig.database.Pool, nil)
			first.clock, first.log, first.stored = rig.clock, rig.logger, rig.publisher
			var pending *wholeRead
			read, err := first.readWhole(t.Context(), readOf(ReadSource{Project: "INFRA", StateURL: daemon.URL}, ReadReasonGap), &pending)
			if err != nil || read == nil || read.failure != nil {
				t.Fatalf("the new store's read = %+v, %v", read, err)
			}
			want = append(want, `INFRA-1/phase="new store baseline"`)
			if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
				t.Fatalf("history across another run of the snapshot's store =\n%v\nwant\n%v", got, want)
			}
			position, _ := streamPositionOf(t, rig.database, "INFRA")
			c := cursorOf(t, rig.database, "INFRA")
			if c.lastSeq == nil || *c.lastSeq != 8 || c.run == nil || *c.run != otherRun || c.stateID == nil || *c.stateID != otherStateID ||
				position == nil || *position != at8 {
				t.Fatalf("the cursor is %s at stream position %s, want the new store's run at 8 at stream position %d", c, orNone(position), at8)
			}
			wantMarks := []string{}
			if tc.marked {
				wantMarks = []string{droppedStore}
			}
			if !slices.Equal(c.foreignStateIDs, wantMarks) {
				t.Errorf("the cursor marks %v as no daemon of the project, want %v", c.foreignStateIDs, wantMarks)
			}

			rig.start()
			publish(otherRun, otherStateID, 9, "live new store 9")
			rig.settled()
			want = append(want, `INFRA-1/phase="live new store 9"`)
			if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
				t.Errorf("history after a new intake's live move =\n%v\nwant\n%v", got, want)
			}
			if served := daemon.served(); served != 2 {
				t.Errorf("the daemon served %d reads, want the starting read and the new store's alone", served)
			}
			requireCaughtUp(t, rig.database, 9)
		})
	}
}

func TestAChangedStoreSnapshotPreservesRetainedMovesArrivingDuringFetch(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	want := storedRows(t, rig.database, "INFRA")
	daemon.serves(strings.ReplaceAll(strings.ReplaceAll(
		daemonState("INFRA", 8, inPhase("new store baseline")), rigStateID, otherStateID), rigRun, otherRun))
	release := daemon.holds(t)
	rig.clock.advance(ReadRetryAfter + time.Second)
	letRunner := rig.holdRunner("INFRA")
	want = append(want, rig.publishMoves(11, 11)...)
	rig.publishIn("INFRA", otherRun, otherStateID, time.Now().UTC(), false,
		change(5, "INFRA-1", moved("phase", "new store 5")))
	want = append(want, `INFRA-1/phase="new store 5"`)
	awaitWaiting(t, rig, "INFRA", 2)
	letRunner()
	daemon.awaitServed(t, "the new store's snapshot", 2)
	for seq := 6; seq <= 8; seq++ {
		phase := fmt.Sprintf("new store %d", seq)
		rig.publishIn("INFRA", otherRun, otherStateID, time.Now().UTC(), false,
			change(seq, "INFRA-1", moved("phase", phase)))
		want = append(want, fmt.Sprintf("INFRA-1/phase=%q", phase))
	}
	rig.publishIn("INFRA", otherRun, otherStateID, time.Now().UTC(), false,
		change(9, "INFRA-1", moved("phase", "live new store 9")))
	later := rig.publishMoves(13, 14)
	daemon.serves(strings.ReplaceAll(strings.ReplaceAll(
		daemonState("INFRA", 9, inPhase("live new store 9")), rigStateID, otherStateID), rigRun, otherRun))
	release()
	if !rig.runUntil(rig.acknowledgedAll, 2*ReadRetryAfter, 30*time.Second) {
		t.Fatalf("old-store deliveries did not settle after replacement: %s", cursorOf(t, rig.database, "INFRA"))
	}
	want = append(want, `INFRA-1/phase="live new store 9"`)
	want = append(want, later...)
	want = append(want, `INFRA-1/phase="live new store 9"`)
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("store replacement history =\n%v\nwant\n%v", got, want)
	}
	requireCaughtUp(t, rig.database, 9)
	if c := cursorOf(t, rig.database, "INFRA"); c.stateID == nil || *c.stateID != otherStateID {
		t.Errorf("store replacement cursor = %s, want the verified new store", c)
	}
}

func TestALongSnapshotReplayKeepsItsActualNATSDeliveryInProgress(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	rig.stop()
	want := append(storedRows(t, rig.database, "INFRA"), rig.publishMoves(12, 18)...)
	var retained []bus.StoredMessage
	for next := uint64(1); ; {
		message, err := rig.publisher.NextStoredMessage(t.Context(), infraLane, next)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		retained = append(retained, message)
		next = message.Sequence + 1
	}
	directory := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		server, err := natsserver.NewServer(&natsserver.Options{
			DontListen: true, NoSigs: true, NoLog: true, JetStream: true, StoreDir: directory,
		})
		if err != nil {
			t.Fatal(err)
		}
		server.Start()
		defer server.Shutdown()
		conn, err := natsgo.Connect(natsgo.DefaultURL, natsgo.InProcessServer(server), natsgo.NoReconnect())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		js, err := conn.JetStream()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := js.AddStream(&natsgo.StreamConfig{Name: "REPLAY", Subjects: []string{infraLane}, Storage: natsgo.MemoryStorage}, natsgo.Context(ctx)); err != nil {
			t.Fatal(err)
		}
		sub, err := js.SubscribeSync(infraLane, natsgo.Durable("held"), natsgo.ManualAck(), natsgo.AckWait(stateAckWait), natsgo.Context(ctx))
		if err != nil {
			t.Fatal(err)
		}
		defer sub.Unsubscribe()
		if _, err := js.Publish(infraLane, []byte("held delivery"), natsgo.Context(ctx)); err != nil {
			t.Fatal(err)
		}
		held, err := sub.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		intake := newIntake(rig.database.Pool, nil)
		intake.log = rig.logger
		intake.stored = interceptedStoredMessages{
			last: func(context.Context, string) (uint64, error) {
				return retained[len(retained)-1].Sequence, nil
			},
			next: func(_ context.Context, _ string, seq uint64) (bus.StoredMessage, error) {
				// Virtual time runs the real server's ack timer without wall-clock scheduling.
				synctest.Sleep(applyLastRetry + time.Second)
				for _, message := range retained {
					if message.Sequence >= seq {
						return message, nil
					}
				}
				return bus.StoredMessage{}, natsgo.ErrMsgNotFound
			}}
		sequence, stateID, run := int64(18), rigStateID, rigRun
		attempt := &messageAttempt{msg: held, pending: &wholeRead{
			source: daemon.URL, stateSeq: &sequence, stateID: &stateID, stateRun: &run,
			started: time.Now(), at: time.Now(),
		}}
		started := time.Now()
		if _, err := intake.makeRead(ctx, attempt, readOf(ReadSource{Project: "INFRA", StateURL: daemon.URL}, ReadReasonGap)); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(started); elapsed <= stateAckWait {
			t.Fatalf("replay lasted %s, want longer than the held delivery's ack wait", elapsed)
		}
		flush, cancel := context.WithTimeout(ctx, stateAckWait)
		defer cancel()
		if err := conn.FlushWithContext(flush); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		info, err := js.ConsumerInfo("REPLAY", "held", natsgo.Context(ctx))
		if err != nil {
			t.Fatal(err)
		}
		if pending, _, err := sub.Pending(); err != nil || pending != 0 || info.NumRedelivered != 0 || info.NumAckPending != 1 {
			t.Errorf("held delivery expired during replay: pending=%d, consumer=%+v, error=%v", pending, info, err)
		}
		if err := held.AckSync(natsgo.Context(ctx)); err != nil {
			t.Fatal(err)
		}
	})
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("long replay history = %v, want %v", got, want)
	}
	requireCaughtUp(t, rig.database, 18)
}

func TestASchemaReadThatFindsARestoredRunPreservesBothRetainedPrefixes(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 200, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	want := storedRows(t, rig.database, "INFRA")
	letRunner := rig.holdRunner("INFRA")
	want = append(want, rig.publishMoves(202, 203)...)
	for seq := 48; seq <= 50; seq++ {
		phase := fmt.Sprintf("restored %d", seq)
		rig.publishIn("INFRA", otherRun, rigStateID, time.Now().UTC(), false,
			change(seq, "INFRA-1", moved("phase", phase)))
		want = append(want, fmt.Sprintf("INFRA-1/phase=%q", phase))
	}
	awaitWaiting(t, rig, "INFRA", 5)
	daemon.serves(strings.Replace(daemonState("INFRA", 50, inPhase("restored baseline")), rigRun, otherRun, 1))
	rig.clock.advance(ReadRetryAfter + time.Second)
	var pending *wholeRead
	read, err := rig.intake.readWhole(t.Context(),
		readOf(ReadSource{Project: "INFRA", StateURL: daemon.URL}, ReadReasonSchema), &pending)
	if err != nil || read == nil || read.failure != nil {
		t.Fatalf("schema read of the restored run = %+v, %v", read, err)
	}
	want = append(want, `INFRA-1/phase="restored baseline"`)
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("schema rollover history = %v, want %v", got, want)
	}
	letRunner()
	rig.settled()
	requireCaughtUp(t, rig.database, 50)
}

func TestAReplayStoppedBeforeTheSnapshotRecordKeepsEveryDeferredLiveMove(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                        string
		store                       string
		cursor, before, after       int
		prefix, snapshot, liveFirst int
	}{
		{name: "changed store", store: otherStateID, cursor: 10, before: 11, after: 13, prefix: 5, snapshot: 8, liveFirst: 9},
		{name: "restored run in the same store", store: rigStateID, cursor: 200, before: 202, after: 203, prefix: 48, snapshot: 50, liveFirst: 51},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIntakeRig(t)
			daemon := newFakeDaemon(t, daemonState("INFRA", tc.cursor, planning("INFRA")))
			seedLegionProject(t, rig.database, "INFRA", daemon.URL)
			rig.start()
			rig.awaitStartingRead("INFRA")
			rig.stop()
			want := storedRows(t, rig.database, "INFRA")
			want = append(want, rig.publishMoves(tc.before, tc.before)...)
			for seq := tc.prefix; seq <= tc.snapshot; seq++ {
				phase := fmt.Sprintf("new run %d", seq)
				rig.publishIn("INFRA", otherRun, tc.store, time.Now().UTC(), false,
					change(seq, "INFRA-1", moved("phase", phase)))
				want = append(want, fmt.Sprintf("INFRA-1/phase=%q", phase))
			}
			source := ReadSource{Project: "INFRA", StateURL: daemon.URL}
			owed := readOf(source, ReadReasonStore)
			first := newIntake(rig.database.Pool, nil)
			first.clock, first.log, first.stored = rig.clock, rig.logger, rig.publisher
			daemon.serves(daemonStateIn("INFRA", tc.snapshot, inPhase("unrecorded snapshot"), tc.store, otherRun))
			release := daemon.holds(t)
			rig.clock.advance(ReadRetryAfter + time.Second)
			floor, started := first.streamFloor(t.Context()), rig.clock.Now().UTC()
			if err := writeReadStart(t.Context(), rig.database.Pool, "INFRA", started); err != nil {
				t.Fatal(err)
			}
			answer := make(chan *wholeRead, 1)
			go func() { answer <- first.fetchWhole(t.Context(), source, started) }()
			daemon.awaitServed(t, "the snapshot captured before the deferred live suffix", 2)
			var live []string
			var boundary int64
			for seq := tc.liveFirst; seq <= tc.liveFirst+1; seq++ {
				phase := fmt.Sprintf("new run %d", seq)
				rig.publishIn("INFRA", otherRun, tc.store, time.Now().UTC(), false,
					change(seq, "INFRA-1", moved("phase", phase)))
				if seq == tc.liveFirst {
					boundary = int64(rig.lastStreamSeq()) - 1
				}
				live = append(live, fmt.Sprintf("INFRA-1/phase=%q", phase))
			}
			later := rig.publishMoves(tc.after, tc.after+1)
			release()
			read := testwait.Receive(t, "the captured snapshot before recording it", answer)
			read.floor = floor
			if read.failure != nil {
				t.Fatal(read.failure)
			}
			if err := first.replaySnapshot(t.Context(), owed, read); err != nil {
				t.Fatal(err)
			}
			if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
				t.Errorf("history before the unrecorded snapshot = %v, want %v", got, want)
			}
			if position, _ := streamPositionOf(t, rig.database, "INFRA"); position == nil || *position > boundary {
				t.Errorf("durable stream position = %s, want no later than %d before the unapplied live suffix", orNone(position), boundary)
			}
			if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 1 {
				t.Fatalf("whole reads = %v, want no snapshot record before the stop", reads)
			}
			rig.clock.advance(ReadRetryAfter + time.Second)
			last := tc.liveFirst + 1
			daemon.serves(daemonStateIn("INFRA", last, inPhase(fmt.Sprintf("new run %d", last)), tc.store, otherRun))
			second := newIntake(rig.database.Pool, nil)
			second.clock, second.log, second.stored = rig.clock, rig.logger, rig.publisher
			var pending *wholeRead
			recorded, err := second.readWhole(t.Context(), owed, &pending)
			if err != nil || recorded == nil || recorded.failure != nil {
				t.Fatalf("the new intake's recovery read = %+v, %v", recorded, err)
			}
			want = append(want, live...)
			want = append(want, later...)
			want = append(want, live[len(live)-1])
			if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
				t.Errorf("history after a new intake = %v, want %v", got, want)
			}
			requireCaughtUp(t, rig.database, int64(last))
			daemon.serves(daemonStateIn("INFRA", last+1, inPhase("later live progress"), tc.store, otherRun))
			rig.start()
			rig.publishIn("INFRA", otherRun, tc.store, time.Now().UTC(), false,
				change(last+1, "INFRA-1", moved("phase", "later live progress")))
			if !rig.runUntil(func() bool {
				c := cursorOf(t, rig.database, "INFRA")
				return rig.acknowledgedAll() && c.lastSeq != nil && *c.lastSeq == int64(last+1) && !c.readOwed
			}, 2*ReadRetryAfter, 30*time.Second) {
				t.Fatalf("the new run did not resume live deliveries: %s", cursorOf(t, rig.database, "INFRA"))
			}
			want = append(want, `INFRA-1/phase="later live progress"`)
			if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
				t.Errorf("history after live progress = %v, want %v", got, want)
			}
		})
	}
}

func TestADeferredCrossBaselineSnapshotRetriesInOrderAndRetiresTheAddress(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                        string
		store                       string
		cursor, before, after       int
		prefix, snapshot, liveFirst int
	}{
		{name: "changed store", store: otherStateID, cursor: 10, before: 11, after: 13, prefix: 5, snapshot: 8, liveFirst: 9},
		{name: "restored run in the same store", store: rigStateID, cursor: 200, before: 202, after: 203, prefix: 48, snapshot: 50, liveFirst: 51},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIntakeRig(t)
			daemon := newFakeDaemon(t, daemonState("INFRA", tc.cursor, planning("INFRA")))
			seedTypedProject(t, rig.database, "INFRA", daemon.URL)
			// The starting read waits this out before it reads the address; each later bus answer has it
			// to begin, so no answer falls back to the address the test says the read never takes.
			rig.acceptBound = 3 * time.Second
			daemons := rig.snapshotDaemons()
			rig.start()
			rig.awaitStartingRead("INFRA")
			if retiredAt(t, rig.database, "INFRA") != nil {
				t.Fatal("the address retired before a daemon answered over the bus")
			}
			want := storedRows(t, rig.database, "INFRA")
			answerIn := func(body string, seq int) snapshotAnswer {
				answer := wholeAnswer(t, body, seq, 1)
				return func(request snapshotRequestSeen) []map[string]any {
					messages := answer(request)
					for _, message := range messages {
						message["run"], message["stateId"] = otherRun, tc.store
					}
					return messages
				}
			}
			first := answerIn(daemonStateIn("INFRA", tc.snapshot, inPhase("deferred snapshot value"), tc.store, otherRun), tc.snapshot)
			last := tc.liveFirst + 1
			laterAnswer := answerIn(daemonStateIn("INFRA", last, inPhase(fmt.Sprintf("new run %d", last)), tc.store, otherRun), last)
			asked, release := make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			daemons.answer("INFRA", func(request snapshotRequestSeen) []map[string]any {
				if calls.Add(1) == 1 {
					messages := first(request)
					rig.mustPublishSnapshot("INFRA", messages[0])
					close(asked)
					<-release
					return messages[1:]
				}
				return laterAnswer(request)
			})
			rig.clock.advance(ReadRetryAfter + time.Second)
			letRunner := rig.holdRunner("INFRA")
			want = append(want, rig.publishMoves(tc.before, tc.before)...)
			for seq := tc.prefix; seq <= tc.snapshot; seq++ {
				phase := fmt.Sprintf("new run %d", seq)
				rig.publishIn("INFRA", otherRun, tc.store, time.Now().UTC(), false,
					change(seq, "INFRA-1", moved("phase", phase)))
				want = append(want, fmt.Sprintf("INFRA-1/phase=%q", phase))
			}
			awaitWaiting(t, rig, "INFRA", tc.snapshot-tc.prefix+2)
			letRunner()
			testwait.Receive(t, "the good bus answer's acceptance before publishing its live suffix", asked)
			var live []string
			for seq := tc.liveFirst; seq <= last; seq++ {
				phase := fmt.Sprintf("new run %d", seq)
				rig.publishIn("INFRA", otherRun, tc.store, time.Now().UTC(), false,
					change(seq, "INFRA-1", moved("phase", phase)))
				live = append(live, fmt.Sprintf("INFRA-1/phase=%q", phase))
			}
			tail := rig.publishMoves(tc.after, tc.after+1)
			close(release)
			reads := rig.awaitWholeReadsOf("INFRA", 2)
			rig.settledHolding(1)
			rig.drained("INFRA")
			if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
				t.Fatalf("the deferred read crossed the live boundary: got %v, want %v", got, want)
			}
			if !reads[1].ok {
				t.Fatalf("a good bus answer was recorded as failed: %v", reads[1])
			}
			line := rig.wholeReadLinesOf("INFRA", 2)[1]
			if line["deferred"] != true || line["ok"] != true || line["transport"] != transportSnapshot || line["rows"] != float64(0) {
				t.Errorf("the deferred good read's log = %v", line)
			}
			if retiredAt(t, rig.database, "INFRA") == nil || daemon.served() != 1 {
				t.Errorf("deferred bus answer: retired=%v, address reads=%d; want retirement and no fallback after the starting read",
					retiredAt(t, rig.database, "INFRA"), daemon.served())
			}
			_, position, _, err := rig.intake.position(t.Context(), "INFRA")
			if err != nil || position.lastReadStartedAt == nil || position.readHolder == nil {
				t.Fatalf("the deferred read has no ordinary holder/start: %+v, %v", position, err)
			}
			started := *position.lastReadStartedAt
			rig.clock.advance(ReadRetryAfter / 2)
			rig.drained("INFRA")
			if calls.Load() != 1 {
				t.Fatalf("the deferred read fetched again before its ordinary retry was due: %d reads", calls.Load())
			}
			if !rig.runUntil(func() bool {
				c := cursorOf(t, rig.database, "INFRA")
				return rig.acknowledgedAll() && c.lastSeq != nil && *c.lastSeq == int64(last) && !c.readOwed
			}, 2*ReadRetryAfter, 30*time.Second) {
				t.Fatalf("the deferred read did not finish through its ordinary retry: %s", cursorOf(t, rig.database, "INFRA"))
			}
			if served := daemon.served(); served != 1 {
				t.Fatalf("the address served %d reads, want the starting read's alone: a bus answer fell back to it", served)
			}
			want = append(want, live...)
			want = append(want, tail...)
			want = append(want, live[len(live)-1])
			if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
				t.Fatalf("history after the budgeted retry = %v, want %v", got, want)
			}
			_, position, _, err = rig.intake.position(t.Context(), "INFRA")
			if err != nil || position.lastReadStartedAt == nil || position.lastReadStartedAt.Before(started.Add(ReadRetryAfter)) {
				t.Errorf("the retry bypassed the whole-read interval: %+v, %v", position, err)
			}
			if calls.Load() != 2 || len(wholeReadsOf(t, rig.database, "INFRA")) != 3 {
				t.Errorf("snapshot fetches=%d, whole reads=%v; want the starting read and two budgeted bus reads",
					calls.Load(), wholeReadsOf(t, rig.database, "INFRA"))
			}
			rig.publishIn("INFRA", otherRun, tc.store, time.Now().UTC(), false,
				change(last+1, "INFRA-1", moved("phase", "later live progress")))
			rig.settled()
			want = append(want, `INFRA-1/phase="later live progress"`)
			if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
				t.Errorf("history after queued old copies drained and live progress resumed = %v, want %v", got, want)
			}
			requireCaughtUp(t, rig.database, int64(last+1))
		})
	}
}

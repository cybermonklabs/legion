package legion

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testwait"
)

// This file holds the tests of a good snapshot's replay of the retained state messages past the
// cursor (replaySnapshot): each recorded as its own change across a missing sequence or part, a
// restored run, a third run and a changed store, and a replay that is long, stopped or deferred.

// TestAGoodGapSnapshotReplaysRetainedMovesPastTheMissingSequence: the stream never holds 11, but
// it holds 12 and 13, each a move of its own. The gap read's snapshot at 13 stands in for the
// missing 11 alone: 12 and 13 are each recorded as their own change, not merged into the snapshot.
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
		t.Errorf("rows across the missing 11 = %v, want %v", got, want)
	}
	requireCaughtUp(t, rig.database, 13)
}

// TestASnapshotReplaysMovesCommittedAfterItsPreReadFill: 14 and 15 reach the stream while the
// daemon holds its answer to the gap read, after the fill before that read stopped at the missing
// 11. Each of the four moves, 12 to 15, is recorded as its own change.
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

// TestAGoodSnapshotRecordsSurvivingSplitPartsAcrossAMissingPart: the first part of a transaction
// the daemon split, at 11, is held; its second part, 12, never reaches the stream, and 13 is a later
// transaction. The snapshot at 13 lets the read record the held part of 11 before 13, rather than
// delete it.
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
	after := current.afterRead(owed, failed, current.outcomeOf(owed, failed), replayResult{})
	if !slices.Equal(after.readReasons, []string{ReadReasonStore}) {
		t.Fatalf("failed store read owes %v, want store rather than retry", after.readReasons)
	}
	answerSeq := int64(20)
	good := &wholeRead{source: BusIdentity, started: failed.started.Add(ReadRetryAfter),
		stateID: &stateID, stateSeq: &answerSeq}
	retry := readOf(source, after.readReasons[0])
	if after.outcomeOf(retry, good) != readKept {
		t.Fatal("the store read's successful retry would move over retained transitions")
	}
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
	at50 := int64(rig.storedSeq())
	daemon.serves(daemonStateIn("INFRA", 50, inPhase("restored baseline"), rigStateID, otherRun))
	first := directIntake(rig)
	var pending fetchedRead
	read, _, err := first.readWhole(t.Context(), readOf(ReadSource{Project: "INFRA", StateURL: daemon.URL}, ReadReasonGap), nil, &pending)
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
	at50 := int64(rig.storedSeq())
	daemon.serves(daemonStateIn("INFRA", 50, inPhase("restored baseline"), rigStateID, otherRun))
	release := daemon.holds(t)
	first := directIntake(rig)
	recorded := make(chan error, 1)
	go func() {
		var pending fetchedRead
		read, _, err := first.readWhole(t.Context(), readOf(ReadSource{Project: "INFRA", StateURL: daemon.URL}, ReadReasonGap), nil, &pending)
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
			at8 := int64(rig.storedSeq())
			daemon.serves(daemonStateIn("INFRA", 8, inPhase("new store baseline"), otherStateID, otherRun))
			first := directIntake(rig)
			var pending fetchedRead
			read, _, err := first.readWhole(t.Context(), readOf(ReadSource{Project: "INFRA", StateURL: daemon.URL}, ReadReasonGap), nil, &pending)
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
	var retained []storedMessage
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
			next: func(_ context.Context, _ string, seq uint64) (storedMessage, error) {
				// Virtual time runs the real server's ack timer without wall-clock scheduling.
				synctest.Sleep(applyLastRetry + time.Second)
				for _, message := range retained {
					if message.Sequence >= seq {
						return message, nil
					}
				}
				return storedMessage{}, natsgo.ErrMsgNotFound
			}}
		sequence, stateID, run := int64(18), rigStateID, rigRun
		attempt := &messageAttempt{msg: held, pending: fetchedRead{read: &wholeRead{
			source: daemon.URL, stateSeq: &sequence, stateID: &stateID, stateRun: &run,
			started: time.Now(), at: time.Now(),
		}}}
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
	var pending fetchedRead
	read, _, err := rig.intake.readWhole(t.Context(),
		readOf(ReadSource{Project: "INFRA", StateURL: daemon.URL}, ReadReasonSchema), nil, &pending)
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
			daemon.serves(daemonStateIn("INFRA", tc.snapshot, inPhase("unrecorded snapshot"), tc.store, otherRun))
			release := daemon.holds(t)
			rig.clock.advance(ReadRetryAfter + time.Second)
			// The real read, stopped between the replay's commits and the snapshot's record.
			ctx, stop := context.WithCancel(t.Context())
			first := directIntake(rig, func(in *Intake) { in.replayed = stop })
			stopped := make(chan error, 1)
			go func() {
				var pending fetchedRead
				_, _, err := first.readWhole(ctx, owed, nil, &pending)
				stopped <- err
			}()
			daemon.awaitServed(t, "the snapshot captured before the deferred live suffix", 2)
			var live []string
			var boundary int64
			for seq := tc.liveFirst; seq <= tc.liveFirst+1; seq++ {
				phase := fmt.Sprintf("new run %d", seq)
				rig.publishIn("INFRA", otherRun, tc.store, time.Now().UTC(), false,
					change(seq, "INFRA-1", moved("phase", phase)))
				if seq == tc.liveFirst {
					boundary = int64(rig.storedSeq()) - 1
				}
				live = append(live, fmt.Sprintf("INFRA-1/phase=%q", phase))
			}
			later := rig.publishMoves(tc.after, tc.after+1)
			release()
			if err := testwait.Receive(t, "the read the stop ends before its record", stopped); !errors.Is(err, context.Canceled) {
				t.Fatalf("the read stopped after its replay answered %v, want the stop", err)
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
			second := directIntake(rig)
			var pending fetchedRead
			recorded, _, err := second.readWhole(t.Context(), owed, nil, &pending)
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

package legion

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAReadMadeAgainAfterItsRecordFailedRecordsNoOldRowAsAMove: a legacy cursor at A 50; the
// snapshot is T 5, of another store. While the daemon holds the read, T 4 and C 45 reach the
// stream. The replay records T 4, which is above the read's floor and so after the baseline, and
// that commit gives the cursor its first stream position; it passes C 45, of the cursor's store and
// another run below its sequence, as a late row the baseline holds. The database then refuses the
// read's record, and the failed read's record in its place, and the read is made again three ways.
// The same intake makes it from its pending result: that read's replay is done already
// (replayResult.done), so it is not made again against the cursor the first replay's commit gave a
// stream position, past which C 45 would be a new move. A fresh intake, as a stop of the process
// between that commit and the read's record leaves it, makes it with no pending result: the commit
// of T 4 kept the baseline, which the stream does not place, and marked the position it gave the
// cursor (cursor.unplacedSeq), so this read's replay judges C 45 as a late row again. In the third,
// T 4 alone reaches the stream during the read; after the failed record, A 40, a message of the
// cursor's run below its sequence published again, and then C 45 reach it, and the rig's intake
// takes over: the fill before its read passes A 40, at or below the cursor, and moves the stream
// position to it, a message that does not place the baseline either, so the mark moves with it;
// the fill stops at C 45, a lower counter of another run, and the read it owes judges C 45 as a
// late row. A 40 is below C 45, so the store's order shows no step down before C 45 (storeOrder).
// INFRA-1's history holds T 4 and the snapshot, and no row of C 45. The control refuses nothing.
func TestAReadMadeAgainAfterItsRecordFailedRecordsNoOldRowAsAMove(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		fault, fresh, delivered bool
	}{
		{name: "the record fails twice and the same intake makes the read again", fault: true},
		{name: "the record fails twice and a fresh intake makes the read again", fault: true, fresh: true},
		{name: "the record fails twice and a fresh intake's fill passes A 40 before it makes the read again", fault: true, delivered: true},
		{name: "no fault (control)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig, daemon := legacyCursorAt50(t)
			makeLegacy(t, rig)
			daemon.serves(daemonStateIn("INFRA", 5, inPhase("t 5"), otherStateID, otherRun))
			rig.clock.advance(ReadRetryAfter + time.Second)
			if tc.fault {
				failTheReadsRecordTwice(t, rig)
			}
			release := daemon.holds(t)
			in := directIntake(rig)
			owed := readOf(infraSource(t, rig), ReadReasonGap)
			var pending fetchedRead
			type answer struct {
				read *wholeRead
				err  error
			}
			done := make(chan answer, 1)
			before := daemon.served()
			go func() {
				read, _, err := in.readWhole(ctx, owed, nil, &pending)
				done <- answer{read, err}
			}()
			daemon.awaitServed(t, "the read the daemon holds", before+1)
			stream, later := slices.Concat(lineageMoves("t", 4, 4), lineageMoves("c", 45, 45)), []lineagePoint(nil)
			if tc.delivered {
				stream, later = lineageMoves("t", 4, 4), slices.Concat(lineageMoves("a", 40, 40), lineageMoves("c", 45, 45))
			}
			publishLineage(rig, stream)
			release()
			first := testwait.Receive(t, "the first read", done)
			switch {
			case !tc.fault:
				if first.err != nil || first.read == nil || first.read.failure != nil {
					t.Fatalf("the read = %+v, %v; want a good read", first.read, first.err)
				}
			case first.err == nil:
				t.Fatalf("control: the read's record was not refused: %+v", first.read)
			case tc.delivered:
				a40 := publishLineage(rig, later)[0]
				takeOverTo(t, rig, otherStateID, 5)
				if !slices.ContainsFunc(rig.logRecords(fillLine), func(record map[string]any) bool {
					taken, _ := record["taken"].(float64)
					return record["project"] == "INFRA" && record["from"] == float64(a40) && taken > 0
				}) {
					t.Fatalf("control: no fill of INFRA started at A 40, stream sequence %d, and passed it (fill lines %v)", a40,
						rig.logRecords(fillLine))
				}
			default:
				again := in
				if tc.fresh {
					again, pending = directIntake(rig), fetchedRead{}
				}
				if read, _, err := again.readWhole(ctx, owed, nil, &pending); err != nil || read == nil || read.failure != nil {
					t.Fatalf("the read made again = %+v, %v; want a good read", read, err)
				}
			}
			if got, want := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase), []string{`"planning"`, `"t 4"`, `"t 5"`}; !slices.Equal(got, want) {
				t.Logf("the intakes' log:\n%s", rig.logs.String())
				t.Errorf("INFRA-1's phase history is %v, want %v: the read made again recorded C 45, a row the baseline holds, as a move",
					got, want)
			}
		})
	}
}

// TestAReadAFreshProcessMakesAfterAStopRecordsNoRowItsMarkKeepsLate: the read of
// stopAfterTheReplaysCommit, with C 45 after T 4: its replay passes C 45, of the cursor's store and
// another run below its sequence, as a late row the baseline holds, and the process stops before
// the read's record. A fresh intake takes over, and its fill, its deliveries and the read the stop
// left owed run as after any restart. The replay's commit marked the position it gave the cursor,
// so the stream still does not place the baseline (cursor.baselineUnplaced): the fill stops at
// C 45 (cursor.lowerRun), and the read judges C 45 as a late row again. INFRA-1's history holds T 4
// and the snapshot, and no row of C 45. The control takes the mark away after the stop, as a build
// that writes no mark leaves the cursor: the read then takes the position as one that places the
// baseline, so C 45, stored past it, as a move, and records it.
func TestAReadAFreshProcessMakesAfterAStopRecordsNoRowItsMarkKeepsLate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		marked bool
		want   []string
	}{
		{name: "the mark stands", marked: true, want: []string{`"planning"`, `"t 4"`, `"t 5"`}},
		{name: "the mark taken away (control)", want: []string{`"planning"`, `"t 4"`, `"c 45"`, `"t 5"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, daemon := legacyCursorAt50(t)
			stopAfterTheReplaysCommit(t, rig, daemon, slices.Concat(lineageMoves("t", 4, 4), lineageMoves("c", 45, 45)))
			if !tc.marked {
				if _, err := rig.database.Pool.Exec(t.Context(), `update legion_event_cursors set unplaced_seq = null where project = 'INFRA'`); err != nil {
					t.Fatalf("take INFRA's mark away: %v", err)
				}
			}
			takeOverTo(t, rig, otherStateID, 5)
			if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, tc.want) {
				t.Logf("the intakes' log:\n%s", rig.logs.String())
				t.Errorf("INFRA-1's phase history is %v, want %v", got, tc.want)
			}
		})
	}
}

// TestAnEarlierBuildsMoveOfTheBaselineClearsTheMarkSoTheReadRecordsWhatFollows: the read of
// stopAfterTheReplaysCommit, with T 4 alone, marks the position it gives the cursor, and the process
// stops before the read's record. Dispatch is then rolled back. An earlier build takes A 51 to A 55,
// which reach the stream after C 52, and writes the cursor's move to A 55 as such a build writes it:
// last_seq and run, and neither stream_seq, which the stream position's trigger keeps for a move
// forward, nor unplaced_seq. Rolled forward, a fresh intake takes over: its fill stops at C 52, of
// another run below the cursor's new sequence (cursor.lowerRun), and the read it owes, of the daemon
// at A 55, replays the stream past the cursor's position. The trigger of migration 20261215052812
// (legion_event_cursors_baseline_moved) cleared the mark with the move, so the read takes that
// position as it takes the position of any cursor an earlier build moved, one past which every
// message was stored after the baseline, and records C 52. The same trigger clears the cursor's
// read floor (read_floor), which each row checks too. The control drops the trigger before the
// earlier build's write: the mark stays on a baseline it was not set under, the read judges C 52 a
// late row of A 55's baseline and passes it unrecorded, and that move is lost.
func TestAnEarlierBuildsMoveOfTheBaselineClearsTheMarkSoTheReadRecordsWhatFollows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		trigger bool
		want    []string
	}{
		{name: "the trigger clears the mark", trigger: true, want: []string{`"planning"`, `"t 4"`, `"c 52"`, `"a 55"`}},
		{name: "the trigger dropped (control)", want: []string{`"planning"`, `"t 4"`, `"a 55"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig, daemon := legacyCursorAt50(t)
			t4 := int64(stopAfterTheReplaysCommit(t, rig, daemon, lineageMoves("t", 4, 4))[0])
			if !tc.trigger {
				if _, err := rig.database.Pool.Exec(ctx, `drop trigger legion_event_cursors_baseline_moved on legion_event_cursors`); err != nil {
					t.Fatalf("drop the trigger that clears the mark: %v", err)
				}
			}
			floor := readFloorOf(t, rig)
			if floor == nil {
				t.Fatal("control: the stopped read left INFRA's cursor no read floor")
			}
			publishLineage(rig, slices.Concat(lineageMoves("c", 52, 52), lineageMoves("a", 51, 55)))
			if _, err := rig.database.Pool.Exec(ctx, `update legion_event_cursors set last_seq = 55, run = $1 where project = 'INFRA'`, rigRun); err != nil {
				t.Fatalf("write INFRA's move to A 55 as an earlier build writes it: %v", err)
			}
			wantMark, wantFloor := &t4, floor
			if tc.trigger {
				wantMark, wantFloor = nil, nil
			}
			if position, mark := markOf(t, rig); position == nil || *position != t4 || orNone(mark) != orNone(wantMark) {
				t.Fatalf("control: after the earlier build's write INFRA's stream position is %s with mark %s, want T 4's %d with mark %s",
					orNone(position), orNone(mark), t4, orNone(wantMark))
			}
			if got := readFloorOf(t, rig); orNone(got) != orNone(wantFloor) {
				t.Fatalf("control: after the earlier build's write INFRA's read floor is %s, want %s", orNone(got), orNone(wantFloor))
			}
			daemon.serves(daemonStateIn("INFRA", 55, inPhase("a 55"), rigStateID, rigRun))
			takeOverTo(t, rig, rigStateID, 55)
			if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, tc.want) {
				t.Logf("the intakes' log:\n%s", rig.logs.String())
				t.Errorf("INFRA-1's phase history is %v, want %v", got, tc.want)
			}
		})
	}
}

// TestAFillMovesTheMarkOnlyPastAMessageThatDoesNotPlaceTheBaseline: INFRA's cursor stands at A 50,
// and a fill passes a message of the cursor's run at or below its sequence, which moves the stream
// position to it and no cursor (Intake.fillOne). Where the position is marked (cursor.marked), A 40
// does not place the baseline either, so the mark moves with the position; A 50, the cursor's own
// message (cursor.owns), places it, so the move leaves no mark. Where the cursor has no stream
// position, the fill places the baseline before it takes a message (placeFill): with A 50 and then
// A 49 retained, it starts at A 49, after the cursor's own message (stepOwn), which places the
// baseline, so the position it gives there is not marked; A 48, which reaches the stream only once
// the fill's survey has read it, places nothing, so the position it gives there is marked.
func TestAFillMovesTheMarkOnlyPastAMessageThatDoesNotPlaceTheBaseline(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		marked         bool
		retained, late []lineagePoint
		wantMarked     bool
	}{
		{name: "a marked position, and A 40", marked: true, retained: lineageMoves("a", 40, 40), wantMarked: true},
		{name: "a marked position, and A 50, the cursor's own", marked: true, retained: lineageMoves("a", 50, 50)},
		{name: "no position, and A 50 then A 49", retained: slices.Concat(lineageMoves("a", 50, 50), lineageMoves("a", 49, 49))},
		{name: "no position, and A 48 after the survey", late: lineageMoves("a", 48, 48), wantMarked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig, _ := legacyCursorAt50(t)
			if tc.marked {
				// T 4, of another store, stands for the message whose record by a replay marked the
				// position.
				t4 := publishLineage(rig, lineageMoves("t", 4, 4))[0]
				if _, err := rig.database.Pool.Exec(ctx, `update legion_event_cursors set stream_seq = $1, unplaced_seq = $1
					where project = 'INFRA'`, int64(t4)); err != nil {
					t.Fatalf("mark INFRA's stream position: %v", err)
				}
			} else {
				makeLegacy(t, rig)
			}
			seqs := publishLineage(rig, tc.retained)
			var published atomic.Bool
			in := directIntake(rig, func(in *Intake) {
				in.stored = interceptedStoredMessages{storedMessages: rig.publisher,
					next: func(ctx context.Context, subject string, seq uint64) (storedMessage, error) {
						// With nothing retained the survey reads no message, so the first read is past it.
						if len(tc.late) > 0 && published.CompareAndSwap(false, true) {
							seqs = append(seqs, publishLineage(rig, tc.late)...)
						}
						return rig.publisher.NextStoredMessage(ctx, subject, seq)
					}}
			})
			if _, err := in.fill(ctx, nil, "INFRA", stateSubject, 0); err != nil {
				t.Fatalf("fill INFRA's cursor: %v", err)
			}
			passed := int64(seqs[len(seqs)-1])
			position, mark := markOf(t, rig)
			if position == nil || *position != passed {
				t.Fatalf("control: the fill left INFRA's stream position at %s, want the message it passed last, at %d", orNone(position), passed)
			}
			if marked := mark != nil && *mark == *position; marked != tc.wantMarked {
				t.Errorf("INFRA's stream position %d is marked %v (mark %s), want %v", *position, marked, orNone(mark), tc.wantMarked)
			}
		})
	}
}

// TestAReadThatMovesTheCursorClearsTheMarkOfAnUnrecordedReplay: a cursor at A 50 whose stream
// position, 7, a replay of an unrecorded read gave it under a baseline the stream does not place
// (cursor.unplacedSeq). A good read that moves the cursor to the very baseline it had, A 50 in the
// same store and run, with a floor below 7, leaves the stream position at 7, and the column's
// trigger sees no baseline move; the read placed that baseline in the stream all the same, so it
// clears the mark. A read that keeps the cursor and a deferred read keep it.
func TestAReadThatMovesTheCursorClearsTheMarkOfAnUnrecordedReplay(t *testing.T) {
	t.Parallel()
	url, store, run, seq, position, floor := "http://daemon", rigStateID, rigRun, int64(50), int64(7), int64(3)
	marked := emptyCursor()
	marked.exists, marked.stateURL, marked.stateID, marked.run, marked.lastSeq = true, url, &store, &run, &seq
	marked.streamSeq, marked.unplacedSeq, marked.readReasons = &position, &position, []string{ReadReasonGap}
	read := &wholeRead{source: url, stateID: &store, stateRun: &run, stateSeq: &seq, floor: &floor, started: time.Now()}
	owed := readOf(ReadSource{Project: "INFRA", StateURL: url}, ReadReasonGap)
	if !marked.baselineUnplaced() {
		t.Fatal("control: the cursor's mark does not count")
	}
	for _, tc := range []struct {
		name   string
		came   readOutcome
		marked bool
	}{
		{name: "a read that moves the cursor to the baseline and the position it had", came: readMoved},
		{name: "a read that keeps the cursor (control)", came: readKept, marked: true},
		{name: "a deferred read (control)", came: readDeferred, marked: true},
	} {
		next := marked.afterRead(owed, read, tc.came, replayResult{})
		if next.streamSeq == nil || *next.streamSeq != position {
			t.Errorf("%s: the stream position is %s, want %d", tc.name, orNone(next.streamSeq), position)
		}
		if got := next.baselineUnplaced(); got != tc.marked {
			t.Errorf("%s: the stream does not place the baseline %v, want %v (mark %s)", tc.name, got, tc.marked, orNone(next.unplacedSeq))
		}
	}
}

// stopAfterTheReplaysCommit makes a read of INFRA, whose cursor stands at A 50 with no stream
// position, of the snapshot T 5, of another store, and the daemon holds it while during reaches the
// stream, T 4 first. The read's replay records T 4, which is above the read's floor and so after
// the baseline, and that commit gives the cursor its first stream position, marked
// (cursor.unplacedSeq), and owes the read for retry; then the process stops, between the replay's
// commits and the read's record (Intake.replayed). It answers during's stream sequences.
func stopAfterTheReplaysCommit(t *testing.T, rig *intakeRig, daemon *fakeDaemon, during []lineagePoint) []uint64 {
	t.Helper()
	makeLegacy(t, rig)
	daemon.serves(daemonStateIn("INFRA", 5, inPhase("t 5"), otherStateID, otherRun))
	rig.clock.advance(ReadRetryAfter + time.Second)
	release := daemon.holds(t)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	in := directIntake(rig, func(in *Intake) { in.replayed = stop })
	owed := readOf(infraSource(t, rig), ReadReasonGap)
	done := make(chan error, 1)
	before := daemon.served()
	go func() {
		var pending fetchedRead
		_, _, err := in.readWhole(ctx, owed, nil, &pending)
		done <- err
	}()
	daemon.awaitServed(t, "the read the daemon holds", before+1)
	seqs := publishLineage(rig, during)
	release()
	if err := testwait.Receive(t, "the read the stop ends", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("control: the read answered %v, want the stop between its replay's commits and its record", err)
	}
	if position, mark := markOf(t, rig); position == nil || mark == nil || *position != int64(seqs[0]) || *mark != *position {
		t.Fatalf("control: after the stop INFRA's stream position is %s with mark %s, want both at T 4's %d", orNone(position),
			orNone(mark), seqs[0])
	}
	if c := cursorOf(t, rig.database, "INFRA"); !c.readOwed {
		t.Fatalf("control: the stopped read left INFRA's cursor owing no read: %s", c)
	}
	return seqs
}

// takeOverTo starts the rig's intake, a fresh process, once the read the stop left owed is due, and
// waits until it has acknowledged every message and INFRA's cursor stands at seq in store, owing
// nothing.
func takeOverTo(t *testing.T, rig *intakeRig, store string, seq int64) {
	t.Helper()
	rig.clock.advance(ReadRetryAfter + time.Second)
	rig.start()
	if !rig.runUntil(func() bool {
		c := cursorOf(t, rig.database, "INFRA")
		return rig.acknowledgedAll() && c.stateID != nil && *c.stateID == store && c.lastSeq != nil && *c.lastSeq == seq && !c.readOwed
	}, 2*ReadRetryAfter, 30*time.Second) {
		t.Logf("the intakes' log:\n%s", rig.logs.String())
		t.Fatalf("INFRA's cursor never settled at %d of store %s owing nothing: it is %s", seq, store, cursorOf(t, rig.database, "INFRA"))
	}
	rig.drained("INFRA")
}

// markOf is INFRA's stream position and its mark (stream_seq, unplaced_seq), each nil for none.
func markOf(t *testing.T, rig *intakeRig) (position, mark *int64) {
	t.Helper()
	if err := rig.database.Pool.QueryRow(t.Context(), `select stream_seq, unplaced_seq from legion_event_cursors where project = 'INFRA'`).
		Scan(&position, &mark); err != nil {
		t.Fatalf("read INFRA's stream position and mark: %v", err)
	}
	return position, mark
}

// readFloorOf is INFRA's read floor (read_floor), nil for none.
func readFloorOf(t *testing.T, rig *intakeRig) *int64 {
	t.Helper()
	var floor *int64
	if err := rig.database.Pool.QueryRow(t.Context(), `select read_floor from legion_event_cursors where project = 'INFRA'`).Scan(&floor); err != nil {
		t.Fatalf("read INFRA's read floor: %v", err)
	}
	return floor
}

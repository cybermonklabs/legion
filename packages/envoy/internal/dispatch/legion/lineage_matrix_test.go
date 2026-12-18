package legion

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lineageUnplacedLine is the WARN line of the retained state messages a scan of a cursor whose
// baseline the stream does not place can place neither before nor after that baseline, which the
// intake passes unapplied: it names the project, why (reason), the stream sequences of the first
// and the last of them (from, through) and their count (messages).
const lineageUnplacedLine = "legion intake: retained state messages that nothing places before or after the cursor's baseline are passed"

// lineagePositionLine is the INFO line of each whole read of a cursor whose baseline the stream does
// not place, with no stream position or a marked one (scan "read"), and of the fill that gives a
// cursor with no stream position its first one (scan "fill"), naming what placed the cursor (by).
const lineagePositionLine = "legion intake: a scan of a cursor whose baseline the stream does not place"

// dRun is run D of the rig's store, r0Run run R0 of the other store (otherStateID), whose run
// otherRun is R1, and uRun run U of a third store, uStore, which neither the cursor nor any
// snapshot of the matrix holds. eRun, fRun and gRun are three more runs of the rig's store.
const (
	dRun   = "7b2e4d91-3c6a-4f08-a5d7-1e9c0b8f2a64"
	r0Run  = "2d8f6a13-9e4b-4c71-b0a5-5f3e7c1d9b28"
	uRun   = "c6f1a8d3-4b2e-4e97-9a05-8d3b6f2e1c74"
	uStore = "e2b7c4f9-1a6d-4c38-b5e2-7f9d0a3c6b81"
	eRun   = "0e1d2c3b-4a59-4687-9a1b-2c3d4e5f6a70"
	fRun   = "1f2e3d4c-5b6a-4798-8b2c-3d4e5f6a7b81"
	gRun   = "2a3b4c5d-6e7f-4809-9c3d-4e5f6a7b8c92"
)

// lineageRuns is the run and the store of each run letter of the matrix, and the lane token it
// publishes on where that is not the project's (v: the other store's run R1 on another lane); a
// move's phase is its letter and its sequence.
var lineageRuns = map[string]struct{ run, store, lane string }{
	"a": {rigRun, rigStateID, ""}, "b": {bRun, rigStateID, ""}, "c": {cRun, rigStateID, ""}, "d": {dRun, rigStateID, ""},
	"e": {eRun, rigStateID, ""}, "f": {fRun, rigStateID, ""}, "g": {gRun, rigStateID, ""},
	"t": {otherRun, otherStateID, ""}, "t0": {r0Run, otherStateID, ""}, "u": {uRun, uStore, ""},
	"v": {otherRun, otherStateID, "infra-moved"},
}

// lineagePoint is a sequence of a run letter's: a retained message, a snapshot or a cursor.
type lineagePoint struct {
	letter string
	seq    int
	boot   bool
}

func lineageMoves(letter string, from, through int) []lineagePoint {
	var moves []lineagePoint
	for seq := from; seq <= through; seq++ {
		moves = append(moves, lineagePoint{letter: letter, seq: seq})
	}
	return moves
}

func lineageBoot(letter string, seq int) []lineagePoint {
	return []lineagePoint{{letter: letter, seq: seq, boot: true}}
}

// lineagePhases is the phases lineageMoves(letter, from, through) moves INFRA-1 to, in order.
func lineagePhases(letter string, from, through int) []string {
	var phases []string
	for seq := from; seq <= through; seq++ {
		phases = append(phases, fmt.Sprintf("%s %d", letter, seq))
	}
	return phases
}

// lineageLive is what a row publishes once its intake runs, and when.
type lineageLive int

const (
	liveNone lineageLive = iota
	// liveAfterFailedRead: the daemon refuses the take-over's read, and once that read is recorded
	// failed it serves the snapshot and the row's live messages are published.
	liveAfterFailedRead
	// liveDuringHeldRead: the daemon holds its answer to the take-over's read, and the row's live
	// messages are published before it answers.
	liveDuringHeldRead
)

// lineageRow is one row of the matrix: the cursor's making, the messages retained when its intake
// starts and those published after, the snapshot, and the oracle.
type lineageRow struct {
	num  int
	name string
	// delivered makes the cursor's move to A 50 a delivery's, after a read at 49, and deletes A 50
	// from the stream after it.
	delivered bool
	// after runs once the cursor is made and its intake stopped.
	after func(t *testing.T, rig *intakeRig)
	// keepsPosition leaves the cursor its stream position: every other row's cursor is a legacy one.
	keepsPosition bool
	stream, live  []lineagePoint
	when          lineageLive
	snap          lineagePoint
	snapPhase     string
	// want is INFRA-1's phases after planning, and after a 50 for a delivered cursor.
	want []string
	at   lineagePoint
	// unplaced indexes the row's messages, its stream then its live ones, that nothing places: none
	// for an ordered row.
	unplaced []int
	onR      bool
	// by is what the first position line of the row's scans may name: the read's and the fill's
	// race on the runner, so a row where they name different observables lists both. None for a
	// row that logs no position line.
	by []string
	// A restart is exercised only after the replay committed a message. These describe the
	// rows without that boundary, rather than counting a restart before any work as coverage.
	noReplayCommit  string
	noAddressReplay bool
	// addressWant and addressBy are the outcome where an address read that keeps the cursor comes
	// before the fill: its good read row ends the delivery evidence (row 16's case), so what the
	// delivery placed is the baseline's, by the store's sequence. The address path meets it; path T
	// holds the take-over so the fill comes first (fillFirst), the row's own outcome.
	addressWant []string
	addressBy   []string
	failedFloor bool
	// servesAt has the daemon serve the row's final state (at) once it answered the held read, as a
	// run that booted after the snapshot's does.
	servesAt bool
	// noAddressRead is why the row runs no path whose read is an address read.
	noAddressRead string
	// cuts has path T wait until the intake cuts the take-over read, with the row's live messages
	// waiting behind it, before the daemon answers (Intake.cutCrowded).
	cuts bool
	// heldRestart runs the held-restart path: the intake stops while the daemon holds an address
	// read, after the live messages were published, and a fresh intake reads again.
	heldRestart bool
	// fillFirst has path T hold the take-over until the retained messages are keyed, so the first
	// delivery's fill runs before the take-over's read (heldTakeOver).
	fillFirst bool
	// bus runs path T-bus beside T: the daemon answers the take-over's read over the bus, holding
	// the answer's body back while the live messages are published (busHold), so a cut read takes
	// its answer late (Intake.awaitLate).
	bus bool
}

func (row lineageRow) open() bool {
	return len(row.unplaced) > 0
}

// Direct reads isolate each reason from the race between take-over and delivery. The T, T-bus and
// R paths retain that race and the production fill-first order.
type lineagePath int

const (
	lineageTakeOver lineagePath = iota
	lineageTakeOverBus
	lineageDelivery
	lineageAddress
	lineageGap
	lineageAddressRestart
	lineageGapRestart
	lineageHeldRestart
)

func (path lineagePath) reason() string {
	switch path {
	case lineageAddress, lineageAddressRestart, lineageHeldRestart:
		return ReadReasonAddress
	case lineageGap, lineageGapRestart:
		return ReadReasonGap
	default:
		return ""
	}
}

// restarts reports whether path stops its first read between the replay's commits and the
// snapshot's record.
func (path lineagePath) restarts() bool {
	return path == lineageAddressRestart || path == lineageGapRestart
}

func (path lineagePath) typed() bool {
	return path == lineageTakeOver || path == lineageTakeOverBus || path.reason() == ReadReasonAddress
}

func lineageRows() []lineageRow {
	r1 := slices.Concat(lineageBoot("t", 1), lineageMoves("t", 2, 4))
	unplacedR1 := []int{0, 1, 2, 3}
	recentRead := func(t *testing.T, rig *intakeRig) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(t.Context(), insertRead, "INFRA", time.Now().UTC(), true, nil, 100, readKindRead, nil); err != nil {
			t.Fatalf("record a good read after the cursor's last move: %v", err)
		}
	}
	movedByDelivery := func(t *testing.T, rig *intakeRig) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(t.Context(), insertRead, "INFRA", time.Now().UTC(), true, nil, 100, readKindEvents, nil); err != nil {
			t.Fatalf("record a move by delivery after the starting read: %v", err)
		}
	}
	// The old run's history, retained across a restore of the store to 45: rows at and below the
	// cursor's sequence, and rows above it up to 60.
	oldHistory := lineageMoves("c", 40, 60)
	return []lineageRow{
		{num: 1, name: "the cursor's own message retained", stream: slices.Concat(lineageMoves("a", 50, 50), lineageBoot("b", 51), lineageMoves("b", 52, 54)),
			snap: lineagePoint{letter: "b", seq: 54}, want: []string{"b 52", "b 53", "b 54"}, at: lineagePoint{letter: "b", seq: 54},
			onR: true, by: []string{"cursor-run"}},
		{num: 2, name: "a boot of another run at the cursor's next sequence", stream: slices.Concat(lineageBoot("b", 51), lineageMoves("b", 52, 54)),
			snap: lineagePoint{letter: "b", seq: 54}, want: []string{"b 52", "b 53", "b 54"}, at: lineagePoint{letter: "b", seq: 54},
			onR: true, by: []string{"store-sequence"}},
		{num: 3, name: "a third run after the boot at the next sequence", stream: slices.Concat(lineageBoot("b", 51), lineageMoves("b", 52, 54), lineageBoot("c", 55), lineageMoves("c", 56, 56)),
			snap: lineagePoint{letter: "c", seq: 56}, want: []string{"b 52", "b 53", "b 54", "c 56"}, at: lineagePoint{letter: "c", seq: 56},
			onR: true, by: []string{"store-sequence"}},
		{num: 4, name: "a boot of another run past a gap", stream: slices.Concat(lineageBoot("b", 53), lineageMoves("b", 54, 56)),
			snap: lineagePoint{letter: "b", seq: 56}, want: []string{"b 54", "b 55", "b 56"}, at: lineagePoint{letter: "b", seq: 56},
			onR: true, by: []string{"store-sequence"}},
		{num: 5, name: "another run above the cursor's sequence with no boot", stream: lineageMoves("b", 51, 60),
			snap: lineagePoint{letter: "b", seq: 60},
			want: []string{"b 51", "b 52", "b 53", "b 54", "b 55", "b 56", "b 57", "b 58", "b 59", "b 60"},
			at:   lineagePoint{letter: "b", seq: 60}, onR: true, by: []string{"store-sequence"}},
		{num: 6, name: "another run's lower boot first, of the snapshot's run", stream: slices.Concat(lineageBoot("b", 30), lineageMoves("b", 31, 33)),
			snap: lineagePoint{letter: "b", seq: 33}, want: []string{"b 31", "b 32", "b 33"}, at: lineagePoint{letter: "b", seq: 33},
			onR: true, by: []string{"snapshot-run"}},
		{num: 7, name: "a changed store past a known position", keepsPosition: true, stream: r1,
			snap: lineagePoint{letter: "t", seq: 4}, want: []string{"t 2", "t 3", "t 4"}, at: lineagePoint{letter: "t", seq: 4},
			onR: true},
		{num: 8, name: "a changed store after the retained baseline", stream: slices.Concat(lineageMoves("a", 50, 50), r1),
			snap: lineagePoint{letter: "t", seq: 4}, want: []string{"t 2", "t 3", "t 4"}, at: lineagePoint{letter: "t", seq: 4},
			onR: true, by: []string{"cursor-run"}},
		{num: 9, name: "a changed store after a baseline that came by delivery", delivered: true, stream: r1,
			snap: lineagePoint{letter: "t", seq: 4}, want: []string{"t 2", "t 3", "t 4"}, at: lineagePoint{letter: "t", seq: 4},
			onR: true, by: []string{"delivery"}},
		{num: 10, name: "a baseline that came by delivery and is still retained", after: movedByDelivery,
			stream: slices.Concat(lineageMoves("t0", 1, 1), lineageMoves("a", 50, 50), lineageBoot("t", 2), lineageMoves("t", 3, 5)),
			snap:   lineagePoint{letter: "t", seq: 5}, want: []string{"t 3", "t 4", "t 5"}, at: lineagePoint{letter: "t", seq: 5},
			onR: true, by: []string{"cursor-run"}},
		{num: 11, name: "two later runs after a baseline that came by delivery", delivered: true,
			stream: slices.Concat(lineageBoot("c", 30), lineageMoves("c", 31, 32), lineageBoot("b", 33), lineageMoves("b", 34, 34)),
			snap:   lineagePoint{letter: "b", seq: 34}, want: []string{"c 31", "c 32", "b 34"}, at: lineagePoint{letter: "b", seq: 34},
			onR: true, by: []string{"delivery"}},
		{num: 12, name: "a later run and a snapshot of another, after a baseline that came by delivery", delivered: true, stream: slices.Concat(lineageBoot("b", 30), lineageMoves("b", 31, 32)),
			snap: lineagePoint{letter: "d", seq: 35}, want: []string{"b 31", "b 32", "d 35"}, at: lineagePoint{letter: "d", seq: 35},
			onR: true, by: []string{"delivery"}},
		{num: 13, name: "a late row and the cursor's run, after a baseline that came by delivery", delivered: true, stream: slices.Concat(lineageMoves("c", 45, 45), lineageMoves("a", 51, 52)),
			snap: lineagePoint{letter: "a", seq: 52}, want: []string{"c 45", "a 51", "a 52"}, at: lineagePoint{letter: "a", seq: 52},
			onR: true, by: []string{"delivery"}, noAddressReplay: true, fillFirst: true,
			addressWant: []string{"a 51", "a 52"}, addressBy: []string{"kept"}},
		{num: 14, name: "a late row before the cursor's run", stream: slices.Concat(lineageMoves("c", 45, 45), lineageMoves("a", 51, 52)),
			snap: lineagePoint{letter: "a", seq: 52}, want: []string{"a 51", "a 52"}, at: lineagePoint{letter: "a", seq: 52},
			onR: true, by: []string{"kept", "cursor-run"}, noAddressReplay: true},
		{num: 15, name: "a changed store with nothing to place it", stream: r1,
			snap: lineagePoint{letter: "t", seq: 4}, want: []string{"t 4"}, at: lineagePoint{letter: "t", seq: 4},
			unplaced: unplacedR1, onR: true, by: []string{"none"},
			noReplayCommit: "every retained message is unplaced; only the snapshot changes the record"},
		{num: 16, name: "delivery evidence a newer good read ends", delivered: true, after: recentRead, stream: r1,
			snap: lineagePoint{letter: "t", seq: 4}, want: []string{"t 4"}, at: lineagePoint{letter: "t", seq: 4},
			unplaced: unplacedR1, by: []string{"none"},
			noReplayCommit: "the newer good read ends the delivery evidence and every retained message is unplaced"},
		{num: 17, name: "delivery evidence older than a week", delivered: true,
			after: func(t *testing.T, rig *intakeRig) {
				t.Helper()
				if _, err := rig.database.Pool.Exec(t.Context(), `update legion_reads set recorded_at = now() - interval '8 days'
					where project = 'INFRA' and kind = 'events'`); err != nil {
					t.Fatalf("age the cursor's last move by delivery: %v", err)
				}
			},
			stream: r1, snap: lineagePoint{letter: "t", seq: 4}, want: []string{"t 4"}, at: lineagePoint{letter: "t", seq: 4},
			unplaced: unplacedR1, by: []string{"none"},
			noReplayCommit: "the expired delivery evidence places no message"},
		{num: 18, name: "a snapshot of another store after an unplaced run",
			stream: slices.Concat(lineageBoot("b", 30), lineageMoves("b", 31, 31), lineageBoot("t", 1), lineageMoves("t", 2, 2)),
			snap:   lineagePoint{letter: "t", seq: 2}, want: []string{"t 2"}, at: lineagePoint{letter: "t", seq: 2},
			unplaced: []int{2, 3}, onR: true, by: []string{"none"},
			noReplayCommit: "neither store has a retained message placed after the baseline"},
		{num: 19, name: "another run first, not the snapshot's",
			stream: slices.Concat(lineageBoot("b", 30), lineageMoves("b", 31, 31), lineageBoot("c", 32), lineageMoves("c", 33, 33)),
			snap:   lineagePoint{letter: "c", seq: 33}, want: []string{"c 33"}, at: lineagePoint{letter: "c", seq: 33},
			unplaced: []int{0, 1, 2, 3}, onR: true, by: []string{"none"},
			noReplayCommit: "neither retained run is placed after the baseline"},
		{num: 20, name: "an unplaced run, and a snapshot run with no retained message", stream: slices.Concat(lineageBoot("b", 30), lineageMoves("b", 31, 31)),
			snap: lineagePoint{letter: "d", seq: 35}, want: []string{"d 35"}, at: lineagePoint{letter: "d", seq: 35},
			unplaced: []int{0, 1}, onR: true, by: []string{"none"},
			noReplayCommit: "the retained run is unplaced and the snapshot run has no retained message"},
		{num: 21, name: "the take-over read fails, then another store above its floor", when: liveAfterFailedRead, live: r1,
			snap: lineagePoint{letter: "t", seq: 4}, want: []string{"t 2", "t 3", "t 4"}, at: lineagePoint{letter: "t", seq: 4},
			by: []string{"failed"}},
		{num: 22, name: "a message between the floor and the scan", when: liveDuringHeldRead, live: lineageMoves("a", 51, 51),
			snap: lineagePoint{letter: "a", seq: 50}, snapPhase: "planning", want: []string{"a 51"}, at: lineagePoint{letter: "a", seq: 51},
			by:             []string{"stream-end"},
			noReplayCommit: "a 51 is above snapshot a 50 and remains for delivery"},
		{num: 23, name: "snapshot before the retained tail, same store", when: liveDuringHeldRead,
			stream: slices.Concat(lineageBoot("b", 51), lineageMoves("b", 52, 52)), live: lineageMoves("b", 53, 54),
			snap: lineagePoint{letter: "b", seq: 52}, want: []string{"b 52", "b 53", "b 54"}, at: lineagePoint{letter: "b", seq: 54},
			by: []string{"store-sequence"}},
		{num: 24, name: "snapshot before the retained tail, past a gap", when: liveDuringHeldRead,
			stream: slices.Concat(lineageBoot("b", 53), lineageMoves("b", 54, 54)), live: lineageMoves("b", 55, 56),
			snap: lineagePoint{letter: "b", seq: 54}, want: []string{"b 54", "b 55", "b 56"}, at: lineagePoint{letter: "b", seq: 56},
			by: []string{"store-sequence"}},
		{num: 25, name: "nothing of the project retained",
			snap: lineagePoint{letter: "b", seq: 54}, want: []string{"b 54"}, at: lineagePoint{letter: "b", seq: 54},
			by: []string{"stream-end"}, noReplayCommit: "the stream has no project message to replay"},
		{num: 26, name: "a message of the cursor's run between two skipped spans",
			stream: slices.Concat(lineageBoot("b", 30), lineageMoves("b", 31, 31), lineageMoves("a", 49, 49), lineageMoves("c", 45, 45),
				lineageBoot("d", 51), lineageMoves("d", 52, 52)),
			snap: lineagePoint{letter: "d", seq: 52}, want: []string{"d 52"}, at: lineagePoint{letter: "d", seq: 52},
			unplaced: []int{3}, onR: true, by: []string{"cursor-run"}},
		{num: 27, name: "a third store's message inside the unplaced span",
			stream: slices.Concat(lineageBoot("t", 1), lineageMoves("u", 7, 7), lineageMoves("t", 2, 4)),
			snap:   lineagePoint{letter: "t", seq: 4}, want: []string{"t 4"}, at: lineagePoint{letter: "t", seq: 4},
			unplaced: []int{0, 2, 3, 4}, onR: true, by: []string{"none"},
			noReplayCommit: "the snapshot-store messages are unplaced; the third store is unrelated"},
		{num: 28, name: "another store between the pre-request floor and the scan", when: liveDuringHeldRead, live: r1,
			snap: lineagePoint{letter: "t", seq: 4}, want: []string{"t 2", "t 3", "t 4"}, at: lineagePoint{letter: "t", seq: 4},
			by: []string{"stream-end"}, heldRestart: true, bus: true},
		{num: 29, name: "the cursor's store between the pre-request floor and the scan", when: liveDuringHeldRead,
			live: slices.Concat(lineageBoot("b", 51), lineageMoves("b", 52, 54)),
			snap: lineagePoint{letter: "b", seq: 54}, want: []string{"b 52", "b 53", "b 54"}, at: lineagePoint{letter: "b", seq: 54},
			by: []string{"stream-end", "store-sequence"}, heldRestart: true},
		{num: 30, name: "another store on both sides of the pre-request floor", when: liveDuringHeldRead,
			stream: slices.Concat(lineageBoot("t", 1), lineageMoves("t", 2, 2)), live: lineageMoves("t", 3, 5),
			snap: lineagePoint{letter: "t", seq: 5}, want: []string{"t 3", "t 4", "t 5"}, at: lineagePoint{letter: "t", seq: 5},
			unplaced: []int{0, 1}, by: []string{"stream-end"}, heldRestart: true},
		{num: 31, name: "a failed pre-request floor supplies no ordering evidence", when: liveDuringHeldRead, live: r1,
			snap: lineagePoint{letter: "t", seq: 4}, want: []string{"t 4"}, at: lineagePoint{letter: "t", seq: 4},
			unplaced: unplacedR1, by: []string{"none"}, failedFloor: true,
			noReplayCommit: "the floor failed and every snapshot-store message is unplaced"},
		{num: 32, name: "an earlier run's late rows of the cursor's store above the pre-request floor", when: liveDuringHeldRead,
			live: slices.Concat(lineageMoves("b", 48, 49), lineageMoves("a", 50, 51)),
			snap: lineagePoint{letter: "a", seq: 51}, want: []string{"a 51"}, at: lineagePoint{letter: "a", seq: 51},
			by: []string{"kept", "cursor-run"}, noAddressReplay: true},
		{num: 33, name: "an earlier run's late rows of the cursor's store, then a later move of its run", when: liveDuringHeldRead,
			live: slices.Concat(lineageMoves("b", 48, 49), lineageMoves("a", 51, 51)),
			snap: lineagePoint{letter: "a", seq: 51}, want: []string{"a 51"}, at: lineagePoint{letter: "a", seq: 51},
			by: []string{"kept", "stream-end"}, noAddressReplay: true},
		{num: 34, name: "an earlier run's late rows of the cursor's store before any move of its run", when: liveDuringHeldRead,
			live: lineageMoves("b", 48, 49),
			snap: lineagePoint{letter: "a", seq: 50}, snapPhase: "planning", at: lineagePoint{letter: "a", seq: 50},
			by: []string{"kept", "stream-end"}, noReplayCommit: "the late rows are the snapshot's and record nothing"},
		{num: 35, name: "the store's sequence goes back after the baseline, retained below the floor", when: liveDuringHeldRead,
			stream: lineageMoves("a", 50, 50), live: lineageMoves("b", 48, 49),
			snap: lineagePoint{letter: "b", seq: 49}, want: []string{"b 48", "b 49"}, at: lineagePoint{letter: "b", seq: 49},
			by: []string{"cursor-run"}},
		{num: 36, name: "the store's sequence goes back after the baseline, above the floor", when: liveDuringHeldRead,
			live: slices.Concat(lineageMoves("a", 50, 50), lineageMoves("b", 48, 49)),
			snap: lineagePoint{letter: "b", seq: 49}, want: []string{"b 48", "b 49"}, at: lineagePoint{letter: "b", seq: 49},
			by: []string{"cursor-run"}},
		{num: 37, name: "a restore before the read below the cursor's sequence", when: liveDuringHeldRead,
			stream: slices.Concat(lineageMoves("c", 48, 49), lineageBoot("d", 41), lineageMoves("d", 42, 47)),
			live:   slices.Concat(lineageMoves("d", 48, 48), lineageMoves("a", 49, 51)),
			snap:   lineagePoint{letter: "a", seq: 51}, want: []string{"a 51"}, at: lineagePoint{letter: "a", seq: 51},
			by: []string{"kept", "cursor-run"}, noAddressReplay: true},
		{num: 38, name: "a run that boots after the snapshot's, before the replay reads the stream's end", when: liveDuringHeldRead,
			stream: slices.Concat(lineageBoot("b", 51), lineageMoves("b", 52, 52)), live: slices.Concat(lineageBoot("c", 53), lineageMoves("c", 54, 54)),
			snap: lineagePoint{letter: "b", seq: 52}, want: []string{"b 52", "c 54"}, at: lineagePoint{letter: "c", seq: 54},
			by: []string{"store-sequence"}, servesAt: true},
		{num: 39, name: "a run that boots after the snapshot's, past a known position", keepsPosition: true, when: liveDuringHeldRead,
			stream: slices.Concat(lineageBoot("b", 51), lineageMoves("b", 52, 52)), live: slices.Concat(lineageBoot("c", 53), lineageMoves("c", 54, 54)),
			snap: lineagePoint{letter: "b", seq: 52}, want: []string{"b 52", "c 54"}, at: lineagePoint{letter: "c", seq: 54}, servesAt: true},
		{num: 40, name: "another store's messages on another lane, past a known position", delivered: true, keepsPosition: true,
			stream: slices.Concat(lineageBoot("v", 1), lineageMoves("v", 2, 4)),
			snap:   lineagePoint{letter: "v", seq: 4}, want: []string{"v 2", "v 3", "v 4"}, at: lineagePoint{letter: "v", seq: 4}},
		{num: 41, name: "a known position stays when the floor read fails", keepsPosition: true, failedFloor: true,
			snap: lineagePoint{letter: "a", seq: 52}, want: []string{"a 52"}, at: lineagePoint{letter: "a", seq: 52},
			noReplayCommit: "nothing is retained to replay",
			noAddressRead:  "an address read keeps a cursor its snapshot is ahead of in its store (cursor.keeps), so it sets no position"},
		{num: 42, name: "the cursor's own message after a step down places what came before it",
			stream: slices.Concat(lineageMoves("c", 45, 46), lineageMoves("d", 30, 44), lineageMoves("a", 45, 51)),
			snap:   lineagePoint{letter: "a", seq: 51}, want: []string{"a 51"}, at: lineagePoint{letter: "a", seq: 51},
			onR: true, by: []string{"kept", "cursor-run"}, noAddressReplay: true},
		{num: 43, name: "a new store's messages cut the take-over read that took the floor below them", when: liveDuringHeldRead,
			live: slices.Concat(lineageBoot("t", 1), lineageMoves("t", 2, stateKeepWaiting+2)), cuts: true, heldRestart: true, bus: true,
			snap: lineagePoint{letter: "t", seq: stateKeepWaiting + 2},
			want: lineagePhases("t", 2, stateKeepWaiting+2), at: lineagePoint{letter: "t", seq: stateKeepWaiting + 2},
			by: []string{"stream-end"}},
		{num: 44, name: "a restore before the read leaves the old run's history above the cursor's sequence before the cursor's own message",
			stream: slices.Concat(oldHistory, lineageMoves("a", 46, 50)),
			snap:   lineagePoint{letter: "a", seq: 50}, snapPhase: "planning", at: lineagePoint{letter: "a", seq: 50},
			onR: true, by: []string{"cursor-run"}, noReplayCommit: "every retained message is the baseline's or older"},
		{num: 45, name: "row 44 with the cursor's last move by delivery", after: movedByDelivery,
			stream: slices.Concat(oldHistory, lineageMoves("a", 46, 50)),
			snap:   lineagePoint{letter: "a", seq: 50}, snapPhase: "planning", at: lineagePoint{letter: "a", seq: 50},
			onR: true, by: []string{"cursor-run"}, noReplayCommit: "every retained message is the baseline's or older"},
		{num: 46, name: "a run that boots at the cursor's next sequence after the old run's history and the cursor's own message",
			stream: slices.Concat(oldHistory, lineageMoves("a", 46, 50), lineageBoot("b", 51), lineageMoves("b", 52, 55)),
			snap:   lineagePoint{letter: "b", seq: 55}, want: lineagePhases("b", 52, 55), at: lineagePoint{letter: "b", seq: 55},
			onR: true, by: []string{"kept", "cursor-run"}, noAddressReplay: true},
		{num: 47, name: "row 46 with the cursor's last move by delivery", after: movedByDelivery,
			stream: slices.Concat(oldHistory, lineageMoves("a", 46, 50), lineageBoot("b", 51), lineageMoves("b", 52, 55)),
			snap:   lineagePoint{letter: "b", seq: 55}, want: lineagePhases("b", 52, 55), at: lineagePoint{letter: "b", seq: 55},
			onR: true, by: []string{"kept", "cursor-run"}, noAddressReplay: true},
		{num: 48, name: "the old run's history above the cursor's sequence before a boot at its next sequence, with no message of its run",
			stream: slices.Concat(oldHistory, lineageBoot("b", 51), lineageMoves("b", 52, 55)),
			snap:   lineagePoint{letter: "b", seq: 55}, want: lineagePhases("b", 52, 55), at: lineagePoint{letter: "b", seq: 55},
			unplaced: []int{11, 12, 13, 14, 15, 16, 17, 18, 19, 20}, onR: true, by: []string{"kept", "store-sequence"}, noAddressReplay: true},
		{num: 49, name: "row 48 with the cursor's last move by delivery", after: movedByDelivery,
			stream: slices.Concat(oldHistory, lineageBoot("b", 51), lineageMoves("b", 52, 55)),
			snap:   lineagePoint{letter: "b", seq: 55}, want: slices.Concat(lineagePhases("c", 40, 60), lineagePhases("b", 52, 55)),
			at: lineagePoint{letter: "b", seq: 55}, onR: true, by: []string{"kept", "delivery"}, noAddressReplay: true},
		{num: 50, name: "row 38 with a restore of the store after the run that boots after the snapshot's", when: liveDuringHeldRead,
			stream: slices.Concat(lineageBoot("b", 51), lineageMoves("b", 52, 52)),
			live:   slices.Concat(lineageBoot("c", 53), lineageMoves("c", 54, 54), lineageBoot("d", 30), lineageMoves("d", 31, 31)),
			snap:   lineagePoint{letter: "b", seq: 52}, want: []string{"b 52", "c 54", "d 31"}, at: lineagePoint{letter: "d", seq: 31},
			by: []string{"store-sequence", "snapshot-run"}, servesAt: true},
		{num: 51, name: "row 48 with a boot at the cursor's next sequence first in the old run's history",
			stream: slices.Concat(lineageBoot("c", 51), lineageMoves("c", 52, 60), lineageBoot("b", 51), lineageMoves("b", 52, 55)),
			snap:   lineagePoint{letter: "b", seq: 55}, want: lineagePhases("b", 52, 55), at: lineagePoint{letter: "b", seq: 55},
			unplaced: []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, onR: true, by: []string{"kept", "store-sequence"}, noAddressReplay: true},
		{num: 52, name: "a later run, then a snapshot of a run after a restore below it with no message retained",
			stream: slices.Concat(lineageMoves("a", 50, 50), lineageBoot("c", 51), lineageMoves("c", 52, 60)),
			snap:   lineagePoint{letter: "b", seq: 40}, want: slices.Concat(lineagePhases("c", 52, 60), []string{"b 40"}),
			at: lineagePoint{letter: "b", seq: 40}, by: []string{"cursor-run", "store-sequence"}},
		{num: 53, name: "a restore after the cursor's retained message, the new run's boot and moves below the floor",
			stream: slices.Concat(lineageMoves("a", 50, 50), lineageBoot("b", 46), lineageMoves("b", 47, 48)),
			snap:   lineagePoint{letter: "b", seq: 48}, want: []string{"b 47", "b 48"}, at: lineagePoint{letter: "b", seq: 48},
			by: []string{"cursor-run"}},
		{num: 54, name: "row 53 with the new run's last move stored above the floor", when: liveDuringHeldRead,
			stream: slices.Concat(lineageMoves("a", 50, 50), lineageBoot("b", 46), lineageMoves("b", 47, 47)), live: lineageMoves("b", 48, 48),
			snap: lineagePoint{letter: "b", seq: 48}, want: []string{"b 47", "b 48"}, at: lineagePoint{letter: "b", seq: 48},
			by: []string{"cursor-run"}},
		{num: 55, name: "row 53 with the new run's boot and moves above the floor", when: liveDuringHeldRead,
			stream: lineageMoves("a", 50, 50), live: slices.Concat(lineageBoot("b", 46), lineageMoves("b", 47, 48)),
			snap: lineagePoint{letter: "b", seq: 48}, want: []string{"b 47", "b 48"}, at: lineagePoint{letter: "b", seq: 48},
			by: []string{"cursor-run"}},
		{num: 56, name: "row 53 with the first delivery's fill before the take-over's read", fillFirst: true,
			stream: slices.Concat(lineageMoves("a", 50, 50), lineageBoot("b", 46), lineageMoves("b", 47, 48)),
			snap:   lineagePoint{letter: "b", seq: 48}, want: []string{"b 47", "b 48"}, at: lineagePoint{letter: "b", seq: 48},
			by: []string{"cursor-run"}},
		{num: 57, name: "row 52 with a failed floor read", failedFloor: true,
			stream: slices.Concat(lineageMoves("a", 50, 50), lineageBoot("c", 51), lineageMoves("c", 52, 60)),
			snap:   lineagePoint{letter: "b", seq: 40}, want: slices.Concat(lineagePhases("c", 52, 60), []string{"b 40"}),
			at: lineagePoint{letter: "b", seq: 40}, by: []string{"cursor-run", "store-sequence"},
			noReplayCommit: "the first read cannot order the later run's rows against the snapshot, so it records nothing and stays owed"},
		{num: 58, name: "row 53 with the cursor's last move by delivery", delivered: true,
			stream: slices.Concat(lineageMoves("a", 50, 50), lineageBoot("b", 46), lineageMoves("b", 47, 48)),
			snap:   lineagePoint{letter: "b", seq: 48}, want: []string{"b 47", "b 48"}, at: lineagePoint{letter: "b", seq: 48},
			by: []string{"cursor-run"}},
		// The fill comes first on path T, as on path R, so both scans meet the boot at the next
		// sequence stored before the cursor's own message.
		{num: 59, name: "a boot of another run at the cursor's next sequence between two messages of the cursor's run at or below its sequence",
			stream: slices.Concat(lineageMoves("a", 48, 48), lineageBoot("b", 51), lineageMoves("a", 50, 50), lineageMoves("b", 52, 52)),
			snap:   lineagePoint{letter: "b", seq: 52}, want: []string{"b 52"}, at: lineagePoint{letter: "b", seq: 52},
			onR: true, by: []string{"cursor-run"}, fillFirst: true},
		{num: 60, name: "the store's sequence goes back after the cursor's own message, all below the floor",
			stream: slices.Concat(lineageMoves("a", 50, 50), lineageMoves("b", 48, 49)),
			snap:   lineagePoint{letter: "b", seq: 49}, want: []string{"b 48", "b 49"}, at: lineagePoint{letter: "b", seq: 49},
			onR: true, by: []string{"cursor-run"}},
		// Past a stream position that places the cursor's baseline, a lower row of another run is a
		// restore's, not a late publish: every one is recorded, though the snapshot is of another run
		// below the cursor's sequence and no row of its run comes first.
		{num: 61, name: "a restore past a known position, by a run before the snapshot's",
			keepsPosition: true, stream: slices.Concat(lineageBoot("c", 30), lineageMoves("c", 31, 32), lineageBoot("d", 33), lineageMoves("d", 34, 34)),
			snap: lineagePoint{letter: "d", seq: 34}, want: []string{"c 31", "c 32", "d 34"}, at: lineagePoint{letter: "d", seq: 34}},
	}
}

// TestTheLineageMatrix: INFRA's cursor stands at A 50 of the rig's store, made by a read or by a
// delivery, and is a legacy one, with no stream position, when its intake starts and finds a row's
// state messages retained, unless the row keeps the position its starting read gave it
// (keepsPosition). Each move a run's lineage places after the cursor's baseline is recorded once,
// in its order, and the snapshot's values after them; the cursor catches up at the snapshot's run,
// store and sequence owing nothing. A row is ordered where every retained message is placed, and
// open where some are not: those are passed unapplied, named on a WARN line. Each row runs with a
// typed take-over (T), with retired-address deliveries (R) where the row asks for them (onR), and
// with independent address and gap reads before any delivery. Where a replay commits messages, a
// separate path stops the intake after those commits and before the snapshot's record, and a fresh
// intake makes the read the cursor still owes before checking the same final history; for the floor
// rows, another stops it while the daemon holds the read (held-restart). A row marked bus runs the
// typed take-over with a daemon that answers it over the bus, holding the answer's body back
// (T-bus).
func TestTheLineageMatrix(t *testing.T) {
	t.Parallel()
	for _, row := range lineageRows() {
		name := fmt.Sprintf("%02d %s", row.num, row.name)
		if row.open() {
			name += " open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			notApplicable := map[lineagePath]string{}
			if !row.onR {
				notApplicable[lineageDelivery] = "the row needs the take-over's held or refused read, or setup only a typed take-over drives"
			}
			if row.noReplayCommit != "" {
				notApplicable[lineageAddressRestart], notApplicable[lineageGapRestart] = row.noReplayCommit, row.noReplayCommit
			}
			if row.noAddressReplay {
				notApplicable[lineageAddressRestart] = "the address read keeps the cursor and replays no message"
			}
			if row.noAddressRead != "" {
				for _, path := range []lineagePath{lineageTakeOver, lineageAddress, lineageAddressRestart} {
					notApplicable[path] = row.noAddressRead
				}
			}
			if !row.heldRestart {
				notApplicable[lineageHeldRestart] = "the held restart runs on the rows whose live messages the first read's floor orders"
			}
			if !row.bus {
				notApplicable[lineageTakeOverBus] = "the bus answer runs on the rows whose take-over read the daemon holds"
			}
			for _, path := range []struct {
				name string
				path lineagePath
			}{
				{"T", lineageTakeOver}, {"T-bus", lineageTakeOverBus}, {"R", lineageDelivery}, {"address", lineageAddress}, {"gap", lineageGap},
				{"address-restart", lineageAddressRestart}, {"gap-restart", lineageGapRestart}, {"held-restart", lineageHeldRestart},
			} {
				if why := notApplicable[path.path]; why != "" {
					t.Logf("%s not applicable: %s", path.name, why)
					continue
				}
				t.Run(path.name, func(t *testing.T) {
					t.Parallel()
					runLineageRow(t, row, path.path)
				})
			}
		})
	}
}

func runLineageRow(t *testing.T, row lineageRow, path lineagePath) {
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, "")
	if path.typed() {
		seedTypedProject(t, rig.database, "INFRA", daemon.URL)
	} else {
		seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	}
	want := []string{strconv.Quote("planning")}
	if row.delivered {
		daemon.serves(daemonState("INFRA", 49, planning("INFRA")))
		rig.start()
		rig.awaitStartingRead("INFRA")
		rig.publishIn("INFRA", rigRun, rigStateID, time.Now().UTC(), false, change(50, "INFRA-1", moved(FieldPhase, "a 50")))
		baseline := rig.storedSeq()
		rig.waitFor(20*time.Second, func() bool { return lastSeqOf(t, rig, "INFRA") == 50 && rig.acknowledgedAll() }, func() string {
			return fmt.Sprintf("control: the move to A 50 was not applied by its delivery: INFRA's cursor is %s", cursorOf(t, rig.database, "INFRA"))
		})
		rig.stop()
		if err := rig.publisher.JS().DeleteMsg(bus.Stream, baseline); err != nil {
			t.Fatalf("delete A 50, the cursor's baseline, at stream sequence %d: %v", baseline, err)
		}
		want = append(want, strconv.Quote("a 50"))
	} else {
		daemon.serves(daemonState("INFRA", 50, planning("INFRA")))
		rig.start()
		rig.awaitStartingRead("INFRA")
		rig.stop()
	}
	for _, phase := range row.want {
		want = append(want, strconv.Quote(phase))
	}
	if row.after != nil {
		row.after(t, rig)
	}

	var seqs []uint64
	publish := func(points []lineagePoint) {
		for _, point := range points {
			of := lineageRuns[point.letter]
			event := change(point.seq, "INFRA-1", moved(FieldPhase, fmt.Sprintf("%s %d", point.letter, point.seq)))
			if point.boot {
				event = booted(point.seq, stateSchema, 2)
			}
			rig.publishInOn(cmp.Or(of.lane, "infra"), "INFRA", of.run, of.store, time.Now().UTC(), false, event)
			seqs = append(seqs, rig.storedSeq())
		}
	}
	publish(row.stream)
	if row.keepsPosition {
		if position, _ := streamPositionOf(t, rig.database, "INFRA"); position == nil {
			t.Fatalf("control: the starting read left INFRA's cursor no stream position to keep: %s", cursorOf(t, rig.database, "INFRA"))
		}
	} else if _, err := rig.database.Pool.Exec(t.Context(), `update legion_event_cursors
		set stream_seq = null, stream_subject = null where project = 'INFRA'`); err != nil {
		t.Fatalf("make INFRA's cursor a legacy one: %v", err)
	}
	snapPhase := row.snapPhase
	if snapPhase == "" {
		snapPhase = fmt.Sprintf("%s %d", row.snap.letter, row.snap.seq)
	}
	of := lineageRuns[row.snap.letter]
	snapshot := daemonStateIn("INFRA", row.snap.seq, inPhase(snapPhase), of.store, of.run)
	var release func()
	var bus *busHold
	switch row.when {
	case liveAfterFailedRead:
		daemon.refuses(http.StatusServiceUnavailable)
	case liveDuringHeldRead:
		daemon.serves(snapshot)
		if path == lineageTakeOverBus {
			bus = holdOnTheBus(t, rig, snapshot, row.snap.seq)
		} else {
			release = daemon.holds(t)
		}
	default:
		daemon.serves(snapshot)
	}
	rig.clock.advance(ReadRetryAfter + time.Second)
	if path.reason() != "" {
		runLineageRead(t, rig, daemon, row, path, snapshot, release, func() { publish(row.live) }, want)
		rig.start()
	} else {
		if row.fillFirst {
			var bodies <-chan func()
			rig.startHeld(func(in *Intake) {
				failLineageFloor(in, rig, row.failedFloor)
				bodies = heldTakeOver(in)
			})
			// Every retained message is keyed before the take-over queues its read, so the first
			// delivery's fill runs first.
			keyedThrough(t, rig, "FILLFIRST")
			testwait.Receive(t, "the take-over the test holds back", bodies)()
			rig.awaitTakeOver()
			rig.drained(settingsKey)
		} else {
			rig.startWith(func(in *Intake) { failLineageFloor(in, rig, row.failedFloor) })
		}
		switch row.when {
		case liveAfterFailedRead:
			var reads []readRecord
			rig.waitFor(20*time.Second, func() bool {
				reads = wholeReadsOf(t, rig.database, "INFRA")
				return len(reads) >= 2 && !reads[1].ok
			}, func() string {
				return fmt.Sprintf("control: the take-over's read of INFRA was not recorded failed: whole reads %v", reads)
			})
			daemon.serves(snapshot)
			publish(row.live)
		case liveDuringHeldRead:
			if bus != nil {
				bus.await()
			} else {
				daemon.awaitServed(t, "the take-over's read of INFRA's daemon, which the daemon holds", 2)
			}
			publish(row.live)
			if row.cuts {
				rig.waitFor(20*time.Second, func() bool { return len(rig.logRecords(cutReadLine)) > 0 }, func() string {
					return fmt.Sprintf("control: the take-over's held read was not cut with the live messages waiting: %d waiting", rig.waitingOn("INFRA"))
				})
			}
			if bus != nil {
				bus.release()
			} else {
				release()
			}
			if row.servesAt {
				rig.waitFor(20*time.Second, func() bool { return len(wholeReadsOf(t, rig.database, "INFRA")) >= 2 }, func() string {
					return fmt.Sprintf("control: the take-over's held read was not recorded: whole reads %v", wholeReadsOf(t, rig.database, "INFRA"))
				})
				serveAt(daemon, row)
			}
		}
	}

	if !rig.runUntil(func() bool {
		c := cursorOf(t, rig.database, "INFRA")
		return rig.acknowledgedAll() && c.lastSeq != nil && *c.lastSeq == int64(row.at.seq) && !c.readOwed
	}, 2*ReadRetryAfter, 30*time.Second) {
		t.Logf("the intakes' log:\n%s", rig.logs.String())
		t.Fatalf("INFRA's cursor never settled at %d owing nothing: it is %s, INFRA-1's phase history is %v, the whole reads are %v",
			row.at.seq, cursorOf(t, rig.database, "INFRA"), history(t, rig.database, "INFRA", "INFRA-1", FieldPhase),
			wholeReadsOf(t, rig.database, "INFRA"))
	}
	rig.drained("INFRA")
	if bus != nil && row.cuts && !slices.ContainsFunc(rig.logRecords(wholeReadLine), func(record map[string]any) bool {
		return record["late"] == true && record["ok"] == true && record["request"] == bus.request.id
	}) {
		t.Errorf("logged no good late answer to the cut read's request %s (%q with late), want the held answer taken late",
			bus.request.id, wholeReadLine)
	}

	first := firstLineagePosition(rig)
	phases, by := row.want, row.by
	if row.addressWant != nil && path.reason() == ReadReasonAddress {
		phases, by = row.addressWant, row.addressBy
	}
	want = want[:len(want)-len(row.want)]
	for _, phase := range phases {
		want = append(want, strconv.Quote(phase))
	}
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, want) {
		t.Errorf("INFRA-1's phase history is %v, want %v", got, want)
	}
	if got := currentValues(t, rig.database, "INFRA")["INFRA-1/phase"]; got != want[len(want)-1] {
		t.Errorf("INFRA-1 stands at %s, want %s", got, want[len(want)-1])
	}
	at := lineageRuns[row.at.letter]
	if c := cursorOf(t, rig.database, "INFRA"); c.run == nil || *c.run != at.run || c.stateID == nil || *c.stateID != at.store ||
		c.lastSeq == nil || *c.lastSeq != int64(row.at.seq) {
		t.Errorf("INFRA's cursor is %s, want it at %d of run %s in store %s", c, row.at.seq, at.run, at.store)
	}
	requireCaughtUp(t, rig.database, int64(row.at.seq))
	if position, _ := streamPositionOf(t, rig.database, "INFRA"); row.keepsPosition && position == nil {
		t.Errorf("INFRA's cursor lost the stream position it had: %s", cursorOf(t, rig.database, "INFRA"))
	}
	requireLineageUnplaced(t, rig, row.unplaced, seqs)
	if path != lineageDelivery {
		requireLineagePosition(t, first, by)
	}
}

// runLineageRead drives one reason before deliveries, so the replay cannot be bypassed by a fill.
// A restart must leave persisted replay work, but no snapshot record, for the fresh intake.
func runLineageRead(t *testing.T, rig *intakeRig, daemon *fakeDaemon, row lineageRow, path lineagePath,
	snapshot string, release, publishLive func(), want []string) {
	t.Helper()
	ctx := t.Context()
	source, err := ReadSourceOf(ctx, rig.database.Pool, "INFRA")
	if err != nil {
		t.Fatal(err)
	}
	owed := readOf(source, path.reason())
	makeIntake := func(prepare ...func(*Intake)) *Intake {
		in := newIntake(rig.database.Pool, nil)
		in.clock, in.log, in.stored = rig.clock, rig.logger, rig.publisher
		failLineageFloor(in, rig, row.failedFloor)
		for _, ready := range prepare {
			ready(in)
		}
		return in
	}
	readCtx, stop := context.WithCancel(ctx)
	defer stop()
	// A restart stops the read inside its replay, so the intake that makes it carries the stop.
	var restartAtReplay []func(*Intake)
	if path.restarts() {
		restartAtReplay = append(restartAtReplay, func(in *Intake) { in.replayed = stop })
	}
	if row.when == liveAfterFailedRead {
		// The read this row fails first is made before the restart's stop is armed, so a restart
		// stops the read the row is about, not this one.
		var pending fetchedRead
		read, _, err := makeIntake().readWhole(ctx, owed, nil, &pending)
		if err != nil || read == nil || read.failure == nil {
			t.Fatalf("the first read should fail: read=%+v error=%v", read, err)
		}
		daemon.serves(snapshot)
		publishLive()
		rig.clock.advance(ReadRetryAfter + time.Second)
	}
	first := makeIntake(restartAtReplay...)
	type answer struct {
		read *wholeRead
		err  error
	}
	before := daemon.served()
	reads := len(wholeReadsOf(t, rig.database, "INFRA"))
	eventsBefore := movesByDelivery(t, rig)
	// A restart stops the real intake: between the replay's commits and the snapshot's record
	// (Intake.replayed), or while the daemon holds the read. The cursor owes the read as the read
	// rule leaves it, so the fresh intake the caller starts makes the read the stop left owed.
	restarts := path.restarts() || path == lineageHeldRestart
	if restarts {
		if err := oweAgain(ctx, rig.database.Pool, "INFRA", source.Identity(), []string{path.reason()}); err != nil {
			t.Fatalf("owe INFRA's %s read: %v", path.reason(), err)
		}
	}

	done := make(chan answer, 1)
	go func() {
		var pending fetchedRead
		read, _, err := first.readWhole(readCtx, owed, nil, &pending)
		done <- answer{read, err}
	}()
	if row.when == liveDuringHeldRead {
		daemon.awaitServed(t, "the independently driven read held by the daemon", before+1)
		publishLive()
		if path == lineageHeldRestart {
			stop()
		}
		release()
	}
	result := testwait.Receive(t, "the independently driven whole read", done)
	if restarts {
		if !errors.Is(result.err, context.Canceled) {
			t.Fatalf("the read the restart stopped answered read=%+v error=%v, want the stop", result.read, result.err)
		}
	} else if result.err != nil || result.read == nil || result.read.failure != nil {
		t.Fatalf("the %s read failed: read=%+v error=%v", path.reason(), result.read, result.err)
	}
	if !restarts {
		if row.servesAt {
			serveAt(daemon, row)
		}
		return
	}
	if len(wholeReadsOf(t, rig.database, "INFRA")) != reads {
		t.Fatal("the stopped read recorded its snapshot")
	}
	if path.restarts() && movesByDelivery(t, rig) <= eventsBefore {
		t.Fatal("the restart boundary needs replay commits before the stop")
	}
	if c := cursorOf(t, rig.database, "INFRA"); !c.readOwed {
		t.Fatalf("control: the stopped read left INFRA's cursor owing no read for the fresh intake to make: %s", c)
	}
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); len(got) > len(want) || !slices.Equal(got, want[:len(got)]) {
		t.Errorf("phase history before the restart is %v, want a prefix of %v", got, want)
	}
	// A move committed while the first answer was held is past the first snapshot, so a fresh
	// read sees its state rather than that, now stale, snapshot.
	if path.restarts() || row.servesAt {
		serveAt(daemon, row)
	}
	rig.clock.advance(ReadRetryAfter + time.Second)
}

// movesByDelivery counts INFRA's legion_reads rows of kind events: one per message that moved the
// cursor, a replay's included (takeMessage).
func movesByDelivery(t *testing.T, rig *intakeRig) int {
	t.Helper()
	var n int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from legion_reads where project = 'INFRA' and kind = 'events'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// serveAt has daemon serve the row's final state: the cursor's sequence, run and store, and the
// phase it ends at.
func serveAt(daemon *fakeDaemon, row lineageRow) {
	at := lineageRuns[row.at.letter]
	daemon.serves(daemonStateIn("INFRA", row.at.seq, inPhase(row.want[len(row.want)-1]), at.store, at.run))
}

// busHold is INFRA's daemon of a release that answers snapshot requests (snapshotDaemons): it
// accepts the first request with part 0 alone and holds the body back until the test releases it,
// and answers every later request whole. Both answers carry snapshot.
type busHold struct {
	t       *testing.T
	rig     *intakeRig
	whole   snapshotAnswer
	first   chan snapshotRequestSeen
	request snapshotRequestSeen
}

// holdOnTheBus starts the daemon busHold is, before the intake whose take-over it answers, with an
// accept bound that leaves the take-over's read waiting for its parts rather than reading the
// address in their place.
func holdOnTheBus(t *testing.T, rig *intakeRig, snapshot string, seq int) *busHold {
	t.Helper()
	h := &busHold{t: t, rig: rig, whole: wholeAnswer(t, snapshot, seq, 2), first: make(chan snapshotRequestSeen, 1)}
	var answered atomic.Bool
	rig.snapshotDaemons().answer("INFRA", func(request snapshotRequestSeen) []map[string]any {
		if answered.CompareAndSwap(false, true) {
			h.first <- request
			return heldAnswer(request)
		}
		return h.whole(request)
	})
	rig.acceptBound = 20 * time.Second
	return h
}

// await waits for the request whose body the daemon holds.
func (h *busHold) await() {
	h.t.Helper()
	h.request = testwait.Receive(h.t, "the take-over's snapshot request, whose body INFRA's daemon holds", h.first)
}

// release publishes the body of the held answer.
func (h *busHold) release() {
	h.t.Helper()
	h.rig.mustPublishSnapshot("INFRA", h.whole(h.request)[1:]...)
}

// failLineageFloor makes the intake's first read of the stream's last sequence on the state lanes
// fail, which is the floor its first whole read reads before it asks the daemon (streamFloor): the
// read then has no observation of where the stream stood when it began. A delivery's fill that
// comes first reads the last sequence of its message's lane alone, so the fault still lands on the
// floor.
func failLineageFloor(in *Intake, rig *intakeRig, fail bool) {
	if !fail {
		return
	}
	var failed atomic.Bool
	in.stored = interceptedStoredMessages{
		storedMessages: rig.publisher,
		next:           rig.publisher.NextStoredMessage,
		last: func(ctx context.Context, subject string) (uint64, error) {
			if subject == stateSubject && failed.CompareAndSwap(false, true) {
				return 0, errors.New("stream floor unavailable")
			}
			return rig.publisher.LastStoredSequence(ctx, subject)
		},
	}
}

// requireLineageUnplaced fails an ordered row that logged lineageUnplacedLine, and an open row
// whose lines do not name each stream range of its unplaced messages: a run of them with no other
// message of the project between them. Each line must name one such range exactly, and each range
// must be named; the fill and the read may both name one.
func requireLineageUnplaced(t *testing.T, rig *intakeRig, unplaced []int, seqs []uint64) {
	t.Helper()
	records := rig.logRecords(lineageUnplacedLine)
	if len(unplaced) == 0 {
		if len(records) != 0 {
			t.Errorf("logged %v, want no %q line: every retained message is placed", records, lineageUnplacedLine)
		}
		return
	}
	type streamRange struct {
		from, through uint64
		messages      int
	}
	var ranges []streamRange
	for i, index := range unplaced {
		if i > 0 && index == unplaced[i-1]+1 {
			ranges[len(ranges)-1].through = seqs[index]
			ranges[len(ranges)-1].messages++
			continue
		}
		ranges = append(ranges, streamRange{from: seqs[index], through: seqs[index], messages: 1})
	}
	named := make([]bool, len(ranges))
	for _, record := range records {
		reason, _ := record["reason"].(string)
		at := slices.IndexFunc(ranges, func(r streamRange) bool {
			return record["from"] == float64(r.from) && record["through"] == float64(r.through) && record["messages"] == float64(r.messages)
		})
		if record["level"] != "WARN" || record["project"] != "INFRA" || reason == "" || at < 0 {
			t.Errorf("logged %v, want WARN for INFRA with a reason, naming one of the stream ranges %+v", record, ranges)
			continue
		}
		named[at] = true
	}
	for i, r := range ranges {
		if !named[i] {
			t.Errorf("logged no %q line naming stream sequences %d to %d, %d messages (lines %v)", lineageUnplacedLine, r.from, r.through,
				r.messages, records)
		}
	}
}

// firstLineagePosition is the first lineagePositionLine the rig's intakes logged, nil for none.
func firstLineagePosition(rig *intakeRig) map[string]any {
	if records := rig.logRecords(lineagePositionLine); len(records) > 0 {
		return records[0]
	}
	return nil
}

// requireLineagePosition fails unless first, the first lineagePositionLine, of a read or of a
// fill, names INFRA and one of by, or, where by is empty, unless no such line was logged.
func requireLineagePosition(t *testing.T, first map[string]any, by []string) {
	t.Helper()
	if len(by) == 0 {
		if first != nil {
			t.Errorf("logged %v, want no %q line: the cursor kept its stream position", first, lineagePositionLine)
		}
		return
	}
	if first == nil {
		t.Errorf("logged no %q line, want the first scan's, by one of %v", lineagePositionLine, by)
		return
	}
	named, _ := first["by"].(string)
	if first["level"] != "INFO" || first["project"] != "INFRA" || (first["scan"] != "read" && first["scan"] != "fill") ||
		!slices.Contains(by, named) {
		t.Errorf("the first %q line is %v, want INFO for INFRA of a read or a fill, by one of %v", lineagePositionLine, first, by)
	}
}

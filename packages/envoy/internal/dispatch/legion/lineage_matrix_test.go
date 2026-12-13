package legion

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// lineageUnplacedLine is the WARN line of the retained state messages a scan of a cursor with no
// stream position can place neither before nor after the cursor's baseline, which the intake
// passes unapplied: it names the project, why (reason), the stream sequences of the first and the
// last of them (from, through) and their count (messages).
const lineageUnplacedLine = "legion intake: retained state messages that nothing places before or after the cursor's baseline are passed"

// lineagePositionLine is the INFO line of each whole read of a cursor with no stream position (scan
// "read"), and of the fill that gives such a cursor its first one (scan "fill"), naming what placed
// the cursor (by).
const lineagePositionLine = "legion intake: a scan of a cursor with no stream position"

// dRun is run D of the rig's store, r0Run run R0 of the other store (otherStateID), whose run
// otherRun is R1, and uRun run U of a third store, uStore, which neither the cursor nor any
// snapshot of the matrix holds.
const (
	dRun   = "7b2e4d91-3c6a-4f08-a5d7-1e9c0b8f2a64"
	r0Run  = "2d8f6a13-9e4b-4c71-b0a5-5f3e7c1d9b28"
	uRun   = "c6f1a8d3-4b2e-4e97-9a05-8d3b6f2e1c74"
	uStore = "e2b7c4f9-1a6d-4c38-b5e2-7f9d0a3c6b81"
)

// lineageRuns is the run and the store of each run letter of the matrix; a move's phase is its
// letter and its sequence.
var lineageRuns = map[string]struct{ run, store string }{
	"a": {rigRun, rigStateID}, "b": {bRun, rigStateID}, "c": {cRun, rigStateID}, "d": {dRun, rigStateID},
	"t": {otherRun, otherStateID}, "t0": {r0Run, otherStateID}, "u": {uRun, uStore},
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
	by      []string
	restart bool
}

func (row lineageRow) open() bool {
	return len(row.unplaced) > 0
}

// lineagePath is how a row's intake takes the retained messages: the take-over's address read of
// a typed address (T), the deliveries on a retired one (R), or on a retired one after a replay
// that stopped before its record (restart).
type lineagePath int

const (
	lineageTakeOver lineagePath = iota
	lineageDelivery
	lineageRestart
)

func lineageRows() []lineageRow {
	r1 := slices.Concat(lineageBoot("t", 1), lineageMoves("t", 2, 4))
	unplacedR1 := []int{0, 1, 2, 3}
	recentRead := func(t *testing.T, rig *intakeRig) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(t.Context(), insertRead, "INFRA", time.Now().UTC(), true, nil, 100, readKindRead, nil); err != nil {
			t.Fatalf("record a good read after the cursor's last move: %v", err)
		}
	}
	return []lineageRow{
		{num: 1, name: "L2 baseline retained", stream: slices.Concat(lineageMoves("a", 50, 50), lineageBoot("b", 51), lineageMoves("b", 52, 54)),
			snap: lineagePoint{letter: "b", seq: 54}, want: []string{"b 52", "b 53", "b 54"}, at: lineagePoint{letter: "b", seq: 54},
			onR: true, by: []string{"cursor-run"}},
		{num: 2, name: "L3 successor boot at next", stream: slices.Concat(lineageBoot("b", 51), lineageMoves("b", 52, 54)),
			snap: lineagePoint{letter: "b", seq: 54}, want: []string{"b 52", "b 53", "b 54"}, at: lineagePoint{letter: "b", seq: 54},
			onR: true, by: []string{"store-sequence"}, restart: true},
		{num: 3, name: "L3 third run", stream: slices.Concat(lineageBoot("b", 51), lineageMoves("b", 52, 54), lineageBoot("c", 55), lineageMoves("c", 56, 56)),
			snap: lineagePoint{letter: "c", seq: 56}, want: []string{"b 52", "b 53", "b 54", "c 56"}, at: lineagePoint{letter: "c", seq: 56},
			onR: true, by: []string{"store-sequence"}, restart: true},
		{num: 4, name: "L4a boot past a gap", stream: slices.Concat(lineageBoot("b", 53), lineageMoves("b", 54, 56)),
			snap: lineagePoint{letter: "b", seq: 56}, want: []string{"b 54", "b 55", "b 56"}, at: lineagePoint{letter: "b", seq: 56},
			onR: true, by: []string{"store-sequence"}},
		{num: 5, name: "L4a no boot", stream: lineageMoves("b", 51, 60),
			snap: lineagePoint{letter: "b", seq: 60},
			want: []string{"b 51", "b 52", "b 53", "b 54", "b 55", "b 56", "b 57", "b 58", "b 59", "b 60"},
			at:   lineagePoint{letter: "b", seq: 60}, onR: true, by: []string{"store-sequence"}},
		{num: 6, name: "L4a lower boot", stream: slices.Concat(lineageBoot("b", 30), lineageMoves("b", 31, 33)),
			snap: lineagePoint{letter: "b", seq: 33}, want: []string{"b 31", "b 32", "b 33"}, at: lineagePoint{letter: "b", seq: 33},
			onR: true, by: []string{"snapshot-run"}},
		{num: 7, name: "L1 changed store, known position", keepsPosition: true, stream: r1,
			snap: lineagePoint{letter: "t", seq: 4}, want: []string{"t 2", "t 3", "t 4"}, at: lineagePoint{letter: "t", seq: 4},
			onR: true, restart: true},
		{num: 8, name: "L5a changed store after retained baseline", stream: slices.Concat(lineageMoves("a", 50, 50), r1),
			snap: lineagePoint{letter: "t", seq: 4}, want: []string{"t 2", "t 3", "t 4"}, at: lineagePoint{letter: "t", seq: 4},
			onR: true, by: []string{"cursor-run"}},
		{num: 9, name: "L5b O6", delivered: true, stream: r1,
			snap: lineagePoint{letter: "t", seq: 4}, want: []string{"t 2", "t 3", "t 4"}, at: lineagePoint{letter: "t", seq: 4},
			onR: true, by: []string{"delivery"}, restart: true},
		{num: 10, name: "O6 with the baseline retained",
			after: func(t *testing.T, rig *intakeRig) {
				t.Helper()
				if _, err := rig.database.Pool.Exec(t.Context(), insertRead, "INFRA", time.Now().UTC(), true, nil, 100, readKindEvents, nil); err != nil {
					t.Fatalf("record a move by delivery after the starting read: %v", err)
				}
			},
			stream: slices.Concat(lineageMoves("t0", 1, 1), lineageMoves("a", 50, 50), lineageBoot("t", 2), lineageMoves("t", 3, 5)),
			snap:   lineagePoint{letter: "t", seq: 5}, want: []string{"t 3", "t 4", "t 5"}, at: lineagePoint{letter: "t", seq: 5},
			onR: true, by: []string{"cursor-run"}},
		{num: 11, name: "L4b O6", delivered: true,
			stream: slices.Concat(lineageBoot("c", 30), lineageMoves("c", 31, 32), lineageBoot("b", 33), lineageMoves("b", 34, 34)),
			snap:   lineagePoint{letter: "b", seq: 34}, want: []string{"c 31", "c 32", "b 34"}, at: lineagePoint{letter: "b", seq: 34},
			onR: true, by: []string{"delivery"}},
		{num: 12, name: "L4c O6", delivered: true, stream: slices.Concat(lineageBoot("b", 30), lineageMoves("b", 31, 32)),
			snap: lineagePoint{letter: "d", seq: 35}, want: []string{"b 31", "b 32", "d 35"}, at: lineagePoint{letter: "d", seq: 35},
			onR: true, by: []string{"delivery"}},
		{num: 13, name: "L5a' O6", delivered: true, stream: slices.Concat(lineageMoves("c", 45, 45), lineageMoves("a", 51, 52)),
			snap: lineagePoint{letter: "a", seq: 52}, want: []string{"c 45", "a 51", "a 52"}, at: lineagePoint{letter: "a", seq: 52},
			onR: true, by: []string{"kept", "delivery"}},
		{num: 14, name: "L5a'", stream: slices.Concat(lineageMoves("c", 45, 45), lineageMoves("a", 51, 52)),
			snap: lineagePoint{letter: "a", seq: 52}, want: []string{"a 51", "a 52"}, at: lineagePoint{letter: "a", seq: 52},
			unplaced: []int{0}, onR: true, by: []string{"kept", "cursor-run"}},
		{num: 15, name: "L5b", stream: r1,
			snap: lineagePoint{letter: "t", seq: 4}, want: []string{"t 4"}, at: lineagePoint{letter: "t", seq: 4},
			unplaced: unplacedR1, onR: true, by: []string{"none"}, restart: true},
		{num: 16, name: "O6 boundary: newer good read", delivered: true, after: recentRead, stream: r1,
			snap: lineagePoint{letter: "t", seq: 4}, want: []string{"t 4"}, at: lineagePoint{letter: "t", seq: 4},
			unplaced: unplacedR1, by: []string{"none"}},
		{num: 17, name: "O6 boundary: last move over a week ago", delivered: true,
			after: func(t *testing.T, rig *intakeRig) {
				t.Helper()
				if _, err := rig.database.Pool.Exec(t.Context(), `update legion_reads set recorded_at = now() - interval '8 days'
					where project = 'INFRA' and kind = 'events'`); err != nil {
					t.Fatalf("age the cursor's last move by delivery: %v", err)
				}
			},
			stream: r1, snap: lineagePoint{letter: "t", seq: 4}, want: []string{"t 4"}, at: lineagePoint{letter: "t", seq: 4},
			unplaced: unplacedR1, by: []string{"none"}},
		{num: 18, name: "O5 boundary: snapshot of another store",
			stream: slices.Concat(lineageBoot("b", 30), lineageMoves("b", 31, 31), lineageBoot("t", 1), lineageMoves("t", 2, 2)),
			snap:   lineagePoint{letter: "t", seq: 2}, want: []string{"t 2"}, at: lineagePoint{letter: "t", seq: 2},
			unplaced: []int{0, 1, 2, 3}, onR: true, by: []string{"none"}},
		{num: 19, name: "O5 boundary: another run first",
			stream: slices.Concat(lineageBoot("b", 30), lineageMoves("b", 31, 31), lineageBoot("c", 32), lineageMoves("c", 33, 33)),
			snap:   lineagePoint{letter: "c", seq: 33}, want: []string{"c 33"}, at: lineagePoint{letter: "c", seq: 33},
			unplaced: []int{0, 1, 2, 3}, onR: true, by: []string{"none"}},
		{num: 20, name: "L4c", stream: slices.Concat(lineageBoot("b", 30), lineageMoves("b", 31, 31)),
			snap: lineagePoint{letter: "d", seq: 35}, want: []string{"d 35"}, at: lineagePoint{letter: "d", seq: 35},
			unplaced: []int{0, 1}, onR: true, by: []string{"none"}},
		{num: 21, name: "O4: take-over read fails, then another store", when: liveAfterFailedRead, live: r1,
			snap: lineagePoint{letter: "t", seq: 4}, want: []string{"t 4"}, at: lineagePoint{letter: "t", seq: 4},
			unplaced: unplacedR1, by: []string{"failed"}},
		{num: 22, name: "O4 bound: a message between the floor and the scan", when: liveDuringHeldRead, live: lineageMoves("a", 51, 51),
			snap: lineagePoint{letter: "a", seq: 50}, snapPhase: "planning", want: []string{"a 51"}, at: lineagePoint{letter: "a", seq: 51},
			by: []string{"cursor-run"}},
		{num: 23, name: "snapshot before the retained tail, same store", when: liveDuringHeldRead,
			stream: slices.Concat(lineageBoot("b", 51), lineageMoves("b", 52, 52)), live: lineageMoves("b", 53, 54),
			snap: lineagePoint{letter: "b", seq: 52}, want: []string{"b 52", "b 53", "b 54"}, at: lineagePoint{letter: "b", seq: 54},
			by: []string{"store-sequence"}},
		{num: 24, name: "snapshot before the retained tail, past a gap", when: liveDuringHeldRead,
			stream: slices.Concat(lineageBoot("b", 53), lineageMoves("b", 54, 54)), live: lineageMoves("b", 55, 56),
			snap: lineagePoint{letter: "b", seq: 54}, want: []string{"b 54", "b 55", "b 56"}, at: lineagePoint{letter: "b", seq: 56},
			by: []string{"store-sequence"}},
		{num: 25, name: "O4: nothing of the project retained",
			snap: lineagePoint{letter: "b", seq: 54}, want: []string{"b 54"}, at: lineagePoint{letter: "b", seq: 54},
			by: []string{"stream-end"}},
		{num: 26, name: "a message of the cursor's run between two skipped spans",
			stream: slices.Concat(lineageBoot("b", 30), lineageMoves("b", 31, 31), lineageMoves("a", 49, 49), lineageMoves("c", 45, 45),
				lineageBoot("d", 51), lineageMoves("d", 52, 52)),
			snap: lineagePoint{letter: "d", seq: 52}, want: []string{"d 52"}, at: lineagePoint{letter: "d", seq: 52},
			unplaced: []int{3}, onR: true, by: []string{"cursor-run"}},
		{num: 27, name: "a third store's message inside the unplaced span",
			stream: slices.Concat(lineageBoot("t", 1), lineageMoves("u", 7, 7), lineageMoves("t", 2, 4)),
			snap:   lineagePoint{letter: "t", seq: 4}, want: []string{"t 4"}, at: lineagePoint{letter: "t", seq: 4},
			unplaced: []int{0, 2, 3, 4}, onR: true, by: []string{"none"}},
	}
}

// TestTheLineageMatrix: INFRA's cursor stands at A 50 of the rig's store, made by a read or by a
// delivery, and is a legacy one, with no stream position, when its intake starts and finds a row's
// state messages retained. Each move a run's lineage places after the cursor's baseline is
// recorded once, in its order, and the snapshot's values after them; the cursor catches up at the
// snapshot's run, store and sequence owing nothing. A row is ordered where every retained message
// is placed, and open where some are not: those are passed unapplied, named on a WARN line. Each row
// runs where the project's address is typed, so its take-over makes an address read beside the
// deliveries (T), where deliveries on a retired address drive it (R), and for some rows where a
// replay of an intake stopped before its record came first (restart). On path T the first scan of
// the cursor, the take-over's read or a delivery's fill, logs what placed the cursor.
func TestTheLineageMatrix(t *testing.T) {
	t.Parallel()
	for _, row := range lineageRows() {
		name := fmt.Sprintf("%02d %s", row.num, row.name)
		if row.open() {
			name += " open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Run("T", func(t *testing.T) {
				t.Parallel()
				runLineageRow(t, row, lineageTakeOver)
			})
			if row.onR {
				t.Run("R", func(t *testing.T) {
					t.Parallel()
					runLineageRow(t, row, lineageDelivery)
				})
			}
			if row.restart {
				t.Run("restart", func(t *testing.T) {
					t.Parallel()
					runLineageRow(t, row, lineageRestart)
				})
			}
		})
	}
}

func runLineageRow(t *testing.T, row lineageRow, path lineagePath) {
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, "")
	if path == lineageTakeOver {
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
		baseline := rig.lastStreamSeq()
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
			rig.publishIn("INFRA", of.run, of.store, time.Now().UTC(), false, event)
			seqs = append(seqs, rig.lastStreamSeq())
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
	switch row.when {
	case liveAfterFailedRead:
		daemon.refuses(http.StatusServiceUnavailable)
	case liveDuringHeldRead:
		daemon.serves(snapshot)
		release = daemon.holds(t)
	default:
		daemon.serves(snapshot)
	}
	rig.clock.advance(ReadRetryAfter + time.Second)
	if path == lineageRestart {
		replayBeforeAStop(t, rig, daemon, want)
	}
	rig.start()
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
		daemon.awaitServed(t, "the take-over's read of INFRA's daemon, which the daemon holds", 2)
		publish(row.live)
		release()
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
	requireLineageUnplaced(t, rig, row, seqs)
	if path == lineageTakeOver {
		requireLineagePosition(t, rig, row.by)
	}
}

// replayBeforeAStop is an intake's gap read of INFRA that replays the stream and stops before its
// record, and a second intake's read after it, as a stop and the take-over after it leave them:
// what the first replayed must be a start of want, so no move the second takes is recorded twice.
func replayBeforeAStop(t *testing.T, rig *intakeRig, daemon *fakeDaemon, want []string) {
	t.Helper()
	ctx := t.Context()
	source := ReadSource{Project: "INFRA", StateURL: daemon.URL}
	owed := readOf(source, ReadReasonGap)
	first := newIntake(rig.database.Pool, nil)
	first.clock, first.log, first.stored = rig.clock, rig.logger, rig.publisher
	floor, started := first.streamFloor(ctx), rig.clock.Now().UTC()
	if err := writeReadStart(ctx, rig.database.Pool, "INFRA", started); err != nil {
		t.Fatalf("write the first intake's read start: %v", err)
	}
	read := first.fetchWhole(ctx, source, started)
	read.floor = floor
	if err := first.replaySnapshot(ctx, owed, read); err != nil {
		t.Logf("the first intake's replay: %v", err)
	}
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); len(got) > len(want) || !slices.Equal(got, want[:len(got)]) {
		t.Errorf("INFRA-1's phase history after the first intake's replay is %v, want a start of %v", got, want)
	}
	second := newIntake(rig.database.Pool, nil)
	second.clock, second.log, second.stored = rig.clock, rig.logger, rig.publisher
	var pending *wholeRead
	if _, err := second.readWhole(ctx, owed, &pending); err != nil {
		t.Logf("the second intake's read: %v", err)
	}
}

// requireLineageUnplaced fails an ordered row that logged lineageUnplacedLine, and an open row
// that logged none or one that does not name its unplaced messages.
func requireLineageUnplaced(t *testing.T, rig *intakeRig, row lineageRow, seqs []uint64) {
	t.Helper()
	records := rig.logRecords(lineageUnplacedLine)
	if !row.open() {
		if len(records) != 0 {
			t.Errorf("logged %v, want no %q line: every retained message is placed", records, lineageUnplacedLine)
		}
		return
	}
	from, through := seqs[row.unplaced[0]], seqs[row.unplaced[len(row.unplaced)-1]]
	if len(records) == 0 {
		t.Errorf("logged no %q line, want one naming stream sequences %d to %d, %d messages", lineageUnplacedLine, from, through, len(row.unplaced))
	}
	for _, record := range records {
		reason, _ := record["reason"].(string)
		if record["level"] != "WARN" || record["project"] != "INFRA" || reason == "" || record["from"] != float64(from) ||
			record["through"] != float64(through) || record["messages"] != float64(len(row.unplaced)) {
			t.Errorf("logged %v, want WARN for INFRA with a reason, from %d, through %d and %d messages", record, from, through, len(row.unplaced))
		}
	}
}

// requireLineagePosition fails unless the first lineagePositionLine, of a read or of a fill, names
// INFRA and one of by, or, where by is empty, unless no such line was logged.
func requireLineagePosition(t *testing.T, rig *intakeRig, by []string) {
	t.Helper()
	records := rig.logRecords(lineagePositionLine)
	if len(by) == 0 {
		if len(records) != 0 {
			t.Errorf("logged %v, want no %q line: the cursor kept its stream position", records, lineagePositionLine)
		}
		return
	}
	if len(records) == 0 {
		t.Errorf("logged no %q line, want the first scan's, by one of %v", lineagePositionLine, by)
		return
	}
	first := records[0]
	named, _ := first["by"].(string)
	if first["level"] != "INFO" || first["project"] != "INFRA" || (first["scan"] != "read" && first["scan"] != "fill") ||
		!slices.Contains(by, named) {
		t.Errorf("the first %q line is %v, want INFO for INFRA of a read or a fill, by one of %v", lineagePositionLine, first, by)
	}
}

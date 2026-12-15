package legion

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAFillThatFailsAfterItsFirstTakeStillNamesTheRestoredMessagesItPassed: a legacy cursor at
// A 50, whose last move came by a whole read, meets in stream order C 45 (a late row the baseline
// holds), D 30 (a step down of the store's sequence: a late row after a restore that nothing places
// against the baseline), the boot of B 51 at the cursor's next sequence, and B 52. The first
// delivery's fill passes C 45 and D 30, takes B 51, which gives the cursor its first stream
// position, and goes on. Once that position is past D 30 no later scan meets D 30 again, so the
// fill names D 30 on a WARN, with the project, a reason and D 30's stream range, right after that
// first take. The control path reads the stream without a fault and must log that WARN. One fault
// path fails, once, the fill's first stream read past the end its survey read to, which comes after
// its takes of B 51 and B 52; another has the database fail the take of B 52, the commit after the
// one that gave the cursor its stream position, once. Each fault fires only once the cursor holds a
// stream position, which its control checks, and the fill tried again starts past B 51: the WARN
// must not wait for the fill's end, and is logged once. A last path ends the stream at B 51 and has
// the database refuse B 51 for good: the fill passes it with no events (skipRefused), which still
// gives the cursor its stream position, so the fill names D 30 then, and the refused read that
// follows, past that position, meets D 30 no more.
func TestAFillThatFailsAfterItsFirstTakeStillNamesTheRestoredMessagesItPassed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		fault, dbFault, refused bool
	}{
		{name: "no fault (control)"},
		{name: "a stream read fails", fault: true},
		{name: "the database fails the take after the first", dbFault: true},
		{name: "the database refuses the first take for good", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIntakeRig(t)
			daemon := newFakeDaemon(t, "")
			seedLegionProject(t, rig.database, "INFRA", daemon.URL)
			daemon.serves(daemonState("INFRA", 50, planning("INFRA")))
			rig.start()
			rig.awaitStartingRead("INFRA")
			rig.stop()

			var seqs []uint64
			publish := func(points ...lineagePoint) {
				for _, point := range points {
					of := lineageRuns[point.letter]
					event := change(point.seq, "INFRA-1", moved(FieldPhase, fmt.Sprintf("%s %d", point.letter, point.seq)))
					if point.boot {
						event = booted(point.seq, stateSchema, 2)
					}
					rig.publishInOn(cmp.Or(of.lane, "infra"), "INFRA", of.run, of.store, time.Now().UTC(), false, event)
					seqs = append(seqs, rig.lastStreamSeq())
				}
			}
			stream := slices.Concat(lineageMoves("c", 45, 45), lineageMoves("d", 30, 30), lineageBoot("b", 51), lineageMoves("b", 52, 52))
			last := 52
			if tc.refused {
				stream, last = stream[:3], 51
			}
			publish(stream...)
			if _, err := rig.database.Pool.Exec(t.Context(), `update legion_event_cursors
				set stream_seq = null, stream_subject = null where project = 'INFRA'`); err != nil {
				t.Fatalf("make INFRA's cursor a legacy one: %v", err)
			}
			daemon.serves(daemonStateIn("INFRA", last, inPhase(fmt.Sprintf("b %d", last)), rigStateID, bRun))
			rig.clock.advance(ReadRetryAfter + time.Second)

			failAt := seqs[len(seqs)-1] + 1 // the first sequence past the end the fill's survey read to
			var failed atomic.Bool
			fired := func() bool { return false }
			if tc.dbFault {
				fired = failTheCommitAfterTheFirstPosition(t, rig)
			}
			if tc.refused {
				fired = refuseTheFirstTake(t, rig)
			}
			rig.startWith(func(in *Intake) {
				if !tc.fault {
					return
				}
				reader := in.stored
				in.stored = interceptedStoredMessages{storedMessages: reader,
					next: func(ctx context.Context, subject string, seq uint64) (storedMessage, error) {
						if seq == failAt && infraPositioned(ctx, rig) && failed.CompareAndSwap(false, true) {
							return storedMessage{}, errors.New("temporary stream-get failure")
						}
						return reader.NextStoredMessage(ctx, subject, seq)
					}}
			})
			if !rig.runUntil(func() bool {
				c := cursorOf(t, rig.database, "INFRA")
				return rig.acknowledgedAll() && c.lastSeq != nil && *c.lastSeq == int64(last) && !c.readOwed
			}, 2*ReadRetryAfter, 30*time.Second) {
				t.Logf("the intakes' log:\n%s", rig.logs.String())
				t.Fatalf("INFRA's cursor never settled at %d owing nothing: it is %s, INFRA-1's phase history is %v",
					last, cursorOf(t, rig.database, "INFRA"), history(t, rig.database, "INFRA", "INFRA-1", FieldPhase))
			}
			rig.drained("INFRA")
			if tc.fault && !failed.Load() {
				t.Fatalf("control: no stream read at sequence %d, past the surveyed end, failed once the cursor held a stream position", failAt)
			}
			if tc.dbFault && !fired() {
				t.Fatal("control: the database never failed the take of B 52")
			}
			if tc.refused && !fired() {
				t.Fatal("control: the database never refused the take of B 51")
			}
			if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); slices.Contains(got, `"d 30"`) {
				t.Fatalf("INFRA-1's phase history %v records D 30, which nothing places: this row expects it passed under a WARN", got)
			}
			d30 := seqs[1]
			if named := namingWarns(rig, d30, d30); len(named) != 1 {
				t.Logf("the intakes' log:\n%s", rig.logs.String())
				t.Errorf("%d %q WARNs name D 30 alone at stream sequence %d, want 1: the fill passed it unrecorded with no WARN, or named it twice (unplaced lines %v)",
					len(named), lineageUnplacedLine, d30, rig.logRecords(lineageUnplacedLine))
			}
		})
	}
}

// TestAReplayThatFailsAfterItsFirstCommitStillNamesTheMessagesItPassed: a legacy cursor at A 50
// meets in stream order B 30 and B 31 (late rows the baseline holds), A 49 (its own run below its
// sequence), C 45 (a step down after A 49: a late row after a restore that nothing places), the boot
// of D 51 and D 52 and D 53, and the read the fill owes records the snapshot at D 53. The first
// delivery's fill stops at C 45, a lower counter of another run, and owes the read: the read's
// replay records D 51 to D 53, the first of which gives the cursor its first stream position, passes
// C 45 unrecorded and names it on a WARN, and logs the scan's position line. The control reads with
// no fault. One fault fails, once, the replay's own read of D 53 again: the intake's payload budget
// is lowered so the scan lets every payload go and reads each message again where it records it
// (Intake.full), and the fault fires only once the cursor holds a stream position, which its control
// checks. Another has the database fail the replay's commit after the one that gave the cursor its
// stream position. The runner then makes the read again in place, and its replay goes on with the
// first one's pass (replayPass) from the step that failed: it meets C 45 no more, so the WARN and
// the position line are each logged once. A read made again by a fresh intake, which has no such
// pass, is TestAReplayThatFailsPartWayKeepsWhatItRecordedForTheReadMadeAgain's.
func TestAReplayThatFailsAfterItsFirstCommitStillNamesTheMessagesItPassed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		streamFault, dbFault bool
	}{
		{name: "no fault (control)"},
		{name: "a stream read fails", streamFault: true},
		{name: "the database fails the commit after the first", dbFault: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newIntakeRig(t)
			daemon := newFakeDaemon(t, "")
			seedLegionProject(t, rig.database, "INFRA", daemon.URL)
			daemon.serves(daemonState("INFRA", 50, planning("INFRA")))
			rig.start()
			rig.awaitStartingRead("INFRA")
			rig.stop()

			var seqs []uint64
			for _, point := range slices.Concat(lineageBoot("b", 30), lineageMoves("b", 31, 31), lineageMoves("a", 49, 49),
				lineageMoves("c", 45, 45), lineageBoot("d", 51), lineageMoves("d", 52, 53)) {
				of := lineageRuns[point.letter]
				event := change(point.seq, "INFRA-1", moved(FieldPhase, fmt.Sprintf("%s %d", point.letter, point.seq)))
				if point.boot {
					event = booted(point.seq, stateSchema, 2)
				}
				rig.publishIn("INFRA", of.run, of.store, time.Now().UTC(), false, event)
				seqs = append(seqs, rig.lastStreamSeq())
			}
			if _, err := rig.database.Pool.Exec(ctx, `update legion_event_cursors
				set stream_seq = null, stream_subject = null where project = 'INFRA'`); err != nil {
				t.Fatalf("make INFRA's cursor a legacy one: %v", err)
			}
			daemon.serves(daemonStateIn("INFRA", 53, inPhase("d 53"), rigStateID, dRun))
			rig.clock.advance(ReadRetryAfter + time.Second)

			failAt := seqs[6] // D 53
			var failed atomic.Bool
			fired := func() bool { return false }
			if tc.dbFault {
				fired = failTheCommitAfterTheFirstPosition(t, rig)
			}
			rig.startWith(func(in *Intake) {
				if !tc.streamFault {
					return
				}
				in.scanBudget = 1
				reader := in.stored
				in.stored = interceptedStoredMessages{storedMessages: reader,
					next: func(ctx context.Context, subject string, seq uint64) (storedMessage, error) {
						if seq == failAt && infraPositioned(ctx, rig) && failed.CompareAndSwap(false, true) {
							return storedMessage{}, errors.New("temporary stream-get failure")
						}
						return reader.NextStoredMessage(ctx, subject, seq)
					}}
			})
			if !rig.runUntil(func() bool {
				c := cursorOf(t, rig.database, "INFRA")
				return rig.acknowledgedAll() && c.lastSeq != nil && *c.lastSeq == 53 && !c.readOwed
			}, 2*ReadRetryAfter, 30*time.Second) {
				t.Logf("the intakes' log:\n%s", rig.logs.String())
				t.Fatalf("INFRA's cursor never settled at 53 owing nothing: it is %s, INFRA-1's phase history is %v",
					cursorOf(t, rig.database, "INFRA"), history(t, rig.database, "INFRA", "INFRA-1", FieldPhase))
			}
			rig.drained("INFRA")
			if tc.streamFault && !failed.Load() {
				t.Fatalf("control: no stream read of D 53 at sequence %d failed once the cursor held a stream position", failAt)
			}
			if tc.dbFault && !fired() {
				t.Fatal("control: the database never failed the replay's commit after the first")
			}
			want := []string{`"planning"`, `"d 52"`, `"d 53"`}
			if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, want) {
				t.Errorf("INFRA-1's phase history is %v, want %v", got, want)
			}
			c45 := seqs[3]
			if named := namingWarns(rig, c45, c45); len(named) != 1 {
				t.Logf("the intakes' log:\n%s", rig.logs.String())
				t.Errorf("%d %q WARNs name C 45 alone at stream sequence %d, want 1 (unplaced lines %v)", len(named), lineageUnplacedLine, c45,
					rig.logRecords(lineageUnplacedLine))
			}
			positioned := slices.DeleteFunc(rig.logRecords(lineagePositionLine), func(record map[string]any) bool {
				return record["project"] != "INFRA" || record["scan"] != "read" || record["by"] != "cursor-run"
			})
			if len(positioned) != 1 {
				t.Errorf("%d %q lines name the read's scan placed by cursor-run, want 1 (position lines %v)", len(positioned),
					lineagePositionLine, rig.logRecords(lineagePositionLine))
			}
		})
	}
}

// TestAReplayThatFailsPartWayKeepsWhatItRecordedForTheReadMadeAgain: the stream of
// TestAReplayThatFailsAfterItsFirstCommit..., read by a gap read made before any delivery, so the
// replay is what records D 51 and D 52. The intake's payload budget is lowered so the replay reads
// each message again where it records it, and that read of D 53 fails once, after the commits of
// D 51 and D 52. The read's pending replay result then holds what the failed replay got to: its
// floor at D 52, the snapshot run's counter at 52, the retry it owed, and its pass, not done,
// standing at D 53. The read is made again two ways. The same intake makes it from that result: its
// replay goes on with the pass from D 53. A fresh intake, as a stop of the process leaves it, makes
// it with no such result: the first replay's commit of D 51, of another run, gave the cursor its
// stream position under a baseline the stream does not place (cursor.unplacedSeq), so this replay
// counts the messages at or below D 52 only in the store's order and records D 53. Either way the
// read records D 53 and the snapshot, and C 45's WARN is logged once, right after the first
// replay's first commit, which the fresh intake's read has no other way to see logged; the fresh
// intake's read logs a position line of its own, by replay.
func TestAReplayThatFailsPartWayKeepsWhatItRecordedForTheReadMadeAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fresh bool
	}{
		{name: "the same intake makes the read again"},
		{name: "a fresh intake makes the read again", fresh: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig, daemon := legacyCursorAt50(t)
			seqs := publishLineage(rig, slices.Concat(lineageBoot("b", 30), lineageMoves("b", 31, 31), lineageMoves("a", 49, 49),
				lineageMoves("c", 45, 45), lineageBoot("d", 51), lineageMoves("d", 52, 53)))
			makeLegacy(t, rig)
			daemon.serves(daemonStateIn("INFRA", 53, inPhase("d 53"), rigStateID, dRun))
			rig.clock.advance(ReadRetryAfter + time.Second)

			failAt := seqs[6] // D 53
			var failed atomic.Bool
			in := directIntake(rig, func(in *Intake) {
				in.scanBudget = 1
				in.stored = interceptedStoredMessages{storedMessages: rig.publisher,
					next: func(ctx context.Context, subject string, seq uint64) (storedMessage, error) {
						if seq == failAt && infraPositioned(ctx, rig) && failed.CompareAndSwap(false, true) {
							return storedMessage{}, errors.New("temporary stream-get failure")
						}
						return rig.publisher.NextStoredMessage(ctx, subject, seq)
					}}
			})
			owed := readOf(infraSource(t, rig), ReadReasonGap)
			var pending fetchedRead
			if read, _, err := in.readWhole(ctx, owed, nil, &pending); err == nil || !failed.Load() {
				t.Fatalf("control: the replay's read of D 53 again failed %v once INFRA's cursor held a stream position, and the read answered %+v, %v; want that failure",
					failed.Load(), read, err)
			}
			got := pending.replay
			if pending.read == nil || got.floor != int64(seqs[5]) || got.seq != 52 || !got.retryOwed || got.pass == nil || got.pass.done ||
				got.pass.at >= len(got.pass.place.scan.messages) || got.pass.place.scan.messages[got.pass.at].stored.Sequence != failAt {
				t.Fatalf("after the failed replay the read holds %+v with replay %+v, want the read, floor %d (D 52), seq 52, retry owed and a pass that is not done standing at D 53 (%d): what the replay recorded through D 52",
					pending.read, got, seqs[5], failAt)
			}
			again := in
			if tc.fresh {
				again, pending = directIntake(rig), fetchedRead{}
			}
			read, came, err := again.readWhole(ctx, owed, nil, &pending)
			if err != nil || read == nil || read.failure != nil || came != readMoved {
				t.Fatalf("the read made again = %+v, %v, %v; want a good read that moves the cursor", read, came, err)
			}
			if got, want := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase), []string{`"planning"`, `"d 52"`, `"d 53"`}; !slices.Equal(got, want) {
				t.Errorf("INFRA-1's phase history is %v, want %v", got, want)
			}
			if position, _ := streamPositionOf(t, rig.database, "INFRA"); position == nil || *position != int64(seqs[6]) {
				t.Errorf("INFRA's stream position is %s, want D 53's %d", orNone(position), seqs[6])
			}
			if named := namingWarns(rig, seqs[3], seqs[3]); len(named) != 1 {
				t.Errorf("%d %q WARNs name C 45 alone at stream sequence %d, want 1 (unplaced lines %v)", len(named), lineageUnplacedLine, seqs[3],
					rig.logRecords(lineageUnplacedLine))
			}
			// The fresh intake's read meets a cursor whose position the first replay gave it under a
			// baseline the stream does not place (cursor.unplacedSeq), and logs its own line, by replay.
			wantBy := []any{placedCursorRun}
			if tc.fresh {
				wantBy = append(wantBy, placedReplay)
			}
			positioned := rig.logRecords(lineagePositionLine)
			var by []any
			for _, record := range positioned {
				by = append(by, record["by"])
			}
			if !slices.Equal(by, wantBy) {
				t.Errorf("the %q lines name %v, want %v (position lines %v)", lineagePositionLine, by, wantBy, positioned)
			}
		})
	}
}

// TestTheReadAfterADeferredReadNamesItsRangesAgain: a legacy cursor at A 50, whose own message the
// stream no longer holds, meets in stream order D 45, the boot of C 51 and C 52. The snapshot, B 40,
// is of the cursor's store below its sequence, so the store's sequence went back: a read judges
// D 45 a late row nothing orders against the baseline, and names it. The first read's floor cannot
// be read, so nothing orders C 51 against the snapshot either, and that read defers: it records
// nothing, names D 45 and owes the read again. The intake keeps no memory of what a read named, so
// the scan that meets D 45 next names it again as it judges it, and loses no move. Where the read
// made again comes first, with a floor, it names D 45 a second time and records C 51 and C 52
// before the snapshot. Where the first delivery's fill comes first, it knows no snapshot and sees
// no restore: it passes D 45 as a late row the baseline holds with no WARN, takes C 51 and C 52,
// and the read the deferral owes starts past them.
func TestTheReadAfterADeferredReadNamesItsRangesAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		fillFirst bool
		named     int
	}{
		{name: "the read made again comes first", named: 2},
		{name: "the first delivery's fill comes first", fillFirst: true, named: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig, daemon := legacyCursorAt50(t)
			seqs := publishLineage(rig, slices.Concat(lineageMoves("d", 45, 45), lineageBoot("c", 51), lineageMoves("c", 52, 52)))
			makeLegacy(t, rig)
			daemon.serves(daemonStateIn("INFRA", 40, inPhase("b 40"), rigStateID, bRun))
			rig.clock.advance(ReadRetryAfter + time.Second)

			in := directIntake(rig, func(in *Intake) { failLineageFloor(in, rig, true) })
			owed := readOf(infraSource(t, rig), ReadReasonGap)
			if read, came, err := in.readWhole(ctx, owed, nil, &fetchedRead{}); err != nil || read == nil || read.failure != nil || came != readDeferred {
				t.Fatalf("the read with no floor = %+v, %v, %v; want a good read that defers", read, came, err)
			}
			d45 := seqs[0]
			if named := namingWarns(rig, d45, d45); len(named) != 1 {
				t.Fatalf("control: %d %q WARNs name D 45 alone at stream sequence %d after the deferred read, want its 1 (unplaced lines %v)",
					len(named), lineageUnplacedLine, d45, rig.logRecords(lineageUnplacedLine))
			}
			rig.clock.advance(ReadRetryAfter + time.Second)
			if tc.fillFirst {
				rig.start()
				if !rig.runUntil(func() bool {
					c := cursorOf(t, rig.database, "INFRA")
					return rig.acknowledgedAll() && c.lastSeq != nil && *c.lastSeq == 40 && !c.readOwed
				}, 2*ReadRetryAfter, 30*time.Second) {
					t.Logf("the intakes' log:\n%s", rig.logs.String())
					t.Fatalf("INFRA's cursor never settled at 40 owing nothing: it is %s", cursorOf(t, rig.database, "INFRA"))
				}
				rig.drained("INFRA")
			} else if read, came, err := in.readWhole(ctx, owed, nil, &fetchedRead{}); err != nil || read == nil || read.failure != nil || came != readMoved {
				t.Fatalf("the read made again = %+v, %v, %v; want a good read that moves the cursor", read, came, err)
			}
			if c := cursorOf(t, rig.database, "INFRA"); c.lastSeq == nil || *c.lastSeq != 40 {
				t.Errorf("INFRA's cursor is %s, want it at the snapshot's 40", c)
			}
			if got, want := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase), []string{`"planning"`, `"c 52"`, `"b 40"`}; !slices.Equal(got, want) {
				t.Errorf("INFRA-1's phase history is %v, want %v: a move was lost", got, want)
			}
			if named := namingWarns(rig, d45, d45); len(named) != tc.named {
				t.Logf("the intakes' log:\n%s", rig.logs.String())
				t.Errorf("%d %q WARNs name D 45 alone at stream sequence %d, want %d (unplaced lines %v)", len(named), lineageUnplacedLine, d45,
					tc.named, rig.logRecords(lineageUnplacedLine))
			}
		})
	}
}

// TestTheReadAfterADeferredReadNamesWhatItsOwnSnapshotLeavesUnordered: a legacy cursor at A 50,
// whose own message the stream no longer holds, meets in stream order D 44, C 60, E 30 and F 70.
// The first read's snapshot is B 52, and its floor cannot be read: D 44 is a late row the baseline
// holds; C 60 places nothing, since the store's sequence steps down after it; E 30 is a late row
// after that step down that nothing orders; and F 70, which the store's sequence places, is of
// another run above the snapshot that nothing orders against it, so the read defers, naming C 60
// and E 30 and not D 44. The daemon's store is restored before the next read, whose snapshot, G 40,
// is below the cursor's sequence, and whose floor is read: that snapshot shows a restore, so D 44
// is now a late row nothing orders. The second read records F 70 before its snapshot, and must name
// D 44. The second read is made by the intake that deferred, and, as a control, by a fresh intake.
func TestTheReadAfterADeferredReadNamesWhatItsOwnSnapshotLeavesUnordered(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fresh bool
	}{
		{name: "the intake that deferred makes the second read"},
		{name: "a fresh intake makes the second read (control)", fresh: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig, daemon := legacyCursorAt50(t)
			seqs := publishLineage(rig, slices.Concat(lineageMoves("d", 44, 44), lineageMoves("c", 60, 60), lineageMoves("e", 30, 30),
				lineageMoves("f", 70, 70)))
			makeLegacy(t, rig)
			daemon.serves(daemonStateIn("INFRA", 52, inPhase("b 52"), rigStateID, bRun))
			rig.clock.advance(ReadRetryAfter + time.Second)

			in := directIntake(rig, func(in *Intake) { failLineageFloor(in, rig, true) })
			owed := readOf(infraSource(t, rig), ReadReasonGap)
			if read, came, err := in.readWhole(ctx, owed, nil, &fetchedRead{}); err != nil || read == nil || read.failure != nil || came != readDeferred {
				t.Fatalf("the read with no floor = %+v, %v, %v; want a good read that defers", read, came, err)
			}
			d44 := seqs[0]
			if named := namingWarns(rig, d44, d44); len(named) != 0 {
				t.Fatalf("control: the deferred read named D 44 at stream sequence %d (%v), want it passed as a late row its baseline holds",
					d44, named)
			}

			daemon.serves(daemonStateIn("INFRA", 40, inPhase("g 40"), rigStateID, gRun))
			rig.clock.advance(ReadRetryAfter + time.Second)
			second := in
			if tc.fresh {
				second = directIntake(rig)
			}
			if read, came, err := second.readWhole(ctx, owed, nil, &fetchedRead{}); err != nil || read == nil || read.failure != nil || came != readMoved {
				t.Fatalf("the second read = %+v, %v, %v; want a good read that moves the cursor", read, came, err)
			}
			if got, want := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase), []string{`"planning"`, `"f 70"`, `"g 40"`}; !slices.Equal(got, want) {
				t.Errorf("INFRA-1's phase history is %v, want %v", got, want)
			}
			if named := namingWarns(rig, d44, d44); len(named) != 1 {
				t.Logf("the intakes' log:\n%s", rig.logs.String())
				t.Errorf("%d %q WARNs name D 44 alone at stream sequence %d, want the second read's 1: D 44 is neither recorded nor named (unplaced lines %v)",
					len(named), lineageUnplacedLine, d44, rig.logRecords(lineageUnplacedLine))
			}
		})
	}
}

// TestAReadMadeAgainAfterItsRecordFailedRecordsNoOldRowAsAMove: a legacy cursor at A 50; the
// snapshot is T 5, of another store. While the daemon holds the read, T 4 and C 45 reach the
// stream. The replay records T 4, which is above the read's floor and so after the baseline, and
// that commit gives the cursor its first stream position; it passes C 45, of the cursor's store and
// another run below its sequence, as a late row the baseline holds. The database then refuses the
// read's record, and the failed read's record in its place, and the read is made again two ways.
// The same intake makes it from its pending result: that read's replay is done already
// (replayPass), so it is not made again against the cursor the first replay's commit gave a stream
// position, past which C 45 would be a new move. A fresh intake, as a stop of the process between
// that commit and the read's record leaves it, makes it with no pending result: the commit of T 4
// kept the baseline, which the stream does not place, and marked the position it gave the cursor
// (cursor.unplacedSeq), so this read's replay judges C 45 as a late row again. INFRA-1's history
// holds T 4 and the snapshot, and no row of C 45. The control refuses nothing.
func TestAReadMadeAgainAfterItsRecordFailedRecordsNoOldRowAsAMove(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		fault, fresh bool
	}{
		{name: "the record fails twice and the same intake makes the read again", fault: true},
		{name: "the record fails twice and a fresh intake makes the read again", fault: true, fresh: true},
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
			publishLineage(rig, slices.Concat(lineageMoves("t", 4, 4), lineageMoves("c", 45, 45)))
			release()
			first := testwait.Receive(t, "the first read", done)
			if tc.fault {
				if first.err == nil {
					t.Fatalf("control: the read's record was not refused: %+v", first.read)
				}
				again := in
				if tc.fresh {
					again, pending = directIntake(rig), fetchedRead{}
				}
				if read, _, err := again.readWhole(ctx, owed, nil, &pending); err != nil || read == nil || read.failure != nil {
					t.Fatalf("the read made again = %+v, %v; want a good read", read, err)
				}
			} else if first.err != nil || first.read == nil || first.read.failure != nil {
				t.Fatalf("the read = %+v, %v; want a good read", first.read, first.err)
			}
			if got, want := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase), []string{`"planning"`, `"t 4"`, `"t 5"`}; !slices.Equal(got, want) {
				t.Errorf("INFRA-1's phase history is %v, want %v: the replay made again recorded C 45, a row the baseline holds, as a move",
					got, want)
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

// TestAReadMadeAgainAfterAFailedRecordNamesWhatItsReplayPassedOnce: a legacy cursor at A 50, whose
// own message the stream no longer holds, meets D 45 below the read's floor; the snapshot, B 40, is
// of the cursor's store below its sequence, so D 45 is a late row nothing orders, which the replay
// names at its end. The database then refuses the read's record, and the failed read's record in
// its place, once each. Between the replay and that record C 46 is published. The read is made
// again from its pending result, whose replay is done (replayPass): D 45 is named once, and C 46,
// which no replay of the read met, is named by none and left past the read's stream position to its
// own delivery, as a message published between a replay and its read's record always is.
func TestAReadMadeAgainAfterAFailedRecordNamesWhatItsReplayPassedOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig, daemon := legacyCursorAt50(t)
	seqs := publishLineage(rig, lineageMoves("d", 45, 45))
	makeLegacy(t, rig)
	daemon.serves(daemonStateIn("INFRA", 40, inPhase("b 40"), rigStateID, bRun))
	rig.clock.advance(ReadRetryAfter + time.Second)
	failTheReadsRecordTwice(t, rig)

	in := directIntake(rig)
	var published atomic.Bool
	in.replayed = func() {
		if published.CompareAndSwap(false, true) {
			seqs = append(seqs, publishLineage(rig, lineageMoves("c", 46, 46))...)
		}
	}
	owed := readOf(infraSource(t, rig), ReadReasonGap)
	var pending fetchedRead
	if read, _, err := in.readWhole(ctx, owed, nil, &pending); err == nil || !published.Load() {
		t.Fatalf("control: the read with its record refused twice answered %+v, %v, and C 46 was published %v; want an error after C 46",
			read, err, published.Load())
	}
	if read, came, err := in.readWhole(ctx, owed, nil, &pending); err != nil || read == nil || read.failure != nil || came != readMoved {
		t.Fatalf("the read made again = %+v, %v, %v; want a good read that moves the cursor", read, came, err)
	}
	for i, want := range []int{1, 0} {
		if named := namingWarns(rig, seqs[i], seqs[i]); len(named) != want {
			t.Errorf("%d %q WARNs name stream sequence %d alone, want %d (unplaced lines %v)", len(named), lineageUnplacedLine, seqs[i], want,
				rig.logRecords(lineageUnplacedLine))
		}
	}
	if position, _ := streamPositionOf(t, rig.database, "INFRA"); position == nil || *position >= int64(seqs[1]) {
		t.Errorf("INFRA's stream position is %s, want one below C 46's %d, which its delivery takes", orNone(position), seqs[1])
	}
}

// failTheReadsRecordTwice has the test's database refuse the first two legion_reads rows of kind
// read that INFRA's whole reads write: a read's record, and the failed read's record in its place.
func failTheReadsRecordTwice(t *testing.T, rig *intakeRig) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), `
		create sequence fail_record_twice;
		create function fail_record_twice() returns trigger language plpgsql as $$
		begin
			if new.project = 'INFRA' and new.kind = 'read' then
				if nextval('fail_record_twice') <= 2 then
					raise exception 'temporary database failure';
				end if;
			end if;
			return new;
		end $$;
		create trigger fail_record_twice before insert on legion_reads
			for each row execute function fail_record_twice()`); err != nil {
		t.Fatalf("make the database fail the read's record twice: %v", err)
	}
}

// legacyCursorAt50 is a rig whose INFRA cursor a starting read put at A 50, with the intake
// stopped, and INFRA's daemon.
func legacyCursorAt50(t *testing.T) (*intakeRig, *fakeDaemon) {
	t.Helper()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, "")
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	daemon.serves(daemonState("INFRA", 50, planning("INFRA")))
	rig.start()
	rig.awaitStartingRead("INFRA")
	rig.stop()
	return rig, daemon
}

// publishLineage publishes points on INFRA's lanes, each a move of INFRA-1 to its letter and
// sequence or a boot, and answers their stream sequences.
func publishLineage(rig *intakeRig, points []lineagePoint) []uint64 {
	var seqs []uint64
	for _, point := range points {
		of := lineageRuns[point.letter]
		event := change(point.seq, "INFRA-1", moved(FieldPhase, fmt.Sprintf("%s %d", point.letter, point.seq)))
		if point.boot {
			event = booted(point.seq, stateSchema, 2)
		}
		rig.publishInOn(cmp.Or(of.lane, "infra"), "INFRA", of.run, of.store, time.Now().UTC(), false, event)
		seqs = append(seqs, rig.lastStreamSeq())
	}
	return seqs
}

// makeLegacy takes INFRA's stream position away, as a cursor of a build before stream positions
// stands.
func makeLegacy(t *testing.T, rig *intakeRig) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), `update legion_event_cursors
		set stream_seq = null, stream_subject = null where project = 'INFRA'`); err != nil {
		t.Fatalf("make INFRA's cursor a legacy one: %v", err)
	}
}

// directIntake is an intake on the rig's database, clock, log and stream that no durable delivers
// to: a test makes its whole reads itself, before any delivery, so no fill takes their messages
// first, and reads what a read leaves pending (fetchedRead), which only a direct call of readWhole
// shows. Each of configure then changes it, as rig.startWith's does the rig's intake.
func directIntake(rig *intakeRig, configure ...func(*Intake)) *Intake {
	in := newIntake(rig.database.Pool, nil)
	in.clock, in.log, in.stored = rig.clock, rig.logger, rig.publisher
	for _, change := range configure {
		change(in)
	}
	return in
}

// infraSource is INFRA's read source.
func infraSource(t *testing.T, rig *intakeRig) ReadSource {
	t.Helper()
	source, err := ReadSourceOf(t.Context(), rig.database.Pool, "INFRA")
	if err != nil {
		t.Fatalf("read INFRA's read source: %v", err)
	}
	return source
}

// namingWarns is the lineageUnplacedLine WARNs of INFRA, with a reason, whose stream range is from
// through through.
func namingWarns(rig *intakeRig, from, through uint64) []map[string]any {
	return slices.DeleteFunc(rig.logRecords(lineageUnplacedLine), func(record map[string]any) bool {
		return record["level"] != "WARN" || record["project"] != "INFRA" || record["reason"] == "" ||
			record["from"] != float64(from) || record["through"] != float64(through)
	})
}

// infraPositioned reports whether INFRA's cursor holds a stream position: a scan of the cursor has
// committed a message that gave it one. A stream fault that waits for it lands after that commit.
func infraPositioned(ctx context.Context, rig *intakeRig) bool {
	var positioned bool
	err := rig.database.Pool.QueryRow(ctx, `select stream_seq is not null from legion_event_cursors where project = 'INFRA'`).Scan(&positioned)
	return err == nil && positioned
}

// failTheCommitAfterTheFirstPosition has the test's database fail, once, the first write of INFRA's
// cursor that moves a stream position the cursor already holds: the commit after the one that gave
// the cursor its first stream position. The failure is no refusal for good (refusedForGood), so the
// intake tries the step again. It answers whether the failure fired.
func failTheCommitAfterTheFirstPosition(t *testing.T, rig *intakeRig) func() bool {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), `
		create sequence fail_position_once;
		create function fail_position_once() returns trigger language plpgsql as $$
		begin
			if old.project = 'INFRA' and old.stream_seq is not null and new.stream_seq is distinct from old.stream_seq then
				if nextval('fail_position_once') = 1 then
					raise exception 'temporary database failure';
				end if;
			end if;
			return new;
		end $$;
		create trigger fail_position_once before update on legion_event_cursors
			for each row execute function fail_position_once()`); err != nil {
		t.Fatalf("make the database fail the commit after the first stream position once: %v", err)
	}
	return func() bool {
		var called bool
		if err := rig.database.Pool.QueryRow(context.Background(), `select is_called from fail_position_once`).Scan(&called); err != nil {
			t.Fatalf("read whether the database failed the commit: %v", err)
		}
		return called
	}
}

// refuseTheFirstTake has the test's database refuse for good, once, the first move of INFRA's events
// a take writes (its legion_reads row of kind events), with a check violation (SQLSTATE 23514, which
// refusedForGood counts as for good), as the database refuses a message it can never write. It
// answers whether the refusal fired.
func refuseTheFirstTake(t *testing.T, rig *intakeRig) func() bool {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), `
		create sequence refuse_take_once;
		create function refuse_take_once() returns trigger language plpgsql as $$
		begin
			if new.project = 'INFRA' and new.kind = 'events' then
				if nextval('refuse_take_once') = 1 then
					raise exception 'a state message the database refuses for good' using errcode = 'check_violation';
				end if;
			end if;
			return new;
		end $$;
		create trigger refuse_take_once before insert on legion_reads
			for each row execute function refuse_take_once()`); err != nil {
		t.Fatalf("make the database refuse the first take for good once: %v", err)
	}
	return func() bool {
		var called bool
		if err := rig.database.Pool.QueryRow(context.Background(), `select is_called from refuse_take_once`).Scan(&called); err != nil {
			t.Fatalf("read whether the database refused the take: %v", err)
		}
		return called
	}
}

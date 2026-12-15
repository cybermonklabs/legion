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
// stream position. The read is then made again in place, past the position the first try left,
// where it meets C 45 no more: the WARN and the position line must not wait for the replay to reach
// its end, and each is logged once.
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
// stream position past D 52, the snapshot run's counter at 52, the retry it owed and the names it
// logged. The read made again from that result records D 53 and the snapshot.
func TestAReplayThatFailsPartWayKeepsWhatItRecordedForTheReadMadeAgain(t *testing.T) {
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
	in := directIntake(rig)
	in.scanBudget = 1
	in.stored = interceptedStoredMessages{storedMessages: rig.publisher,
		next: func(ctx context.Context, subject string, seq uint64) (storedMessage, error) {
			if seq == failAt && infraPositioned(ctx, rig) && failed.CompareAndSwap(false, true) {
				return storedMessage{}, errors.New("temporary stream-get failure")
			}
			return rig.publisher.NextStoredMessage(ctx, subject, seq)
		}}
	owed := readOf(infraSource(t, rig), ReadReasonGap)
	var pending fetchedRead
	if read, _, err := in.readWhole(ctx, owed, nil, &pending); err == nil || !failed.Load() {
		t.Fatalf("control: the replay's read of D 53 again failed %v once INFRA's cursor held a stream position, and the read answered %+v, %v; want that failure",
			failed.Load(), read, err)
	}
	got := pending.replay
	if pending.read == nil || got.floor != int64(seqs[5]) || got.seq != 52 || !got.retryOwed || !got.named {
		t.Fatalf("after the failed replay the read holds %+v with replay %+v, want the read and floor %d (D 52), seq 52, retry owed and named: what the replay recorded through D 52",
			pending.read, got, seqs[5])
	}
	read, came, err := in.readWhole(ctx, owed, nil, &pending)
	if err != nil || read == nil || read.failure != nil || came != readMoved {
		t.Fatalf("the read made again = %+v, %v, %v; want a good read that moves the cursor", read, came, err)
	}
	if got, want := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase), []string{`"planning"`, `"d 52"`, `"d 53"`}; !slices.Equal(got, want) {
		t.Errorf("INFRA-1's phase history is %v, want %v", got, want)
	}
	if position, _ := streamPositionOf(t, rig.database, "INFRA"); position == nil || *position != int64(seqs[6]) {
		t.Errorf("INFRA's stream position is %v, want D 53's %d", position, seqs[6])
	}
}

// TestADeferredReadNamesItsUnplacedMessagesOnce: a legacy cursor at A 50, whose own message the
// stream no longer holds, meets in stream order D 45 and the boot of C 51. The snapshot, B 40, is of
// the cursor's store below its sequence, so the store's sequence went back: the read judges D 45 a
// late row nothing orders against the baseline, and names it. The first read's floor cannot be
// read, so nothing orders C 51 against the snapshot either, and that read defers: it moves no
// stream position, names D 45 and owes the read again. Two scans can meet D 45 next. The read made
// again, with a floor, records C 51 before the snapshot, and names nothing the deferred read named
// while the cursor stands where that read left it. The first delivery's fill, which knows no
// snapshot and sees no restore, passes D 45 as a late row the baseline holds and names nothing.
// Either way D 45 is named once.
func TestADeferredReadNamesItsUnplacedMessagesOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		fillFirst bool
	}{
		{name: "the read made again comes first"},
		{name: "the first delivery's fill comes first", fillFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig, daemon := legacyCursorAt50(t)
			seqs := publishLineage(rig, slices.Concat(lineageMoves("d", 45, 45), lineageBoot("c", 51)))
			makeLegacy(t, rig)
			daemon.serves(daemonStateIn("INFRA", 40, inPhase("b 40"), rigStateID, bRun))
			rig.clock.advance(ReadRetryAfter + time.Second)

			in := directIntake(rig)
			failLineageFloor(in, rig, true)
			owed := readOf(infraSource(t, rig), ReadReasonGap)
			var pending fetchedRead
			if read, came, err := in.readWhole(ctx, owed, nil, &pending); err != nil || read == nil || read.failure != nil || came != readDeferred {
				t.Fatalf("the read with no floor = %+v, %v, %v; want a good read that defers", read, came, err)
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
			d45 := seqs[0]
			if named := namingWarns(rig, d45, d45); len(named) != 1 {
				t.Logf("the intakes' log:\n%s", rig.logs.String())
				t.Errorf("%d %q WARNs name D 45 alone at stream sequence %d, want 1 (unplaced lines %v)", len(named), lineageUnplacedLine, d45,
					rig.logRecords(lineageUnplacedLine))
			}
		})
	}
}

// TestAReplayMadeAgainAfterAFailedRecordNamesWhatItMeetsFirst: a legacy cursor at A 50, whose own
// message the stream no longer holds, meets D 45 below the read's floor; the snapshot, B 40, is of
// the cursor's store below its sequence, so D 45 is a late row nothing orders, which the replay
// names at its end. The database then refuses the read's record, and the failed read's record in
// its place, once each. Between the replay and that record C 46 is published, above the read's
// floor: another late row nothing orders. The read is made again from its pending replay result:
// its replay names nothing it named, so D 45 is named once, and names C 46, which it meets first.
func TestAReplayMadeAgainAfterAFailedRecordNamesWhatItMeetsFirst(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig, daemon := legacyCursorAt50(t)
	seqs := publishLineage(rig, lineageMoves("d", 45, 45))
	makeLegacy(t, rig)
	daemon.serves(daemonStateIn("INFRA", 40, inPhase("b 40"), rigStateID, bRun))
	rig.clock.advance(ReadRetryAfter + time.Second)
	if _, err := rig.database.Pool.Exec(ctx, `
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
	for i, name := range []string{"D 45", "C 46"} {
		if named := namingWarns(rig, seqs[i], seqs[i]); len(named) != 1 {
			t.Errorf("%d %q WARNs name %s alone at stream sequence %d, want 1 (unplaced lines %v)", len(named), lineageUnplacedLine, name,
				seqs[i], rig.logRecords(lineageUnplacedLine))
		}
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
// first.
func directIntake(rig *intakeRig) *Intake {
	in := newIntake(rig.database.Pool, nil)
	in.clock, in.log, in.stored = rig.clock, rig.logger, rig.publisher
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

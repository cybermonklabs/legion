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

	"github.com/sjawhar/envoy/internal/bus"
)

// TestAFillThatFailsAfterItsFirstTakeStillNamesTheRestoredMessagesItPassed: a legacy cursor at
// A 50, whose last move came by a whole read, meets in stream order C 45 (a late row the baseline
// holds), D 30 (a step down of the store's sequence: a late row after a restore that nothing places
// against the baseline), the boot of B 51 at the cursor's next sequence, and B 52. The first
// delivery's fill passes C 45 and D 30, takes B 51, which gives the cursor its first stream
// position, and goes on. Spec v8 has the scan that gives the cursor its first stream position pass
// D 30 unrecorded and log a WARN naming the project, a reason and D 30's stream range. The control
// path reads the stream without a fault and must log that WARN. One fault path fails the stream
// read of B 52 once, wherever the fill reads it, which is before any take; another has the database
// fail the take of B 52, the commit after the one that gave the cursor its stream position, once.
// A retry that starts past B 51 must not lose the WARN.
func TestAFillThatFailsAfterItsFirstTakeStillNamesTheRestoredMessagesItPassed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		fault, dbFault bool
	}{
		{name: "no fault (control)"},
		{name: "a stream read fails", fault: true},
		{name: "the database fails the take after the first", dbFault: true},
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
			publish(slices.Concat(lineageMoves("c", 45, 45), lineageMoves("d", 30, 30), lineageBoot("b", 51), lineageMoves("b", 52, 52))...)
			if _, err := rig.database.Pool.Exec(t.Context(), `update legion_event_cursors
				set stream_seq = null, stream_subject = null where project = 'INFRA'`); err != nil {
				t.Fatalf("make INFRA's cursor a legacy one: %v", err)
			}
			daemon.serves(daemonStateIn("INFRA", 52, inPhase("b 52"), rigStateID, bRun))
			rig.clock.advance(ReadRetryAfter + time.Second)

			failAt := seqs[3] // B 52
			var failed atomic.Bool
			fired := func() bool { return false }
			if tc.dbFault {
				fired = failTheCommitAfterTheFirstPosition(t, rig)
			}
			rig.startWith(func(in *Intake) {
				if !tc.fault {
					return
				}
				reader := in.stored
				in.stored = interceptedStoredMessages{storedMessages: reader,
					next: func(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
						if seq == failAt && failed.CompareAndSwap(false, true) {
							return bus.StoredMessage{}, errors.New("temporary stream-get failure")
						}
						return reader.NextStoredMessage(ctx, subject, seq)
					}}
			})
			if !rig.runUntil(func() bool {
				c := cursorOf(t, rig.database, "INFRA")
				return rig.acknowledgedAll() && c.lastSeq != nil && *c.lastSeq == 52 && !c.readOwed
			}, 2*ReadRetryAfter, 30*time.Second) {
				t.Logf("the intakes' log:\n%s", rig.logs.String())
				t.Fatalf("INFRA's cursor never settled at 52 owing nothing: it is %s, INFRA-1's phase history is %v",
					cursorOf(t, rig.database, "INFRA"), history(t, rig.database, "INFRA", "INFRA-1", FieldPhase))
			}
			rig.drained("INFRA")
			if tc.fault && !failed.Load() {
				t.Fatalf("control: the stream read of B 52 at stream sequence %d was never failed", failAt)
			}
			if tc.dbFault && !fired() {
				t.Fatal("control: the database never failed the take of B 52")
			}
			if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); slices.Contains(got, `"d 30"`) {
				t.Fatalf("INFRA-1's phase history %v records D 30, which nothing places: this row expects it passed under a WARN", got)
			}
			d30 := seqs[1]
			for _, record := range rig.logRecords(lineageUnplacedLine) {
				from, _ := record["from"].(float64)
				through, _ := record["through"].(float64)
				if record["level"] == "WARN" && record["project"] == "INFRA" && record["reason"] != "" &&
					uint64(from) <= d30 && d30 <= uint64(through) {
					return
				}
			}
			t.Logf("the intakes' log:\n%s", rig.logs.String())
			t.Errorf("no %q WARN names D 30 at stream sequence %d: the fill passed it unrecorded with no WARN (unplaced lines %v)",
				lineageUnplacedLine, d30, rig.logRecords(lineageUnplacedLine))
		})
	}
}

// TestAReplayThatFailsAfterItsFirstCommitStillNamesTheMessagesItPassed: a legacy cursor at A 50
// meets in stream order B 30 and B 31 (late rows the baseline holds), A 49 (its own run below its
// sequence), C 45 (a step down after A 49: a late row after a restore that nothing places), the boot
// of D 51 and D 52 and D 53, and a gap read records the snapshot at D 53. The replay records D 51 to
// D 53, the first of which gives the cursor its first stream position, passes C 45 unrecorded and
// names it on a WARN, and logs the scan's position line. The control reads with no fault. One fault
// fails the first stream read of D 53; another has the database fail the replay's commit after the
// one that gave the cursor its stream position. Each failed read is followed by another, which
// starts past whatever position the first left and scans C 45 no more where there is one: the WARN
// and the position line must not depend on the first read reaching its end.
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

			source, err := ReadSourceOf(ctx, rig.database.Pool, "INFRA")
			if err != nil {
				t.Fatal(err)
			}
			owed := readOf(source, ReadReasonGap)
			failAt := seqs[6] // D 53
			var failed atomic.Bool
			first := newIntake(rig.database.Pool, nil)
			first.clock, first.log, first.stored = rig.clock, rig.logger, rig.publisher
			if tc.streamFault {
				first.stored = interceptedStoredMessages{storedMessages: rig.publisher,
					next: func(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
						if seq == failAt && failed.CompareAndSwap(false, true) {
							return bus.StoredMessage{}, errors.New("temporary stream-get failure")
						}
						return rig.publisher.NextStoredMessage(ctx, subject, seq)
					}}
			}
			fired := func() bool { return false }
			if tc.dbFault {
				fired = failTheCommitAfterTheFirstPosition(t, rig)
			}
			var pending *wholeRead
			read, err := first.readWhole(ctx, owed, &pending)
			if tc.streamFault || tc.dbFault {
				if !failed.Load() && !fired() {
					t.Fatalf("control: no fault was injected into the first read: read=%+v error=%v", read, err)
				}
				if err == nil {
					t.Fatalf("the read with a fault answered read=%+v with no error", read)
				}
				rig.clock.advance(ReadRetryAfter + time.Second)
				second := newIntake(rig.database.Pool, nil)
				second.clock, second.log, second.stored = rig.clock, rig.logger, rig.publisher
				pending = nil
				read, err = second.readWhole(ctx, owed, &pending)
			}
			if err != nil || read == nil || read.failure != nil {
				t.Fatalf("the gap read failed: read=%+v error=%v", read, err)
			}
			want := []string{`"planning"`, `"d 52"`, `"d 53"`}
			if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, want) {
				t.Errorf("INFRA-1's phase history is %v, want %v", got, want)
			}
			c45 := seqs[3]
			named := false
			for _, record := range rig.logRecords(lineageUnplacedLine) {
				if record["level"] == "WARN" && record["project"] == "INFRA" && record["reason"] != "" &&
					record["from"] == float64(c45) && record["through"] == float64(c45) && record["messages"] == float64(1) {
					named = true
				}
			}
			if !named {
				t.Logf("the intakes' log:\n%s", rig.logs.String())
				t.Errorf("no %q WARN names C 45 alone, at stream sequence %d (unplaced lines %v)", lineageUnplacedLine, c45,
					rig.logRecords(lineageUnplacedLine))
			}
			positioned := false
			for _, record := range rig.logRecords(lineagePositionLine) {
				if record["project"] == "INFRA" && record["scan"] == "read" && record["by"] == "cursor-run" {
					positioned = true
				}
			}
			if !positioned {
				t.Errorf("no %q line names the read's scan placed by cursor-run (position lines %v)", lineagePositionLine,
					rig.logRecords(lineagePositionLine))
			}
		})
	}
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

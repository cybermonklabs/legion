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
// position, and goes on. Once that position is past D 30 no later scan meets D 30 again, so the
// fill names D 30 on a WARN, with the project, a reason and D 30's stream range, right after that
// first take. The control path reads the stream without a fault and must log that WARN. One fault
// path fails, once, the fill's first stream read past the end its survey read to, which comes after
// its takes of B 51 and B 52; another has the database fail the take of B 52, the commit after the
// one that gave the cursor its stream position, once. Each fault fires only once the cursor holds a
// stream position, which its control checks, and the fill tried again starts past B 51: the WARN
// must not wait for the fill's end, and is logged once.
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

			failAt := seqs[3] + 1 // the first sequence past B 52, the end the fill's survey read to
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
						if seq == failAt && infraPositioned(ctx, rig) && failed.CompareAndSwap(false, true) {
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
				t.Fatalf("control: no stream read at sequence %d, past the surveyed end, failed once the cursor held a stream position", failAt)
			}
			if tc.dbFault && !fired() {
				t.Fatal("control: the database never failed the take of B 52")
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
					next: func(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
						if seq == failAt && infraPositioned(ctx, rig) && failed.CompareAndSwap(false, true) {
							return bus.StoredMessage{}, errors.New("temporary stream-get failure")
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

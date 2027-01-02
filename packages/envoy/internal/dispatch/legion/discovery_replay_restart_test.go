//go:build testhooks

package legion

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestDiscoveryReplayRestartKeepsRetainedPhaseHistory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		forgetPosition bool
		forgetFloor    bool
	}{
		{name: "original_floor_removed", forgetPosition: true, forgetFloor: true},
		{name: "original_floor_only", forgetPosition: true},
		{name: "checkpoint_and_original_floor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIntakeRig(t)
			rig.stopBudget = -1
			const project, issue = "LINUX", "LINUX-1"
			const nextRun = "4b8e1d6a-2c7f-4a93-b5e0-9d3c6f1a8e24"
			seedProject(t, rig.database, project)
			subscription := registerSnapshotDaemon(t, rig, project)
			gate := holdDiscoveryRestartRead(t, rig)
			start := func(in *Intake) { in.discoveryBus = rig.publisher }
			ctx := testwait.Context(t)
			pool := rig.database.Pool

			planningAt := rig.publish(project, change(1, issue, moved("phase", "planning")))
			originalFloor := rig.storedSeq()
			stream, err := rig.publisher.NotificationStreamInfo(ctx)
			if err != nil || !stream.FromLeader || stream.Epoch <= 0 || stream.LastSeq != originalFloor {
				t.Fatalf("read the stream at the original floor %d: %+v, %v", originalFloor, stream, err)
			}
			rig.startWith(start)
			durable := rig.consumerInfo().Name
			first := receiveSnapshotRequest(t, rig, subscription)
			if _, err := grantSnapshotRequest(t, rig, first, 0); err != nil {
				t.Fatalf("accept the first snapshot request: %v", err)
			}
			implementingAt := rig.publish(project, change(2, issue, moved("phase", "implementing")))
			rig.publish(project, change(3, issue, moved("status", "doing")))
			checkpoint := rig.storedSeq()
			firstIssues := strings.Replace(planning(project), `"planning"`, `"implementing"`, 1)
			uploadSnapshot(t, rig, first, daemonState(project, 3, firstIssues))
			testwait.Until(t, "the first whole read to wait on the PostgreSQL gate", func() (int, bool) {
				count := discoveryRestartReadWaiters(t, gate)
				return count, count == 1
			})

			prefix := []discoveryRestartPhase{{`"planning"`, planningAt}, {`"implementing"`, implementingAt}}
			wantFloor := stateStreamPosition{Epoch: stream.Epoch, Sequence: originalFloor, StoreID: rigStateID, Run: rigRun, StateSeq: 3}
			wantPosition := wantFloor
			wantPosition.Sequence = checkpoint
			checkCut := func() {
				t.Helper()
				position, floor, owed, discovered := discoveryRestartPosition(t, rig, project)
				if position == nil || floor == nil || *floor != wantFloor || !owed || discovered {
					t.Fatalf("at the cut, replay position = %+v, floor = %+v, owed = %t, discovered = %t. Want position %+v and floor %+v with only the replay committed",
						position, floor, owed, discovered, wantPosition, wantFloor)
				}
				checkpointFields := *position
				checkpointFields.Resume = nil
				if checkpointFields != wantPosition {
					t.Fatalf("at the cut, replay checkpoint = %+v, want %+v", checkpointFields, wantPosition)
				}
				wantCounters := []replayCounter{{StoreID: rigStateID, Run: rigRun, StateSeq: 3}}
				if resume := position.Resume; resume == nil || resume.Baseline != (replayCounter{}) || !slices.Equal(resume.Counters, wantCounters) {
					t.Fatalf("at the cut, replay resume = %+v, want an empty original baseline and replay counters %v", resume, wantCounters)
				}
				requireLastSeq(t, rig.database, project, 3)
				if got := discoveryRestartPhases(t, rig, project, issue); !slices.EqualFunc(got, prefix, discoveryRestartPhase.equal) {
					t.Fatalf("phase history at the cut = %v, want %v", got, prefix)
				}
				if reads := wholeReadsOf(t, rig.database, project); len(reads) != 0 {
					t.Fatalf("whole reads at the cut = %v, want zero committed", reads)
				}
			}

			testingAt := time.Now().UTC().Truncate(time.Microsecond)
			reviewingAt := testingAt.Add(time.Millisecond)
			rig.publishIn(project, nextRun, otherStateID, testingAt, false, change(1, issue, moved("phase", "testing")))
			firstAfterGap := rig.storedSeq()
			rig.publishIn(project, nextRun, otherStateID, reviewingAt, false, change(2, issue, moved("phase", "reviewing")))
			lastAfterGap := rig.storedSeq()
			js := rig.publisher.JS()
			if err := js.DeleteMsg(testnatsstream.NotificationsStream, checkpoint, natsgo.Context(testwait.Context(t))); err != nil {
				t.Fatalf("delete the checkpoint message at stream sequence %d: %v", checkpoint, err)
			}
			if _, err := js.GetMsg(testnatsstream.NotificationsStream, checkpoint, natsgo.Context(testwait.Context(t))); !errors.Is(err, natsgo.ErrMsgNotFound) {
				t.Fatalf("read the deleted checkpoint message at stream sequence %d: %v, want message not found", checkpoint, err)
			}

			if count := discoveryRestartReadWaiters(t, gate); count != 1 {
				t.Fatalf("whole reads waiting before intake stop = %d, want the first snapshot still blocked", count)
			}
			checkCut()
			rig.stop()
			rig.intake.durable.Stop()
			testwait.Until(t, "the stopped whole read to leave the PostgreSQL gate", func() (int, bool) {
				count := discoveryRestartReadWaiters(t, gate)
				return count, count == 0
			})
			checkCut()
			if err := gate.Rollback(testwait.Context(t)); err != nil {
				t.Fatalf("release the whole-read gate: %v", err)
			}

			if tc.forgetPosition {
				tag, err := pool.Exec(testwait.Context(t), `
					update legion_event_cursors
					set replay_position = null, replay_floor = case when $2 then null else replay_floor end
					where project = $1
				`, project, tc.forgetFloor)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("prepare the position-less cursor before restart: %v, %v", tag, err)
				}
			}

			rig.clock.advance(ReadRetryAfter + time.Second)
			rig.startWith(start)
			if got := rig.consumerInfo().Name; got != durable {
				t.Fatalf("restarted intake took durable %q, want %q", got, durable)
			}
			second := receiveSnapshotRequest(t, rig, subscription)
			if first.ID == second.ID {
				t.Fatalf("the restarted intake reused the first snapshot request %s", first.ID)
			}
			if _, err := grantSnapshotRequest(t, rig, second, 0); err != nil {
				t.Fatalf("accept the restarted intake's snapshot request: %v", err)
			}
			secondIssues := strings.Replace(planning(project), `"planning"`, `"reviewing"`, 1)
			snapshot := strings.NewReplacer(rigStateID, otherStateID, rigRun, nextRun).Replace(daemonState(project, 2, secondIssues))
			uploadSnapshot(t, rig, second, snapshot)
			rig.awaitWholeReads(1)
			rig.settledThrough(lastAfterGap)
			rig.drained(project)

			reads := wholeReadsOf(t, rig.database, project)
			if len(reads) != 1 || !reads[0].ok {
				t.Fatalf("whole reads after restart = %v, want one successful read", reads)
			}
			position, floor, owed, discovered := discoveryRestartPosition(t, rig, project)
			wantFinal := stateStreamPosition{Epoch: stream.Epoch, Sequence: lastAfterGap, StoreID: otherStateID, Run: nextRun, StateSeq: 2}
			if position == nil || *position != wantFinal || floor != nil || owed || !discovered {
				t.Fatalf("after restart, replay position = %+v, floor = %+v, owed = %t, discovered = %t. Want position %+v and the whole read installed",
					position, floor, owed, discovered, wantFinal)
			}
			requireLastSeq(t, rig.database, project, 2)

			got := discoveryRestartPhases(t, rig, project, issue)
			warnings := rig.logRecords("legion intake: retained state cannot be placed against the cursor")
			if tc.forgetFloor {
				want := append(prefix, discoveryRestartPhase{`"reviewing"`, reads[0].readAt})
				if !slices.EqualFunc(got, want, discoveryRestartPhase.equal) {
					t.Fatalf("phase history with the original floor removed = %v, want the snapshot to cover reviewing while the retained testing move is lost", got)
				}
				if len(warnings) != 1 || warnings[0]["project"] != project ||
					warnings[0]["firstStreamSequence"] != float64(firstAfterGap) || warnings[0]["lastStreamSequence"] != float64(lastAfterGap) {
					t.Fatalf("warnings with the original floor removed = %v, want only the range %d-%d", warnings, firstAfterGap, lastAfterGap)
				}
				return
			}
			want := append(prefix, discoveryRestartPhase{`"testing"`, testingAt}, discoveryRestartPhase{`"reviewing"`, reviewingAt})
			if !slices.EqualFunc(got, want, discoveryRestartPhase.equal) || len(warnings) != 0 {
				t.Fatalf("phase history after restart = %v, want %v exactly once and in order. Unplaceable ranges = %v", got, want, warnings)
			}
		})
	}
}

func holdDiscoveryRestartRead(t *testing.T, rig *intakeRig) pgx.Tx {
	t.Helper()
	pool := rig.database.Pool
	if _, err := pool.Exec(testwait.Context(t), `
		create function block_discovery_restart_read() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(8884, 6);
			return new;
		end;
		$$;
		create trigger block_discovery_restart_read before insert on legion_reads
		for each row when (new.project = 'LINUX' and new.kind = 'read')
		execute function block_discovery_restart_read();
	`); err != nil {
		t.Fatalf("install the whole-read gate: %v", err)
	}
	gate, err := pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatalf("open the whole-read gate transaction: %v", err)
	}
	t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
	if _, err := gate.Exec(testwait.Context(t), `select pg_advisory_xact_lock(8884, 6)`); err != nil {
		t.Fatalf("hold the whole-read gate: %v", err)
	}
	return gate
}

func discoveryRestartReadWaiters(t *testing.T, gate pgx.Tx) int {
	t.Helper()
	var count int
	if err := gate.QueryRow(testwait.Context(t), `
		select count(*) from pg_locks
		where locktype = 'advisory' and classid = 8884 and objid = 6 and objsubid = 2
			and not granted and pg_backend_pid() = any(pg_blocking_pids(pid))
	`).Scan(&count); err != nil {
		t.Fatalf("count waiters blocked by the whole-read gate: %v", err)
	}
	return count
}

func discoveryRestartPosition(t *testing.T, rig *intakeRig, project string) (position, floor *stateStreamPosition, owed, discovered bool) {
	t.Helper()
	err := rig.database.Pool.QueryRow(testwait.Context(t), `
		select replay_position, replay_floor, read_owed, discovered_at is not null
		from legion_event_cursors where project = $1
	`, project).Scan(&position, &floor, &owed, &discovered)
	if err != nil {
		t.Fatalf("read the persisted replay boundary for %s: %v", project, err)
	}
	return position, floor, owed, discovered
}

type discoveryRestartPhase struct {
	value     string
	changedAt time.Time
}

func (move discoveryRestartPhase) equal(other discoveryRestartPhase) bool {
	return move.value == other.value && move.changedAt.Equal(other.changedAt)
}

func discoveryRestartPhases(t *testing.T, rig *intakeRig, project, issue string) []discoveryRestartPhase {
	t.Helper()
	rows, err := rig.database.Pool.Query(testwait.Context(t), `
		select value::text, changed_at from legion_observations
		where project = $1 and issue_key = $2 and field = 'phase' order by observed_at
	`, project, issue)
	if err != nil {
		t.Fatalf("read the phase history of %s: %v", issue, err)
	}
	moves, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (discoveryRestartPhase, error) {
		var move discoveryRestartPhase
		err := row.Scan(&move.value, &move.changedAt)
		return move, err
	})
	if err != nil {
		t.Fatalf("read the phase history of %s: %v", issue, err)
	}
	return moves
}

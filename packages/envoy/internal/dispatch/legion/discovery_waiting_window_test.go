//go:build testhooks

package legion

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDiscoveryWaitingWindow(t *testing.T) {
	t.Parallel()
	const preStart = 40
	const captured = preStart + 1
	const total = captured + 20
	for _, tc := range []struct {
		name, project, savedURL string
		skipRetainedPrefix      bool
	}{
		{name: "corrupted replay position", project: "TESTU", skipRetainedPrefix: true},
		{name: "saved address", project: "TESTS", savedURL: "https://legacy.example.invalid"},
		{name: "no setting", project: "TESTU"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIntakeRig(t)
			ctx, pool := testwait.Context(t), rig.database.Pool
			project, issue := tc.project, tc.project+"-1"
			phases := [...]string{"planning", "implementing", "testing", "reviewing", "merging", "verifying"}
			firstCommit := rig.clock.peek().UTC().Truncate(time.Microsecond).Add(-time.Minute)
			var want [total]discoveryWaitingMove
			for i := range want {
				want[i] = discoveryWaitingMove{strconv.Quote(phases[i%len(phases)]), firstCommit.Add(time.Duration(i) * time.Millisecond)}
			}
			publish := func(seq int) {
				move := want[seq-1]
				rig.publishIn(project, rigRun, rigStateID, move.ChangedAt, false, change(seq, issue, moved("phase", json.RawMessage(move.Phase))))
			}
			snapshot := func(seq int) string {
				return daemonState(project, seq, fmt.Sprintf(`%q:{"key":%q,"phase":%s}`, issue, issue, want[seq-1].Phase))
			}

			rig.start()
			rig.stop()
			if tc.savedURL != "" {
				seedLegionProject(t, rig.database, project, tc.savedURL)
			} else {
				seedProject(t, rig.database, project)
			}
			requireWaitingWindowSetting(t, rig, project, tc.savedURL, false)
			for seq := 1; seq <= preStart; seq++ {
				publish(seq)
			}
			beforeStart := rig.storedSeq()
			committed := captured
			sub := registerSnapshotDaemon(t, rig, project)
			rig.startWith(func(in *Intake) { in.discoveryBus = rig.publisher })
			request := receiveSnapshotRequest(t, rig, sub)
			if _, err := grantSnapshotRequest(t, rig, request, 0); err != nil {
				t.Fatalf("accept the bounded read: %v", err)
			}
			body := snapshot(committed)
			requireWaitingWindowOverflow(t, rig, project, preStart)
			publish(committed)
			if _, err := BeginStateUpload(ctx, pool, project, request.ID, 0); err != nil {
				t.Fatalf("reserve the bounded upload: %v", err)
			}
			for committed < total {
				committed++
				publish(committed)
			}
			requireWaitingWindowOverflow(t, rig, project, total)
			requireWaitingWindowSetting(t, rig, project, tc.savedURL, false)
			if got := waitingWindowHistory(t, rig, project, issue); len(got) != 0 {
				t.Fatalf("phase history with the authenticated upload held = %v, want empty", got)
			}

			firstExpected := 0
			if tc.skipRetainedPrefix {
				tag, err := pool.Exec(ctx, `
					update legion_event_cursors set replay_position = replay_floor
					where project = $1 and last_seq is null and replay_position is null
						and (replay_floor->>'sequence')::bigint = $2
				`, project, int64(beforeStart))
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("move the replay position over the %d retained moves: %v, %v", preStart, tag, err)
				}
				firstExpected = preStart
			}
			if err := CompleteStateUpload(ctx, pool, project, request.ID, 0, []byte(body)); err != nil {
				t.Fatalf("complete the bounded upload: %v", err)
			}
			rig.awaitWholeReads(1)
			rig.drained(project)
			if reads := wholeReadsOf(t, rig.database, project); len(reads) != 1 || !reads[0].ok {
				t.Fatalf("bounded whole reads = %v, want one successful read", reads)
			}
			requireLastSeq(t, rig.database, project, captured)
			requireWaitingWindowSetting(t, rig, project, tc.savedURL, true)
			if err := compareWaitingWindowHistory(waitingWindowHistory(t, rig, project, issue), want[firstExpected:captured]); err != nil {
				t.Fatalf("%s at the bounded snapshot: %v", issue, err)
			}

			rig.clock.advance(ReadRetryAfter + time.Second)
			answerSnapshotRequest(t, rig, sub, snapshot(committed))
			rig.awaitWholeReads(2)
			rig.settledThrough(rig.storedSeq())
			rig.drained(project)
			if reads := wholeReadsOf(t, rig.database, project); len(reads) != 2 || !reads[1].ok {
				t.Fatalf("whole reads after the later snapshot = %v, want two successful reads", reads)
			}
			requireLastSeq(t, rig.database, project, total)
			got := waitingWindowHistory(t, rig, project, issue)
			if err := compareWaitingWindowHistory(got, want[:]); tc.skipRetainedPrefix {
				if err == nil {
					t.Fatal("the full phase timeline accepted the corrupted replay position")
				}
				t.Logf("the full phase timeline rejected the corrupted replay position: %v", err)
				if err := compareWaitingWindowHistory(got, want[preStart:]); err != nil {
					t.Fatalf("the corrupted replay should omit only the %d pre-start moves: %v", preStart, err)
				}
			} else if err != nil {
				t.Fatalf("%s after recovery: %v", issue, err)
			}
		})
	}
}

func requireWaitingWindowOverflow(t *testing.T, rig *intakeRig, project string, published int) {
	t.Helper()
	const minOverflow = 17
	last := rig.storedSeq()
	var acknowledged int
	rig.until(fmt.Sprintf("%s's waiting cap to acknowledge at least %d distinct moves while the snapshot is held", project, minOverflow), func() (any, bool) {
		info := rig.consumerInfo()
		waiting, parked := rig.waitingOn(project), len(rig.parked())
		acknowledged = published - info.NumAckPending
		crowded := len(rig.logRecords(crowdedLine)) > 0
		return fmt.Sprintf("%d acknowledged, %d waiting, %d parked, crowded=%t, consumer=%+v", acknowledged, waiting, parked, crowded, info),
			info.Delivered.Stream == last && info.Delivered.Consumer == uint64(published) && info.NumPending == 0 &&
				waiting == stateMaxWaiting && info.NumAckPending == waiting+parked && acknowledged >= minOverflow && crowded
	})
	t.Logf("%s acknowledged %d distinct positions past the waiting cap while %d moves were published", project, acknowledged, published)
}

func requireWaitingWindowSetting(t *testing.T, rig *intakeRig, project, savedURL string, installed bool) {
	t.Helper()
	ctx, pool := testwait.Context(t), rig.database.Pool
	setting, err := GetSettings(ctx, pool, project)
	if savedURL != "" && !installed {
		if err != nil || setting.StateURL != savedURL {
			t.Fatalf("setting before the snapshot commits = %+v, %v, want %s", setting, err, savedURL)
		}
	} else if !errors.Is(err, ErrNoSettings) {
		t.Fatalf("visible setting = %+v, %v, want no setting (snapshot installed=%t)", setting, err, installed)
	}
	want := installed || savedURL != ""
	if got, err := ProjectConfigured(ctx, pool, project); err != nil || got != want {
		t.Fatalf("project configured = %t, %v, want %t", got, err, want)
	}
}

type discoveryWaitingMove struct {
	Phase     string
	ChangedAt time.Time
}

func (move discoveryWaitingMove) equal(other discoveryWaitingMove) bool {
	return move.Phase == other.Phase && move.ChangedAt.Equal(other.ChangedAt)
}

func waitingWindowHistory(t *testing.T, rig *intakeRig, project, issue string) []discoveryWaitingMove {
	t.Helper()
	rows, err := rig.database.Pool.Query(testwait.Context(t), `
		select value::text, changed_at from legion_observations
		where project = $1 and issue_key = $2 and field = $3 order by observed_at
	`, project, issue, FieldPhase)
	if err != nil {
		t.Fatalf("read the phase timeline of %s: %v", issue, err)
	}
	moves, err := pgx.CollectRows(rows, pgx.RowToStructByPos[discoveryWaitingMove])
	if err != nil {
		t.Fatalf("collect the phase timeline of %s: %v", issue, err)
	}
	return moves
}

func compareWaitingWindowHistory(got, want []discoveryWaitingMove) error {
	for i := range min(len(got), len(want)) {
		if !got[i].equal(want[i]) {
			return fmt.Errorf("move %d = %+v, want %+v (observed %d moves, want %d)", i+1, got[i], want[i], len(got), len(want))
		}
	}
	if len(got) != len(want) {
		return fmt.Errorf("observed %d moves, want %d", len(got), len(want))
	}
	return nil
}

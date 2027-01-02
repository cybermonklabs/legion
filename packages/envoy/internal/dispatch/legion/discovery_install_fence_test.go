//go:build testhooks

package legion

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDiscoveryRefusesCompletedUploadAfterDaemonFenceRaise(t *testing.T) {
	t.Parallel()
	rig, legacy, readers := newDiscoveryFallbackRig(t)
	const project, issue = discoveryFallbackProject, discoveryFallbackIssue
	const daemon = "legion-daemon:" + project
	const admittedEpoch, raisedEpoch = 1, 2
	ctx, pool := testwait.Context(t), rig.database.Pool
	rig.startWith(func(in *Intake) {
		in.stateReaders, in.discoveryBus = readers, rig.publisher
	})

	if rows, err := (&snapshotTestDaemon{rig: rig, project: project}).pending(); err != nil || rows != 0 {
		t.Fatalf("pending upload before the legacy baseline = %d, %v, want none", rows, err)
	}
	rig.awaitStartingRead(project)
	testingAt := rig.publish(project, change(11, issue, moved("phase", "testing")))
	sequence := rig.storedSeq()
	rig.settledThrough(sequence)
	rig.drained(project)

	stream, err := rig.publisher.NotificationStreamInfo(ctx)
	if err != nil || !stream.FromLeader || stream.Epoch <= 0 || stream.LastSeq != sequence {
		t.Fatalf("notifications stream = %+v, %v, want the leader's position at %d", stream, err, sequence)
	}
	wantPosition := stateStreamPosition{Epoch: stream.Epoch, Sequence: sequence, StoreID: rigStateID, Run: rigRun, StateSeq: 11}
	before := fallbackCursor(t, rig)
	if before.replayPosition == nil || *before.replayPosition != wantPosition || before.readOwed() || before.discoveredAt != nil {
		t.Fatalf("baseline position = %+v, owed = %t, discovery = %v, want %+v with no owed read or discovery receipt",
			before.replayPosition, before.readOwed(), before.discoveredAt, wantPosition)
	}
	values := currentValues(t, rig.database, project)
	if got := values[issue+"/phase"]; got != `"testing"` {
		t.Fatalf("baseline phase = %s, want testing", got)
	}
	phases := discoveryRestartPhases(t, rig, project, issue)
	if len(phases) != 2 || phases[0].value != `"planning"` || !phases[1].equal(discoveryRestartPhase{`"testing"`, testingAt}) {
		t.Fatalf("baseline phase history = %v, want planning followed by testing at %s", phases, testingAt)
	}
	if raised, err := RaiseFence(ctx, pool, project, admittedEpoch, daemon, RaiseHooks{}); err != nil || !raised.Raised || raised.Fence.Epoch != admittedEpoch {
		t.Fatalf("admit the uploading daemon at epoch %d: %+v, %v", admittedEpoch, raised, err)
	}
	if grant, err := CheckInDaemon(ctx, pool, project, admittedEpoch, snapshotCheckIn()); err != nil || grant != nil {
		t.Fatalf("register the epoch %d daemon before its first requested upload: grant %+v, error %v", admittedEpoch, grant, err)
	}
	sub := &snapshotTestDaemon{rig: rig, project: project}
	rig.clock.advance(ReadRetryAfter + time.Second)

	rig.wakeUp()
	request := receiveSnapshotRequest(t, rig, sub)
	if request.Project != project || request.ID == "" {
		t.Fatalf("snapshot request = %+v, want a fresh request for %s", request, project)
	}
	deadline, err := grantSnapshotRequest(t, rig, request, admittedEpoch)
	if err != nil || !deadline.After(request.RequestedAt) {
		t.Fatalf("accept request %s at epoch %d: upload by %s, %v", request.ID, admittedEpoch, deadline, err)
	}

	gate, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the cursor lock transaction: %v", err)
	}
	defer func() { _ = gate.Rollback(context.Background()) }()
	beforeInstall, err := scanCursor(gate.QueryRow(ctx, lockedCursorQuery, project))
	if err != nil || !beforeInstall.exists {
		t.Fatalf("lock the cursor before the upload: %+v, %v", beforeInstall, err)
	}
	if beforeInstall.replayFloor == nil || *beforeInstall.replayFloor != wantPosition || !beforeInstall.readOwed() {
		t.Fatalf("at acceptance, replay floor = %+v, owed = %t, want %+v with the install still owed",
			beforeInstall.replayFloor, beforeInstall.readOwed(), wantPosition)
	}

	snapshot := []byte(daemonState(project, 12, inPhase("reviewing")))
	if reservedBy, err := BeginStateUpload(ctx, pool, project, request.ID, admittedEpoch); err != nil || !reservedBy.Equal(deadline) {
		t.Fatalf("reserve request %s: upload by %s, %v, want %s", request.ID, reservedBy, err, deadline)
	}
	if err := CompleteStateUpload(ctx, pool, project, request.ID, admittedEpoch, snapshot); err != nil {
		t.Fatalf("complete request %s at epoch %d: %v", request.ID, admittedEpoch, err)
	}

	subject, err := projectStateSubject(project)
	if err != nil {
		t.Fatal(err)
	}
	if last, err := rig.publisher.LastStoredSequence(ctx, subject); err != nil || last != sequence {
		t.Fatalf("last project state publication = %d, %v, want the already applied position %d", last, err, sequence)
	}
	scans := rig.awaitLogRecords("legion intake: scanned retained state for a whole read", 2)
	if scan := scans[1]; scan["project"] != project || scan["floor"] != float64(sequence) ||
		scan["through"] != float64(sequence) || scan["positionBy"] != "position" || scan["leftFrom"] != float64(0) {
		t.Fatalf("scan of the completed upload = %v, want exact position %d with no replay beyond it", scan, sequence)
	}
	testwait.Until(t, "the snapshot install to wait on the cursor lock", func() (bool, bool) {
		var waiting bool
		if err := gate.QueryRow(ctx, `select exists (
			select 1 from pg_locks where not granted and pg_backend_pid() = any(pg_blocking_pids(pid))
		)`).Scan(&waiting); err != nil {
			t.Fatalf("check for an install waiting on the cursor: %v", err)
		}
		return waiting, waiting
	})
	if raised, err := RaiseFence(ctx, pool, project, raisedEpoch, daemon, RaiseHooks{}); err != nil || !raised.Raised || raised.Fence.Epoch != raisedEpoch {
		t.Fatalf("raise the fence after upload and replay: %+v, %v", raised, err)
	}
	if err := gate.Rollback(ctx); err != nil {
		t.Fatalf("release the snapshot install: %v", err)
	}

	rig.awaitWholeReads(2)
	rig.drained(project)
	afterValues := currentValues(t, rig.database, project)
	if got := afterValues[issue+"/phase"]; got != `"testing"` {
		t.Fatalf("phase after the fenced upload: got %s, want %s", got, `"testing"`)
	}
	if !maps.Equal(afterValues, values) {
		t.Errorf("current observations after the fenced upload = %v, want %v", afterValues, values)
	}
	if got := discoveryRestartPhases(t, rig, project, issue); !slices.EqualFunc(got, phases, discoveryRestartPhase.equal) {
		t.Errorf("phase history after the fenced upload = %v, want %v", got, phases)
	}
	after := fallbackCursor(t, rig)
	if !slices.Contains(after.readReasons, ReadReasonRetry) {
		t.Errorf("read reasons after the fenced upload = %v, want the read still owed for retry", after.readReasons)
	}
	beforeInstall.readReasons = after.readReasons
	if !reflect.DeepEqual(after, beforeInstall) {
		t.Errorf("cursor after the fenced upload = %+v, want %+v", after, beforeInstall)
	}
	if setting, err := GetSettings(ctx, pool, project); err != nil || setting.StateURL != legacy.URL {
		t.Errorf("saved address after the fenced upload = %+v, %v, want it still visible at %s", setting, err, legacy.URL)
	}
	if got := legacy.calls.Load(); got != 1 {
		t.Errorf("saved-address reads = %d, want only the baseline", got)
	}
	reads := wholeReadsOf(t, rig.database, project)
	if len(reads) != 2 {
		t.Fatalf("whole reads = %v, want the good baseline and the refused install", reads)
	}
	requireWholeRead(t, reads[1], ReadReasonStart, false)
	wantFailure := "record: " + (&StaleEpochError{Project: project, Epoch: admittedEpoch, Fence: raisedEpoch}).Error()
	if got := reads[1]; stateValue(got.error) != wantFailure || got.bytes != len(snapshot) {
		t.Errorf("refused whole read = %v, want %q for the completed %d-byte upload", got, wantFailure, len(snapshot))
	}
}

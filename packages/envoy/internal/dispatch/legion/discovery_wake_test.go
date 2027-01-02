//go:build testhooks

package legion

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const discoveryWakeProject, discoveryWakeIssue = "LINUX", "LINUX-1"

func TestCaughtUpDaemonCheckInDoesNotWakeUnrelatedReaders(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	pool := database.Pool
	const project = discoveryWakeProject
	seedProject(t, database, project)
	listener, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(listener.Release)
	const barrier = "test_daemon_check_in_barrier"
	for _, channel := range []string{SettingsChannel, StateChannel, barrier} {
		if _, err := listener.Exec(ctx, "listen "+channel); err != nil {
			t.Fatal(err)
		}
	}
	checkIn := snapshotCheckIn()
	renew := func(what string, want ...string) {
		t.Helper()
		if grant, err := CheckInDaemon(ctx, pool, project, 0, checkIn); err != nil || grant != nil {
			t.Fatalf("%s: check-in grant %v, error %v, want a renewal without a grant", what, grant, err)
		}
		if _, err := pool.Exec(ctx, `select pg_notify($1, '')`, barrier); err != nil {
			t.Fatal(err)
		}
		var got []string
		for {
			notice, err := listener.Conn().WaitForNotification(ctx)
			if err != nil {
				t.Fatalf("%s: read notifications before the barrier: %v", what, err)
			}
			if notice.Channel == barrier {
				break
			}
			got = append(got, notice.Channel)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: check-in sent %v, want %v", what, got, want)
		}
	}
	renew("first check-in owes discovery", SettingsChannel)
	if _, err := pool.Exec(ctx, `
		insert into legion_event_cursors (project, state_url, state_id, run, last_seq, discovered_at)
		values ($1, '', $2, $3, 1, clock_timestamp())
	`, project, checkIn.StateID, checkIn.StateRun); err != nil {
		t.Fatal(err)
	}
	renew("publication already recorded")
	checkIn.StateSeq = 2
	renew("same run ahead of the cursor", SettingsChannel)
	renew("same publication still not recorded", SettingsChannel)
}

func TestDiscoveryWakeRecoversAfterTheLegacyIntakeAcknowledgesAHolder(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	holder := parkDiscoveryWakeHolder(t, rig, 1, "testing")
	rig.stop()

	rig.startWith(func(in *Intake) { in.discoveryBus = rig.publisher })
	rig.awaitLogRecords(heldLine, 2)
	rig.drained(discoveryWakeProject)
	current := discoveryWakeCursor(t, rig)
	if stateValue(current.readHolder) != int64(holder) || current.readHolds != 2 || !current.readOwed() {
		t.Fatalf("pending holder after discovery takeover = %v, hand-backs = %d, reasons = %v; want holder %d, two hand-backs and a read owed",
			current.readHolder, current.readHolds, current.readReasons, holder)
	}
	rig.stop()

	rig.start()
	rig.settledThrough(holder)
	if _, err := rig.publisher.JS().GetMsg(testnatsstream.NotificationsStream, holder, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("read the holder from retention after the legacy intake acknowledged it: %v", err)
	}
	current = discoveryWakeCursor(t, rig)
	if stateValue(current.readHolder) != int64(holder) || !current.readOwed() {
		t.Fatalf("after the legacy acknowledgement, holder = %v and reasons = %v; want the saved holder %d and a read owed",
			current.readHolder, current.readReasons, holder)
	}
	rig.stop()

	rig.clock.advance(ReadRetryAfter + time.Second)
	sub := registerSnapshotDaemon(t, rig, discoveryWakeProject)
	rig.startWith(func(in *Intake) { in.discoveryBus = rig.publisher })
	answerSnapshotRequest(t, rig, sub, discoveryWakeSnapshot(1))
	rig.drained(discoveryWakeProject)
	current = discoveryWakeCursor(t, rig)
	if current.readHolder != nil || current.readHolds != 0 || current.readOwed() || stateValue(current.lastSeq) != 1 {
		t.Fatalf("after the takeover read, cursor = %+v; want sequence 1 with no holder or read owed", current)
	}
	reads := readRecords(t, rig.database, discoveryWakeProject)
	if len(reads) != 3 || reads[0].ok || reads[1].kind != "events" || !reads[2].ok {
		t.Fatalf("read history = %v, want the failed read, one retained event batch, and one successful snapshot", reads)
	}
	if got := history(t, rig.database, discoveryWakeProject, discoveryWakeIssue, FieldPhase); !slices.Equal(got, []string{`"testing"`}) {
		t.Fatalf("phase history = %v, want the retained testing move once", got)
	}
}

func TestDiscoveryWakeRepairsAnAcknowledgedPositionInTheSameRun(t *testing.T) {
	t.Parallel()
	checkDiscoveryWakeRepairsAnAcknowledgedPosition(t, false)
}

func TestDiscoveryWakeFindsTheAcknowledgedMoveBehindAForeignPublication(t *testing.T) {
	t.Parallel()
	checkDiscoveryWakeRepairsAnAcknowledgedPosition(t, true)
}

func checkDiscoveryWakeRepairsAnAcknowledgedPosition(t *testing.T, foreignTail bool) {
	t.Helper()
	rig := newIntakeRig(t)
	project, issue := discoveryWakeProject, discoveryWakeIssue
	daemon := registerSnapshotDaemon(t, rig, project)
	discover := func(in *Intake) { in.discoveryBus = rig.publisher }
	rig.startWith(discover)
	rig.publish(project, change(1, issue, moved("phase", "testing")))
	answerSnapshotRequest(t, rig, daemon, discoveryWakeSnapshot(1))
	rig.settled()
	rig.stop()

	rig.start()
	rig.publish(project, change(2, issue, moved("phase", "reviewing")))
	if foreignTail {
		rig.publishMessage(project, map[string]any{
			"project": "OTHER", "run": rigRun, "stateId": rigStateID, "firstSeq": 1, "seq": 1,
			"at": time.Now().UTC().Format(time.RFC3339Nano), "events": []map[string]any{change(1, "OTHER-1", moved("phase", "merging"))},
		})
	}
	position := rig.storedSeq()
	rig.settledThrough(position)
	requireLastSeq(t, rig.database, project, 1)
	rig.stop()

	checkIn := snapshotCheckIn()
	checkIn.StateSeq = 2
	if grant, err := CheckInDaemon(testwait.Context(t), rig.database.Pool, project, 0, checkIn); err != nil || grant != nil {
		t.Fatalf("check-in before catch-up = %+v, %v, want only the newer check-in position", grant, err)
	}
	rig.startHeld(func(in *Intake) {
		discover(in)
		in.takeOverHook = func(func()) {}
	})
	rig.wakeUp()
	rig.awaitWakes()
	rig.drained(project)
	if armed := rig.clock.Armed(); len(armed) != 1 {
		t.Fatalf("acknowledged same-run catch-up armed %d retries, want one after the throttle", len(armed))
	}
	if count, err := daemon.pending(); err != nil || count != 0 {
		t.Fatalf("requests inside the read throttle = %d, %v, want none", count, err)
	}
	rig.clock.advance(ReadRetryAfter + time.Second)
	issues := strings.Replace(planning(project), `"planning"`, `"reviewing"`, 1)
	answerSnapshotRequest(t, rig, daemon, daemonState(project, 2, issues))
	rig.drained(project)
	requireLastSeq(t, rig.database, project, 2)
	if got := history(t, rig.database, project, issue, FieldPhase); !slices.Equal(got, []string{`"testing"`, `"reviewing"`}) {
		t.Fatalf("phase history after catch-up = %v, want both moves in order", got)
	}
	reads := wholeReadsOf(t, rig.database, project)
	if len(reads) != 2 {
		t.Fatalf("whole reads = %v, want the initial read and the catch-up", reads)
	}
	requireWholeRead(t, reads[1], ReadReasonGap, true)
}

func TestDiscoveryWakeRecoversWhenTheCommittedPublicationIsMissing(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"refused", "expired", "refused final frame"} {
		t.Run(name, func(t *testing.T) {
			rig := newIntakeRig(t)
			project, issue := discoveryWakeProject, discoveryWakeIssue
			daemon := registerSnapshotDaemon(t, rig, project)
			discover := func(in *Intake) { in.discoveryBus = rig.publisher }
			rig.startWith(discover)
			rig.publish(project, change(1, issue, moved("phase", "testing")))
			answerSnapshotRequest(t, rig, daemon, discoveryWakeSnapshot(1))
			rig.settled()
			rig.stop()

			ctx := testwait.Context(t)
			js := rig.publisher.JS()
			missing := rig.storedSeq() + 1
			if name == "expired" {
				rig.start()
				rig.publish(project, change(2, issue, moved("phase", "reviewing")))
				rig.settledThrough(missing)
				rig.stop()
				if err := js.DeleteMsg(testnatsstream.NotificationsStream, missing, natsgo.Context(ctx)); err != nil {
					t.Fatal(err)
				}
			}
			checkIn := snapshotCheckIn()
			checkIn.StateSeq = 2
			rig.startHeld(func(in *Intake) {
				discover(in)
				in.takeOverHook = func(func()) {}
			})
			var releaseOther func()
			if name == "refused final frame" {
				releaseOther = rig.holdRunner("OTHER")
				defer releaseOther()
				rig.publish("OTHER", change(1, "OTHER-1", moved("phase", "testing")))
				rig.publishIn(project, rigRun, rigStateID, time.Now().UTC(), true, change(2, issue, moved("tree", issue)))
				prefix := rig.storedSeq()
				rig.until("the prefix to be acknowledged while the unrelated delivery still holds the floor", func() (any, bool) {
					info := rig.consumerInfo()
					return info, info.Delivered.Stream >= prefix && info.AckFloor.Stream < prefix && info.NumAckPending == 1 && rig.waitingOn("OTHER") == 1
				})
				missing = prefix + 1
				checkIn.StateSeq = 3
			}
			if _, err := js.GetMsg(testnatsstream.NotificationsStream, missing, natsgo.Context(ctx)); !errors.Is(err, natsgo.ErrMsgNotFound) {
				t.Fatalf("publication at stream position %d: %v, want message not found", missing, err)
			}
			requireLastSeq(t, rig.database, project, 1)
			for range 2 {
				if grant, err := CheckInDaemon(ctx, rig.database.Pool, project, 0, checkIn); err != nil || grant != nil {
					t.Fatalf("check-in at sequence %d = %+v, %v, want a renewal without a grant", checkIn.StateSeq, grant, err)
				}
				rig.wakeUp()
				rig.wakeLanded(project)
			}
			if count, err := daemon.pending(); err != nil || count != 0 {
				t.Fatalf("requests before the read interval = %d, %v, want none", count, err)
			}
			if armed := rig.clock.Armed(); len(armed) != 1 {
				t.Fatalf("two same-store, same-run check-ins at sequence %d left cursor at %d and armed %d recovery rechecks with no retained publication at stream position %d; intake log: %s",
					checkIn.StateSeq, stateValue(discoveryWakeCursor(t, rig).lastSeq), len(armed), missing, rig.logs.Lines("legion intake:"))
			}
			rig.clock.advance(ReadRetryAfter + time.Second)
			request := receiveSnapshotRequest(t, rig, daemon)
			grant, err := CheckInDaemon(ctx, rig.database.Pool, project, 0, checkIn)
			if err != nil || grant == nil || grant.RequestID != request.ID {
				t.Fatalf("recover the missing state with request %s: grant %+v, error %v", request.ID, grant, err)
			}
			confirmed := int(checkIn.StateSeq)
			if name != "expired" {
				confirmed++
				boot := booted(confirmed, stateSchema, 2)
				boot["settings"].(map[string]any)["project"] = project
				rig.publish(project, boot)
			}
			issues := strings.Replace(planning(project), `"planning"`, `"reviewing"`, 1)
			uploadSnapshot(t, rig, request, daemonState(project, confirmed, issues))
			if releaseOther != nil {
				releaseOther()
			}
			rig.settled()
			rig.drained(project)
			requireLastSeq(t, rig.database, project, int64(confirmed))
			if got := history(t, rig.database, project, issue, FieldPhase); !slices.Equal(got, []string{`"testing"`, `"reviewing"`}) {
				t.Fatalf("phase history after recovery = %v, want testing and reviewing once each", got)
			}
			reads := wholeReadsOf(t, rig.database, project)
			if len(reads) != 2 {
				t.Fatalf("whole reads = %v, want the initial read and the recovery", reads)
			}
			requireWholeRead(t, reads[1], ReadReasonGap, true)
		})
	}
}

func TestDiscoveryWakeLetsPendingSameRunDeliveryAdvanceTheCursor(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	project, issue := discoveryWakeProject, discoveryWakeIssue
	daemon := registerSnapshotDaemon(t, rig, project)
	rig.startWith(func(in *Intake) { in.discoveryBus = rig.publisher })
	rig.publish(project, change(1, issue, moved("phase", "testing")))
	answerSnapshotRequest(t, rig, daemon, discoveryWakeSnapshot(1))
	rig.settled()
	rig.clock.advance(ReadRetryAfter + time.Second)

	holding := make(chan struct{})
	wake := make(chan struct{})
	release := sync.OnceFunc(func() { close(wake) })
	defer release()
	rig.queue(project, func(ctx context.Context) {
		close(holding)
		<-wake
		rig.intake.startingPoint(ctx, project, true)
	})
	testwait.Receive(t, "the project runner to hold ordinary delivery", holding)
	rig.publish(project, change(2, issue, moved("phase", "reviewing")))
	position := rig.storedSeq()
	rig.until("the retained move to wait behind the check-in wake", func() (any, bool) {
		info := rig.consumerInfo()
		return info, info.Delivered.Stream >= position && info.AckFloor.Stream < position && rig.waitingOn(project) == 1
	})
	checkIn := snapshotCheckIn()
	checkIn.StateSeq = 2
	if grant, err := CheckInDaemon(testwait.Context(t), rig.database.Pool, project, 0, checkIn); err != nil || grant != nil {
		t.Fatalf("check-in with delivery pending = %+v, %v, want only the newer check-in position", grant, err)
	}
	release()
	rig.until("the pending move to advance through ordinary delivery", func() (any, bool) {
		count, err := daemon.pending()
		if err != nil || count != 0 {
			t.Fatalf("whole-read requests ahead of ordinary delivery = %d, %v, want none", count, err)
		}
		info := rig.consumerInfo()
		return info, info.AckFloor.Stream >= position
	})
	rig.settledThrough(position)
	rig.drained(project)
	requireLastSeq(t, rig.database, project, 2)
	if got := history(t, rig.database, project, issue, FieldPhase); !slices.Equal(got, []string{`"testing"`, `"reviewing"`}) {
		t.Fatalf("phase history after delivery = %v, want both moves in order", got)
	}
	if reads := wholeReadsOf(t, rig.database, project); len(reads) != 1 {
		t.Fatalf("whole reads = %v, want only the initial read", reads)
	}
}

func TestDiscoveryWakeLetsAnUnpublishedSameRunMoveArrive(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	project, issue := discoveryWakeProject, discoveryWakeIssue
	daemon := registerSnapshotDaemon(t, rig, project)
	rig.startWith(func(in *Intake) { in.discoveryBus = rig.publisher })
	rig.publish(project, change(1, issue, moved("phase", "testing")))
	answerSnapshotRequest(t, rig, daemon, discoveryWakeSnapshot(1))
	rig.settled()
	rig.clock.advance(ReadRetryAfter + time.Second)

	checkIn := snapshotCheckIn()
	checkIn.StateSeq = 2
	if grant, err := CheckInDaemon(testwait.Context(t), rig.database.Pool, project, 0, checkIn); err != nil || grant != nil {
		t.Fatalf("check-in with publication in flight = %+v, %v, want no grant", grant, err)
	}
	rig.wakeUp()
	rig.wakeLanded(project)
	rig.clock.advance(ReadRetryAfter / 2)
	barrier := make(chan struct{})
	rig.queue(project, func(context.Context) { close(barrier) })
	rig.until("the check-in work to finish without a snapshot request", func() (any, bool) {
		if count, err := daemon.pending(); err != nil || count != 0 {
			t.Fatalf("whole-read requests while the next publication is in flight = %d, %v, want none", count, err)
		}
		select {
		case <-barrier:
			return nil, true
		default:
			return nil, false
		}
	})
	rig.publish(project, change(2, issue, moved("phase", "reviewing")))
	rig.settled()
	requireLastSeq(t, rig.database, project, 2)
	rig.clock.advance(ReadRetryAfter)
	rig.drained(project)
	if reads := wholeReadsOf(t, rig.database, project); len(reads) != 1 {
		t.Fatalf("whole reads = %v, want only the initial read", reads)
	}
}

func TestDiscoveryWakeRetriesAfterTwoSaturatedAttempts(t *testing.T) {
	t.Parallel()
	rig := legacyAcknowledgedDiscoveryWake(t)
	sub := registerSnapshotDaemon(t, rig, discoveryWakeProject)
	rig.startWith(func(in *Intake) {
		in.discoveryBus = rig.publisher
		fillDiscoveryWakeSlots(t, in)
	})
	for want := 1; want <= 2; want++ {
		if want == 2 {
			rig.clock.advance(ReadRetryAfter + time.Second)
		}
		rig.drained(discoveryWakeProject)
		reads := wholeReadsOf(t, rig.database, discoveryWakeProject)
		if len(reads) != want || reads[want-1].ok || !strings.Contains(stateValue(reads[want-1].error), "all Legion state transfer slots are in use") {
			t.Fatalf("attempt %d recorded whole reads %v, want %d failed reads ending with slot saturation", want, reads, want)
		}
	}
	if armed := rig.clock.Armed(); len(armed) != 1 {
		t.Fatalf("after two saturated attempts, %d retry deadlines are armed, want one", len(armed))
	}
	for range 2 {
		rig.queue(discoveryWakeProject, func(ctx context.Context) {
			rig.intake.startingPoint(ctx, discoveryWakeProject, true)
		})
	}
	rig.drained(discoveryWakeProject)
	if armed := rig.clock.Armed(); len(armed) != 1 {
		t.Fatalf("after two wakes joined the owed read, %d retry deadlines are armed, want one", len(armed))
	}
	<-rig.intake.readSlots
	rig.clock.advance(ReadRetryAfter / 2)
	rig.drained(discoveryWakeProject)
	if n := len(wholeReadsOf(t, rig.database, discoveryWakeProject)); n != 2 {
		t.Fatalf("halfway to the retry, %d whole reads recorded, want two", n)
	}
	rig.clock.advance(ReadRetryAfter/2 + time.Second)
	answerSnapshotRequest(t, rig, sub, discoveryWakeSnapshot(1))
	rig.drained(discoveryWakeProject)
	reads := wholeReadsOf(t, rig.database, discoveryWakeProject)
	if len(reads) != 3 || !reads[2].ok || discoveryWakeCursor(t, rig).readOwed() {
		t.Fatalf("after one slot opened, whole reads = %v; want the third read to succeed and clear the obligation", reads)
	}
}

func TestDiscoveryWakeChecksThePhysicalEpochBeforeStartupWorkRuns(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	sequence := parkDiscoveryWakeHolder(t, rig, 51, "merging")
	rig.stop()

	ctx := testwait.Context(t)
	stream, err := rig.publisher.NotificationStreamInfo(ctx)
	if err != nil || !stream.FromLeader || stream.Epoch <= 0 || stream.LastSeq != sequence {
		t.Fatalf("read the physical stream epoch for the pending message at %d: %+v, %v", sequence, stream, err)
	}
	const restoredRun = "4b8e1d6a-2c7f-4a93-b5e0-9d3c6f1a8e24"
	body := strings.Replace(discoveryWakeSnapshot(50), rigRun, restoredRun, 1)
	state, err := DecodeSnapshot([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	setting := Settings{Project: discoveryWakeProject}
	now := rig.clock.peek().UTC()
	read := wholeFromState(setting, state, int64(len(body)), nil, now, now, 0)
	read.streamEpoch, read.replay = stream.Epoch, &replayResult{streamSeq: sequence}
	owed := owedRead{setting: setting, reason: ReadReasonStart, clears: discoveryWakeCursor(t, rig).readReasons}
	if recorded, _, err := recordWhole(ctx, rig.database.Pool, owed, read); err != nil || !recorded {
		t.Fatalf("install the restored snapshot with the old delivery still pending: recorded = %t, error = %v", recorded, err)
	}
	before := discoveryWakeCursor(t, rig)
	if before.replayPosition == nil || before.readOwed() || before.readHolder != nil {
		t.Fatalf("fixture cursor = %+v, want a committed snapshot checkpoint with the read and holder cleared", before)
	}

	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	rig.startHeld(func(in *Intake) {
		in.discoveryBus = rig.publisher
		in.takeOverHook = func(body func()) {
			<-resume
			body()
		}
	})
	rig.settledThrough(sequence)
	current := discoveryWakeCursor(t, rig)
	if stateValue(current.lastSeq) != 50 || stateValue(current.run) != restoredRun || !current.hasStreamMessage(stream.Epoch, int64(sequence)) {
		t.Fatalf("cursor after the redelivery = %+v; want restored run at sequence 50 and the saved stream checkpoint", current)
	}
	if got := history(t, rig.database, discoveryWakeProject, discoveryWakeIssue, FieldPhase); !slices.Equal(got, []string{`"testing"`}) {
		t.Fatalf("phase history = %v, want only the restored snapshot's testing phase", got)
	}
}

func TestDiscoveryWakeRetriesCheckInEnumeration(t *testing.T) {
	t.Parallel()
	rig := legacyAcknowledgedDiscoveryWake(t)
	sub := registerSnapshotDaemon(t, rig, discoveryWakeProject)
	fault := &discoveryWakeQueryFault{failed: make(chan error, 1)}
	pool := storetest.Traced(t, rig.database.Pool, fault, nil)
	rig.startWith(func(in *Intake) {
		in.discoveryBus, in.pool = rig.publisher, pool
		in.firstRetry, in.lastRetry = time.Millisecond, 10*time.Millisecond
	})
	if err := testwait.Receive(t, "the injected enumeration query failure", fault.failed); err == nil {
		t.Fatal("the canceled enumeration query succeeded")
	}
	answerSnapshotRequest(t, rig, sub, discoveryWakeSnapshot(1))
	rig.drained(discoveryWakeProject)
	if got := history(t, rig.database, discoveryWakeProject, discoveryWakeIssue, FieldPhase); !slices.Equal(got, []string{`"testing"`}) {
		t.Fatalf("phase history after the transient query failure = %v, want the retained testing move once", got)
	}
}

func discoveryWakeSnapshot(sequence int) string {
	issues := strings.Replace(planning(discoveryWakeProject), `"planning"`, `"testing"`, 1)
	return daemonState(discoveryWakeProject, sequence, issues)
}

func legacyAcknowledgedDiscoveryWake(t *testing.T) *intakeRig {
	t.Helper()
	rig := newIntakeRig(t)
	seedProject(t, rig.database, discoveryWakeProject)
	rig.start()
	rig.publish(discoveryWakeProject, change(1, discoveryWakeIssue, moved("phase", "testing")))
	rig.settledThrough(rig.storedSeq())
	rig.stop()
	return rig
}

func parkDiscoveryWakeHolder(t *testing.T, rig *intakeRig, seq int, phase string) uint64 {
	t.Helper()
	registerSnapshotDaemon(t, rig, discoveryWakeProject)
	rig.startWith(func(in *Intake) {
		in.discoveryBus = rig.publisher
		fillDiscoveryWakeSlots(t, in)
	})
	rig.publish(discoveryWakeProject, change(seq, discoveryWakeIssue, moved("phase", phase)))
	holder := rig.storedSeq()
	rig.settledHolding(1)
	if c := discoveryWakeCursor(t, rig); !c.readOwed() || stateValue(c.readHolder) != int64(holder) || c.readHolds != 1 {
		t.Fatalf("after the failed read, cursor = %+v; want a read owed with holder %d after one hand-back", c, holder)
	}
	return holder
}

func fillDiscoveryWakeSlots(t *testing.T, in *Intake) {
	t.Helper()
	if capacity := cap(in.readSlots); capacity != 8 {
		t.Fatalf("state transfer capacity = %d, want 8", capacity)
	}
	for range 8 {
		in.readSlots <- struct{}{}
	}
}

func discoveryWakeCursor(t *testing.T, rig *intakeRig) cursor {
	t.Helper()
	current, err := scanCursor(rig.database.Pool.QueryRow(testwait.Context(t), cursorQuery, discoveryWakeProject))
	if err != nil || !current.exists {
		t.Fatalf("read the cursor of %s: %+v, %v", discoveryWakeProject, current, err)
	}
	return current
}

type discoveryWakeQueryFault struct {
	once   sync.Once
	failed chan error
}

type discoveryWakeFaultKey struct{}

func (f *discoveryWakeQueryFault) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "select project from legion_daemon_check_ins") {
		f.once.Do(func() {
			failed, cancel := context.WithCancel(context.WithValue(ctx, discoveryWakeFaultKey{}, true))
			cancel()
			ctx = failed
		})
	}
	return ctx
}

func (f *discoveryWakeQueryFault) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(discoveryWakeFaultKey{}) != nil {
		f.failed <- data.Err
	}
}

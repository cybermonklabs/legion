//go:build testhooks

package legion

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestDiscoveryRebindsWhenTheReplacementReusesTheDeliverSubject(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	const project, issue = discoveryWakeProject, discoveryWakeIssue
	ctx := testwait.Context(t)
	ownerGate, handlerGate := make(chan struct{}), make(chan struct{})
	resumeOwner := sync.OnceFunc(func() { close(ownerGate) })
	resumeHandler := sync.OnceFunc(func() { close(handlerGate) })
	defer resumeOwner()
	defer resumeHandler()
	handlerExited := make(chan struct{})
	reboundAfterExit := make(chan bool, 1)
	binds := 0
	rig.startHeld(func(in *Intake) {
		in.discoveryBus = rig.publisher
		in.takeOverHook = func(body func()) {
			binds++
			switch binds {
			case 1:
				body()
				<-ownerGate
				return
			case 2:
				select {
				case <-handlerExited:
					reboundAfterExit <- true
				default:
					reboundAfterExit <- false
				}
			}
			body()
		}
	})
	rig.awaitTakeOver()
	rig.drained(settingsKey)
	rig.publish("GHOST", change(1, "GHOST-1", moved("phase", "planning")))
	rig.settledThrough(rig.storedSeq())
	before := rig.consumerInfo()
	js := rig.publisher.JS()
	streamA, err := rig.publisher.NotificationStreamInfo(ctx)
	if epoch := rig.intake.streamEpoch.Load(); err != nil || !streamA.FromLeader || epoch == 0 || epoch != streamA.Epoch {
		t.Fatalf("control: cached epoch = %d, leader's old stream = %+v, error = %v", epoch, streamA, err)
	}
	oldWork := make(chan context.Context, 1)
	handlerCancelled := make(chan struct{})
	rig.queue("old work", func(ctx context.Context) {
		defer close(handlerExited)
		oldWork <- ctx
		<-ctx.Done()
		close(handlerCancelled)
		<-handlerGate
	})
	old := testwait.Receive(t, "old subscription work to park", oldWork)
	hold, generation, fenced := duty.FenceIdentity(old)
	if !fenced || generation <= 0 {
		t.Fatalf("control: old handler hold = %q, generation = %d, fenced = %t", hold, generation, fenced)
	}

	info, err := js.StreamInfo(testnatsstream.NotificationsStream, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteStream(info.Config.Name, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&info.Config, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	seedProject(t, rig.database, project)
	rig.publish(project, change(1, issue, moved("phase", "testing")))
	retained := rig.storedSeq()
	config := consumerConfig()
	config.DeliverSubject = before.Config.DeliverSubject
	if _, err := js.AddConsumer(info.Config.Name, &config, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	streamB, err := rig.publisher.NotificationStreamInfo(ctx)
	if err != nil || !streamB.FromLeader || streamB.Epoch <= 0 || streamB.Epoch == streamA.Epoch || streamB.LastSeq != retained {
		t.Fatalf("control: leader's replacement stream = %+v, want a distinct epoch and retained sequence %d: %v", streamB, retained, err)
	}
	replacement := rig.consumerInfo()
	if !replacement.PushBound || replacement.Config.DeliverSubject != before.Config.DeliverSubject || replacement.NumPending != 0 || old.Err() != nil {
		t.Fatalf("control: replacement durable = %+v, old handling error = %v, want the old binding and no pending deliveries", replacement, old.Err())
	}
	requests := registerSnapshotDaemon(t, rig, project)

	owedWork := make(chan context.Context, 1)
	rig.queue(project, func(ctx context.Context) {
		owedWork <- ctx
		rig.intake.startingPoint(ctx, project, true)
	})
	owed := testwait.Receive(t, "the owed read to start on the old subscription", owedWork)
	if name, got, ok := duty.FenceIdentity(owed); !ok || name != hold || got != generation {
		t.Fatalf("control: owed read uses %q at generation %d, want %q at generation %d", name, got, hold, generation)
	}
	resumeOwner()
	wait, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	select {
	case <-handlerCancelled:
	case <-wait.Done():
		pending, pendingErr := requests.pending()
		t.Fatalf("leader confirmed stream %d replaced %d, but generation %d survived (context error %v), with %d snapshot requests queued (%v); intake log: %s",
			streamB.Epoch, streamA.Epoch, generation, old.Err(), pending, pendingErr, rig.logs.Lines("legion intake:"))
	}
	if consumer := rig.consumerInfo(); consumer.Config.DeliverSubject != before.Config.DeliverSubject {
		t.Fatalf("durable moved to %q before old work exited", consumer.Config.DeliverSubject)
	}
	if pending, err := requests.pending(); err != nil || pending != 0 {
		t.Fatalf("snapshot requests before old work exited = %d, %v, want zero", pending, err)
	}
	resumeHandler()
	if !testwait.Receive(t, "a new durable bind after old work exited", reboundAfterExit) {
		t.Fatal("the durable rebound before old work exited")
	}
	if rebound := rig.consumerInfo(); !rebound.PushBound || rebound.Config.DeliverSubject == before.Config.DeliverSubject {
		t.Fatalf("replacement durable = %+v, want a new bound deliver subject", rebound)
	}
	answerSnapshotRequest(t, rig, requests, discoveryWakeSnapshot(1))
	rig.awaitWholeReads(1)
	rig.drained(project)

	reads := wholeReadsOf(t, rig.database, project)
	position, _, owedRead, discovered := discoveryRestartPosition(t, rig, project)
	if len(reads) != 1 || !reads[0].ok || position == nil || position.Epoch != streamB.Epoch || !discovered || owedRead {
		t.Fatalf("after rebind, whole reads = %v, replay position = %+v, discovered = %t, read owed = %t", reads, position, discovered, owedRead)
	}
	if got := history(t, rig.database, project, issue, FieldPhase); len(got) != 1 || got[0] != `"testing"` {
		t.Fatalf("replacement phase history = %v, want testing once", got)
	}
}

func TestDiscoveryChecksThePhysicalStreamBeforeAcknowledgingAReplayCoveredSequence(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	const project, issue = discoveryWakeProject, discoveryWakeIssue
	const runB = "4b8e1d6a-2c7f-4a93-b5e0-9d3c6f1a8e24"
	ctx := testwait.Context(t)
	subject, err := projectStateSubject(project)
	if err != nil {
		t.Fatal(err)
	}
	requests := registerSnapshotDaemon(t, rig, project)
	ownerGate := make(chan struct{})
	resumeOwner := sync.OnceFunc(func() { close(ownerGate) })
	defer resumeOwner()
	rig.startHeld(func(in *Intake) {
		in.discoveryBus = rig.publisher
		first := true
		in.takeOverHook = func(body func()) {
			body()
			if first {
				first = false
				<-ownerGate
			}
		}
	})
	rig.awaitTakeOver()
	rig.drained(settingsKey)
	seedProject(t, rig.database, project)
	rig.publish(project, change(1, issue, moved("phase", "testing")))
	sequence := rig.storedSeq()
	answerSnapshotRequest(t, rig, requests, discoveryWakeSnapshot(1))
	waitForReplayAck(t, rig, sequence)
	rig.drained(project)

	streamA, err := rig.publisher.NotificationStreamInfo(ctx)
	if err != nil || !streamA.FromLeader || streamA.Epoch <= 0 || streamA.Epoch != rig.intake.streamEpoch.Load() {
		t.Fatalf("control: old stream = %+v, want the cached leader epoch: %v", streamA, err)
	}
	if last, err := rig.publisher.LastStoredSequence(ctx, subject); err != nil || last != sequence {
		t.Fatalf("control: last sequence for %s in the old stream = %d, want %d: %v", subject, last, sequence, err)
	}
	if current := discoveryWakeCursor(t, rig); !current.hasStreamMessage(streamA.Epoch, int64(sequence)) || current.readOwed() || current.readHolder != nil {
		t.Fatalf("control: old cursor = %+v, want the old checkpoint with no read owed", current)
	}

	js := rig.publisher.JS()
	consumer := rig.consumerInfo()
	config := consumerConfig()
	config.DeliverSubject = consumer.Config.DeliverSubject
	config.DeliverPolicy = natsgo.DeliverByStartSequencePolicy
	config.OptStartSeq = sequence
	conn := rig.publisher.ConnectedConn()
	wire, err := conn.SubscribeSync(config.DeliverSubject)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wire.Unsubscribe() })
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteConsumer(testnatsstream.NotificationsStream, config.Durable, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddConsumer(testnatsstream.NotificationsStream, &config, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	stored, err := js.GetMsg(testnatsstream.NotificationsStream, sequence, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	pushed, err := wire.NextMsg(10 * time.Second)
	if err != nil {
		t.Fatalf("receive a raw copy of the genuine redelivery: %v", err)
	}
	if err := wire.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	metadata, err := pushed.Metadata()
	if err != nil {
		t.Fatal(err)
	}
	if metadata.Sequence.Stream != sequence || pushed.Subject != stored.Subject || !metadata.Timestamp.Equal(stored.Time) || !bytes.Equal(pushed.Data, stored.Data) {
		t.Fatalf("raw duplicate at sequence %d: pushed subject %q and time %v, stored subject %q and time %v, equal payloads %t",
			metadata.Sequence.Stream, pushed.Subject, metadata.Timestamp, stored.Subject, stored.Time, bytes.Equal(pushed.Data, stored.Data))
	}
	waitForReplayAck(t, rig, sequence)
	rig.drained(project)
	if info := rig.consumerInfo(); !info.PushBound || info.Config.DeliverSubject != config.DeliverSubject ||
		info.Delivered.Consumer != 1 || info.AckFloor.Consumer != 1 || info.AckFloor.Stream != sequence {
		t.Fatalf("control: genuine redelivery = %+v, want one delivery acknowledged through %d on the original subject", info, sequence)
	}
	if pending, err := requests.pending(); err != nil || pending != 0 || len(wholeReadsOf(t, rig.database, project)) != 1 {
		t.Fatalf("control: genuine redelivery queued %d new snapshot requests, error = %v", pending, err)
	}
	rig.clock.advance(ReadRetryAfter + time.Second)

	info, err := js.StreamInfo(testnatsstream.NotificationsStream, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteStream(info.Config.Name, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&info.Config, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddConsumer(info.Config.Name, &config, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	if info := rig.consumerInfo(); !info.PushBound || info.Config.DeliverSubject != config.DeliverSubject {
		t.Fatalf("control: replacement consumer = %+v, want the old subscription", info)
	}
	rig.publishIn(project, runB, otherStateID, time.Now().UTC().Truncate(time.Microsecond), false,
		change(1, issue, moved("phase", "reviewing")))
	streamB, err := rig.publisher.NotificationStreamInfo(ctx)
	if err != nil || !streamB.FromLeader || streamB.Epoch <= 0 || streamB.Epoch == streamA.Epoch {
		t.Fatalf("control: replacement stream = %+v, want a distinct leader epoch: %v", streamB, err)
	}
	if last, err := rig.publisher.LastStoredSequence(ctx, subject); err != nil || last != sequence {
		t.Fatalf("control: last sequence for %s in the replacement stream = %d, want %d: %v", subject, last, sequence, err)
	}
	resumeOwner()
	testwait.Until(t, "a new bind before the replacement message is acknowledged", func() (string, bool) {
		info, err := rig.consumerInfoOn(rig.reading)
		if err != nil {
			return err.Error(), false
		}
		if info.Config.DeliverSubject == config.DeliverSubject && info.AckFloor.Consumer > 0 && info.AckFloor.Stream == sequence {
			pending, err := requests.pending()
			t.Fatalf("replacement epoch %d was acknowledged at stream sequence %d on epoch %d's subscription, with %d snapshot requests queued (%v)",
				streamB.Epoch, sequence, streamA.Epoch, pending, err)
		}
		return info.Config.DeliverSubject, info.PushBound && info.Config.DeliverSubject != config.DeliverSubject
	})
	snapshot := strings.NewReplacer(rigStateID, otherStateID, rigRun, runB, `"testing"`, `"reviewing"`).Replace(discoveryWakeSnapshot(1))
	answerSnapshotRequest(t, rig, requests, snapshot)
	rig.awaitWholeReads(2)
	waitForReplayAck(t, rig, sequence)
	rig.drained(project)
	if position, _, owed, _ := discoveryRestartPosition(t, rig, project); position == nil || position.Epoch != streamB.Epoch ||
		position.StoreID != otherStateID || owed {
		t.Fatalf("replacement checkpoint = %+v, read owed = %t, want the installed replacement snapshot", position, owed)
	}
	if got := history(t, rig.database, project, issue, FieldPhase); len(got) != 2 || got[0] != `"testing"` || got[1] != `"reviewing"` {
		t.Fatalf("phase history = %v, want testing followed by reviewing", got)
	}
}

func TestDiscoveryRebindsBeforeApplyingAContiguousEventFromTheReplacement(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	const project, issue = discoveryWakeProject, discoveryWakeIssue
	ctx := testwait.Context(t)
	requests := registerSnapshotDaemon(t, rig, project)
	ownerGate := make(chan struct{})
	resumeOwner := sync.OnceFunc(func() { close(ownerGate) })
	defer resumeOwner()
	rig.startHeld(func(in *Intake) {
		in.discoveryBus = rig.publisher
		first := true
		in.takeOverHook = func(body func()) {
			body()
			if first {
				first = false
				<-ownerGate
			}
		}
	})
	rig.awaitTakeOver()
	rig.drained(settingsKey)
	seedProject(t, rig.database, project)
	rig.publish(project, change(1, issue, moved("phase", "testing")))
	first := rig.storedSeq()
	answerSnapshotRequest(t, rig, requests, discoveryWakeSnapshot(1))
	waitForReplayAck(t, rig, first)
	rig.publish(project, change(2, issue, moved("phase", "implementing")))
	second := rig.storedSeq()
	waitForReplayAck(t, rig, second)
	rig.drained(project)

	streamA, err := rig.publisher.NotificationStreamInfo(ctx)
	if err != nil || !streamA.FromLeader || streamA.Epoch <= 0 || rig.intake.streamEpoch.Load() != streamA.Epoch {
		t.Fatalf("control: old stream = %+v, want the cached leader epoch: %v", streamA, err)
	}
	before, _, owed, _ := discoveryRestartPosition(t, rig, project)
	if before == nil || before.Epoch != streamA.Epoch || before.Sequence != second || before.StateSeq != 2 || owed {
		t.Fatalf("control: checkpoint = %+v, read owed = %t, want the ordinary event at daemon sequence 2 on the original stream", before, owed)
	}
	checkReadCount := func() {
		t.Helper()
		pending, err := requests.pending()
		if reads := wholeReadsOf(t, rig.database, project); err != nil || pending != 0 || len(reads) != 1 || !reads[0].ok {
			t.Fatalf("snapshot reads = %v, queued requests = %d, error = %v, want only the original snapshot", reads, pending, err)
		}
	}
	checkReadCount()

	consumer := rig.consumerInfo()
	js := rig.publisher.JS()
	info, err := js.StreamInfo(testnatsstream.NotificationsStream, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteStream(info.Config.Name, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&info.Config, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	for filler := 1; filler <= int(before.Sequence); filler++ {
		rig.publish("GHOST", change(filler, "GHOST-1", moved("phase", "planning")))
	}
	config := consumerConfig()
	config.DeliverSubject = consumer.Config.DeliverSubject
	if _, err := js.AddConsumer(info.Config.Name, &config, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	if bound := rig.consumerInfo(); !bound.PushBound || bound.Config.DeliverSubject != config.DeliverSubject {
		t.Fatalf("control: replacement durable = %+v, want the original delivery subject", bound)
	}
	streamB, err := rig.publisher.NotificationStreamInfo(ctx)
	if err != nil || !streamB.FromLeader || streamB.Epoch <= 0 || streamB.Epoch == streamA.Epoch {
		t.Fatalf("control: replacement stream = %+v, want a distinct leader epoch: %v", streamB, err)
	}
	rig.publish(project, change(3, issue, moved("phase", "reviewing")))
	third := rig.storedSeq()
	if third <= before.Sequence {
		t.Fatalf("control: replacement sequence %d does not exceed the original checkpoint %d", third, before.Sequence)
	}
	resumeOwner()
	waitForReplayAck(t, rig, third)
	checkReadCount()
	after, _, owed, _ := discoveryRestartPosition(t, rig, project)
	bound := rig.consumerInfo()
	if after == nil || after.Epoch != streamB.Epoch || after.Sequence != third || after.StateSeq != 3 || owed ||
		!bound.PushBound || bound.Config.DeliverSubject == config.DeliverSubject {
		t.Fatalf("replacement checkpoint = %+v, read owed = %t, bound subject = %q, want epoch %d at sequence %d on a fresh subject; old epoch %d, old subject %q",
			after, owed, bound.Config.DeliverSubject, streamB.Epoch, third, streamA.Epoch, config.DeliverSubject)
	}
	if got := history(t, rig.database, project, issue, FieldPhase); len(got) != 3 || got[0] != `"testing"` || got[1] != `"implementing"` || got[2] != `"reviewing"` {
		t.Fatalf("phase history = %v, want testing, implementing and reviewing exactly once", got)
	}
}

func TestDiscoveryAttributesTheFirstQueuedDeliveryToItsPhysicalStream(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	const project, issue = discoveryWakeProject, discoveryWakeIssue
	ctx := testwait.Context(t)
	rig.publish(project, change(1, issue, moved("phase", "testing")))
	baseline := rig.storedSeq()
	streamA, err := rig.publisher.NotificationStreamInfo(ctx)
	if err != nil || !streamA.FromLeader || streamA.Epoch <= 0 {
		t.Fatalf("control: leader's original stream = %+v, error = %v", streamA, err)
	}

	ownerGate, projectGate := make(chan struct{}), make(chan struct{})
	resumeOwner := sync.OnceFunc(func() { close(ownerGate) })
	resumeProject := sync.OnceFunc(func() { close(projectGate) })
	defer resumeOwner()
	defer resumeProject()
	rig.startHeld(func(in *Intake) {
		in.discoveryBus = rig.publisher
		first := true
		in.takeOverHook = func(body func()) {
			body()
			if first {
				first = false
				<-ownerGate
			}
		}
	})
	rig.awaitTakeOver()
	rig.drained(settingsKey)
	requests := registerSnapshotDaemon(t, rig, project)
	body := discoveryWakeSnapshot(1)
	state, err := DecodeSnapshot([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	setting := Settings{Project: project}
	now := rig.clock.peek().UTC()
	read := wholeFromState(setting, state, int64(len(body)), nil, now, now, 0)
	read.streamEpoch, read.replay = streamA.Epoch, &replayResult{streamSeq: baseline}
	read.daemonEpoch = new(int64(0))
	if recorded, _, err := recordWhole(ctx, rig.database.Pool, owedRead{setting: setting, reason: ReadReasonStart}, read); err != nil || !recorded {
		t.Fatalf("seed the original checkpoint: recorded = %t, error = %v", recorded, err)
	}
	rig.queue(project, func(context.Context) { <-projectGate })
	queued := func(want int) {
		t.Helper()
		testwait.Until(t, "the real pushed messages to wait on the project runner", func() (int, bool) {
			rig.intake.mu.Lock()
			defer rig.intake.mu.Unlock()
			waiting := rig.intake.waiting.projects[project]
			return waiting, waiting == want
		})
	}
	rig.publish(project, change(2, issue, moved("phase", "merging")))
	originalSequence := rig.storedSeq()
	queued(1)

	js := rig.publisher.JS()
	old := rig.consumerInfo()
	info, err := js.StreamInfo(testnatsstream.NotificationsStream, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteStream(info.Config.Name, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&info.Config, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	rig.publish("GHOST", change(1, "GHOST-1", moved("phase", "planning")))
	config := consumerConfig()
	config.DeliverSubject = old.Config.DeliverSubject
	if _, err := js.AddConsumer(info.Config.Name, &config, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	streamB, err := rig.publisher.NotificationStreamInfo(ctx)
	if err != nil || !streamB.FromLeader || streamB.Epoch <= 0 || streamB.Epoch == streamA.Epoch {
		t.Fatalf("control: leader's replacement stream = %+v, want an epoch other than %d: %v", streamB, streamA.Epoch, err)
	}
	rig.publish(project, change(2, issue, moved("phase", "reviewing")))
	sequence := rig.storedSeq()
	if sequence != originalSequence {
		t.Fatalf("control: replacement sequence = %d, buffered original sequence = %d", sequence, originalSequence)
	}
	queued(2)
	rig.intake.mu.Lock()
	probed := !rig.intake.discovery.checkedThrough.IsZero()
	rig.intake.mu.Unlock()
	if probed {
		t.Fatal("control: a delivery epoch query ran before the project gate opened")
	}
	resumeOwner()
	resumeProject()
	waitForReplayAck(t, rig, sequence)
	rig.drained(project)

	position, _, owed, _ := discoveryRestartPosition(t, rig, project)
	if position == nil || position.Epoch != streamB.Epoch || position.Sequence != sequence || owed {
		t.Fatalf("replacement checkpoint = %+v, read owed = %t, want epoch %d at sequence %d", position, owed, streamB.Epoch, sequence)
	}
	if pending, err := requests.pending(); err != nil || pending != 0 {
		t.Fatalf("snapshot requests = %d, error = %v, want none", pending, err)
	}
	if got := history(t, rig.database, project, issue, FieldPhase); len(got) != 2 || got[0] != `"testing"` || got[1] != `"reviewing"` {
		t.Fatalf("retained phase history = %v, want the baseline testing phase and the replacement's reviewing phase", got)
	}
}

func waitForReplayAck(t *testing.T, rig *intakeRig, sequence uint64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		info, err := rig.consumerInfoOn(ctx)
		if err == nil && info.AckFloor.Stream >= sequence && info.NumAckPending == 0 && info.NumPending == 0 {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("no acknowledgement through stream sequence %d within %s, consumer = %+v, error = %v, intake log = %s",
				sequence, 10*time.Second, info, err, rig.logs.Lines("legion intake:"))
		case <-poll.C:
		}
	}
}

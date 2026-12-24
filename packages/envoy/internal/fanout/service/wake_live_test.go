//go:build natslive

package service_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	wakeTopic    = "notifications.team.alpha"
	otherProject = "OPS"
)

// TestACopyToASessionAbsent60SecondsWakesItOnce stores a topic for a session that has had no
// presence, so for more than 60 seconds, and a second topic after it: each copy wakes the session
// once on the lane of the project its context's scope names, a followed_topic report of
// envoy-fanout naming the session and the topic, and no wake is stored again once the checkpoint
// passes both.
func TestACopyToASessionAbsent60SecondsWakesItOnce(t *testing.T) {
	w := startWakeWorld(t, nil)
	r := w.start(t, 0, w.options("replica-a"))
	w.awaitOwned(t, r, "the replica to run partition 0")
	sid := "ses_absent"
	w.registerContext(t, sid, []string{project}, wakeTopic)
	first := w.store(t, wakeTopic)
	second := w.store(t, wakeTopic)
	lane := publicLane(t, project)
	w.awaitWakes(t, "a wake for each copy", lane, 2)
	w.awaitCheckpoint(t, 0, second)
	reports := w.wakeReports(t, lane)
	if len(reports) != 2 {
		t.Fatalf("%s holds %d wakes once the checkpoint passed %d and %d, want 2: %+v", lane, len(reports), first, second, reports)
	}
	for _, report := range reports {
		if report.Kind != listenerwire.WakeKindFollowedTopic || report.Session != sid || report.Topic != wakeTopic || report.Service != listenerwire.FanoutReadinessService || report.At == 0 {
			t.Errorf("the wake %+v, want a followed_topic report of %s naming %s and %s", report, listenerwire.FanoutReadinessService, sid, wakeTopic)
		}
	}
}

// TestACopyToASessionPresentWithin60SecondsWakesNothing stores a topic for a session whose
// presence the owner has read, as the checkpoint committing the presence reader's position past it
// shows: the copy is stored and no lane holds a wake once the checkpoint passes the source.
func TestACopyToASessionPresentWithin60SecondsWakesNothing(t *testing.T) {
	w := startWakeWorld(t, nil)
	r := w.start(t, 0, w.options("replica-a"))
	w.awaitOwned(t, r, "the replica to run partition 0")
	sid := "ses_present"
	head := w.registerContext(t, sid, []string{project}, wakeTopic)
	presence := fanouttest.PutPresence(t, w.ops, sid, "instance-1")
	testwait.Until(t, "the owner's checkpoint to commit the presence reader past the session's presence", func() (*uint64, bool) {
		read := w.checkpointOf(t, 0).PresenceSeq
		return read, read != nil && *read >= presence
	})
	src := w.store(t, wakeTopic)
	w.awaitCopy(t, sid, head.Ctx, src)
	w.awaitCheckpoint(t, 0, src)
	if wakes := w.everyWake(t); len(wakes) != 0 {
		t.Fatalf("a copy to a present session stored the wakes %v, want none", wakes)
	}
}

// TestAPrivateProjectWakesOnlyOnItsPrivateLaneWithItsSubject stores direct mail of a private
// project for an absent session: its one wake is an agent_message report naming the session and
// the mail's subject on private.<project>.notifications.legion.<token>.wake, and no other subject
// holds a wake.
func TestAPrivateProjectWakesOnlyOnItsPrivateLaneWithItsSubject(t *testing.T) {
	w := startWakeWorld(t, []string{project})
	r := w.start(t, 0, w.options("replica-a"))
	w.awaitOwned(t, r, "the replica to run partition 0")
	sid := "ses_private"
	w.registerContext(t, sid, []string{project})
	subject := contracts.AgentSubject(project, sid)
	src := w.store(t, subject)
	lane := privateLane(t, project)
	w.awaitWakes(t, "the private project's wake", lane, 1)
	w.awaitCheckpoint(t, 0, src)
	report := w.wakeReports(t, lane)[0]
	if report.Kind != listenerwire.WakeKindAgentMessage || report.Session != sid || report.Topic != subject {
		t.Errorf("the private wake %+v, want an agent_message report naming %s and %s", report, sid, subject)
	}
	if wakes := w.everyWake(t); !slices.Equal(wakes, []string{lane}) {
		t.Errorf("the wakes stored are on %v, want one on %s alone", wakes, lane)
	}
}

// TestAProjectlessDirectCopyWakesEachPermittedProjectsLaneWithNoSubject stores direct mail of no
// project for an absent session whose context's scope names two projects: one agent_message
// report naming the session and no subject on each project's own lane, and none elsewhere.
func TestAProjectlessDirectCopyWakesEachPermittedProjectsLaneWithNoSubject(t *testing.T) {
	w := startWakeWorld(t, nil)
	opts := w.options("replica-a")
	opts.Settings.Projects = []string{project, otherProject}
	r := w.start(t, 0, opts)
	w.awaitOwned(t, r, "the replica to run partition 0")
	sid := "ses_projectless"
	w.registerContext(t, sid, []string{project, otherProject})
	src := w.store(t, contracts.AgentSubject(contracts.NoProject, sid))
	lanes := []string{publicLane(t, project), publicLane(t, otherProject)}
	for _, lane := range lanes {
		w.awaitWakes(t, "the project-less copy's wake", lane, 1)
	}
	w.awaitCheckpoint(t, 0, src)
	for _, lane := range lanes {
		if report := w.wakeReports(t, lane)[0]; report.Kind != listenerwire.WakeKindAgentMessage || report.Session != sid || report.Topic != "" {
			t.Errorf("the wake on %s is %+v, want an agent_message report naming %s and no subject", lane, report, sid)
		}
	}
	if wakes := w.everyWake(t); !slices.Equal(wakes, lanes) {
		t.Errorf("the wakes stored are on %v, want one on each of %v", wakes, lanes)
	}
}

// TestInfraAndCybermonklabsLegionConvertThroughTheSharedFunction holds the wake lane to the shared
// generated conversion, listenerwire.ProjectWakeSubject: INFRA's is notifications.legion.infra.wake
// and cybermonklabs/legion's notifications.legion.cybermonklabslegion.wake; and direct mail of
// INFRA for an absent session wakes it on notifications.legion.infra.wake.
func TestInfraAndCybermonklabsLegionConvertThroughTheSharedFunction(t *testing.T) {
	for project, want := range map[string]string{project: "notifications.legion.infra.wake", "cybermonklabs/legion": "notifications.legion.cybermonklabslegion.wake"} {
		if got := publicLane(t, project); got != want {
			t.Fatalf("listenerwire.ProjectWakeSubject(%q, false) = %s, want %s", project, got, want)
		}
	}
	w := startWakeWorld(t, nil)
	r := w.start(t, 0, w.options("replica-a"))
	w.awaitOwned(t, r, "the replica to run partition 0")
	sid := "ses_converted"
	w.registerContext(t, sid, []string{project})
	src := w.store(t, contracts.AgentSubject(project, sid))
	w.awaitWakes(t, "INFRA's wake", "notifications.legion.infra.wake", 1)
	w.awaitCheckpoint(t, 0, src)
}

// TestNoWakeUsesTheSharedLane wakes an absent session for a topic, direct mail of a project and
// direct mail of no project: once the checkpoint passes all three, the shared lane,
// notifications.legion.wake, holds nothing.
func TestNoWakeUsesTheSharedLane(t *testing.T) {
	w := startWakeWorld(t, nil)
	r := w.start(t, 0, w.options("replica-a"))
	w.awaitOwned(t, r, "the replica to run partition 0")
	sid := "ses_shared"
	w.registerContext(t, sid, []string{project}, wakeTopic)
	w.store(t, wakeTopic)
	w.store(t, contracts.AgentSubject(project, sid))
	last := w.store(t, contracts.AgentSubject(contracts.NoProject, sid))
	w.awaitWakes(t, "the three copies' wakes", publicLane(t, project), 3)
	w.awaitCheckpoint(t, 0, last)
	if shared := w.messagesOn(t, bus.Stream, bus.LegionWakeTopic); len(shared) != 0 {
		t.Fatalf("the shared lane %s holds %d messages, want none", bus.LegionWakeTopic, len(shared))
	}
}

// TestAPrivateWakeWithNoCaptureIsRefusedAndCounted removes the private wake capture,
// private.*.notifications.legion.*.wake, from ENVOY_NOTIFICATIONS and stores direct mail of a
// private project for an absent session: its copy is stored and the checkpoint passes the source,
// so the refused wake holds no copy; envoy_fanout_wakes_refused_total counts the refusal and
// counts again as the owner sends the wake again on its own; and once the capture is back, the
// wake is stored once, on its private lane, and the session's wake key is gone.
func TestAPrivateWakeWithNoCaptureIsRefusedAndCounted(t *testing.T) {
	w := startWakeWorld(t, []string{project})
	capture := "private.*.notifications.legion.*.wake"
	w.setNotificationsSubjects(t, slices.DeleteFunc(w.notificationsSubjects(t), func(s string) bool { return s == capture }))
	r := w.start(t, 0, w.options("replica-a"))
	w.awaitOwned(t, r, "the replica to run partition 0")
	sid := "ses_refused"
	head := w.registerContext(t, sid, []string{project})
	src := w.store(t, contracts.AgentSubject(project, sid))
	w.awaitCopy(t, sid, head.Ctx, src)
	w.awaitCheckpoint(t, 0, src)
	testwait.Until(t, "the refused wake to be counted twice, at its send and again on its own", func() (int, bool) {
		n := r.wakesRefused(t)
		return n, n >= 2
	})
	if key := w.wakeKey(t, sid); key == nil || len(key.Wakes) != 1 || key.Wakes[0].Project != project || key.Wakes[0].SourceSeq != src {
		t.Fatalf("the wake key of %s is %+v, want one owed wake of %s for the source %d", sid, key, project, src)
	}
	w.setNotificationsSubjects(t, append(w.notificationsSubjects(t), capture))
	lane := privateLane(t, project)
	w.awaitWakes(t, "the refused wake once its capture is back", lane, 1)
	testwait.Until(t, "the session's wake key to be gone once its wake is stored", func() (*listenerwire.FanoutWake, bool) {
		key := w.wakeKey(t, sid)
		return key, key == nil
	})
	if reports := w.wakeReports(t, lane); len(reports) != 1 {
		t.Fatalf("%s holds %d wakes, want 1", lane, len(reports))
	}
}

func startWakeWorld(t *testing.T, private []string) *world {
	t.Helper()
	return startWakeWorldOf(t, 1, fanouttest.Options{}, private)
}

func startWakeWorldOf(t *testing.T, partitions uint32, options fanouttest.Options, private []string) *world {
	t.Helper()
	w := startWorld(t, partitions, options)
	bucket := "KV_" + bus.PrivateProjectsBucket
	js, err := w.ops.Conn(bucket).JetStream()
	if err != nil {
		t.Fatalf("open the operator's JetStream of %s: %v", bucket, err)
	}
	if err := bustest.ProvisionPrivateProjects(js, 3); err != nil {
		t.Fatalf("make %s: %v", bus.PrivateProjectsBucket, err)
	}
	if len(private) > 0 {
		kv, err := js.KeyValue(bus.PrivateProjectsBucket)
		if err != nil {
			t.Fatalf("open %s: %v", bus.PrivateProjectsBucket, err)
		}
		for _, p := range private {
			if _, err := kv.Put(p, []byte("private")); err != nil {
				t.Fatalf("put %s in %s: %v", p, bus.PrivateProjectsBucket, err)
			}
		}
	}
	return w
}

func (w *world) registerContext(t *testing.T, sid string, projects []string, topics ...string) *fanouttest.HeadContext {
	t.Helper()
	head := w.heads.Context(sid, native.ProjectScopePerson, false, projects...)
	head.Register(topics...)
	return head
}

func (w *world) store(t *testing.T, subject string) uint64 {
	t.Helper()
	js, err := w.rig.Connect(t, 2, w.rig.Writer).JetStream()
	if err != nil {
		t.Fatalf("open the writer's JetStream: %v", err)
	}
	ack, err := js.Publish(subject, []byte(`{"test":"wake"}`))
	if err != nil || ack.Stream != bus.Stream {
		t.Fatalf("store a source on %s: %+v, %v", subject, ack, err)
	}
	return ack.Sequence
}

func (w *world) messagesOn(t *testing.T, stream, subject string) []bus.SubjectMessage {
	t.Helper()
	var out []bus.SubjectMessage
	for next := uint64(0); ; {
		msg, err := w.ops.Leader(stream).NextBySubject(testnats.Context(t), stream, subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return out
		}
		if err != nil {
			t.Fatalf("read %s on %s at the leader: %v", stream, subject, err)
		}
		out = append(out, msg)
		next = msg.Sequence + 1
	}
}

func (w *world) wakeReports(t *testing.T, lane string) []listenerwire.WakeReport {
	t.Helper()
	var out []listenerwire.WakeReport
	for _, msg := range w.messagesOn(t, bus.Stream, lane) {
		var item listenerwire.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			t.Fatalf("the wake at %d on %s is no envelope: %v", msg.Sequence, lane, err)
		}
		var report listenerwire.WakeReport
		if err := json.Unmarshal([]byte(item.Payload), &report); err != nil {
			t.Fatalf("the wake at %d on %s carries no wake report: %v", msg.Sequence, lane, err)
		}
		out = append(out, report)
	}
	return out
}

func (w *world) awaitWakes(t *testing.T, what, lane string, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s: %d wakes on %s", what, n, lane), func() (int, bool) {
		got := len(w.messagesOn(t, bus.Stream, lane))
		return got, got >= n
	})
}

func (w *world) everyWake(t *testing.T) []string {
	t.Helper()
	var lanes []string
	for _, filter := range []string{"notifications.legion.*.wake", "private.*.notifications.legion.*.wake", bus.LegionWakeTopic} {
		for _, msg := range w.messagesOn(t, bus.Stream, filter) {
			lanes = append(lanes, msg.Subject)
		}
	}
	slices.Sort(lanes)
	return lanes
}

func (w *world) awaitCopy(t *testing.T, sid, ctx string, src uint64) {
	t.Helper()
	mailbox, err := native.SessionMailboxSubject(sid, ctx)
	if err != nil {
		t.Fatalf("the mailbox of %s/%s: %v", sid, ctx, err)
	}
	testwait.Until(t, fmt.Sprintf("the copy of %d in %s", src, mailbox), func() ([]string, bool) {
		var seqs []string
		for _, msg := range w.messagesOn(t, native.MailboxStream, mailbox) {
			seqs = append(seqs, natsgo.Header(msg.Header).Get(native.HeaderSourceSeq))
		}
		return seqs, slices.Contains(seqs, strconv.FormatUint(src, 10))
	})
}

func (w *world) awaitCheckpoint(t *testing.T, partition uint32, seq uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("partition %d's checkpoint to pass %d", partition, seq), func() (uint64, bool) {
		got := w.checkpointOf(t, partition).SourceSeq
		return got, got >= seq
	})
}

func (w *world) checkpointOf(t *testing.T, partition uint32) listenerwire.FanoutCheckpoint {
	t.Helper()
	stream, key := "KV_"+topology.FanoutStateBucket, "$KV."+topology.FanoutStateBucket+"."+listenerwire.CheckpointKey(partition)
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, key)
	if errors.Is(err, bus.ErrNoMessage) {
		return listenerwire.FanoutCheckpoint{}
	}
	if err != nil {
		t.Fatalf("read partition %d's checkpoint at the leader: %v", partition, err)
	}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data)
	if err != nil {
		t.Fatalf("decode partition %d's checkpoint: %v", partition, err)
	}
	return checkpoint
}

func (w *world) wakeKey(t *testing.T, sid string) *listenerwire.FanoutWake {
	t.Helper()
	stream := "KV_" + topology.FanoutStateBucket
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+topology.FanoutStateBucket+"."+store.WakeKey(native.FanoutPartition(sid, w.partitions), sid))
	if errors.Is(err, bus.ErrNoMessage) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the wake key of %s at the leader: %v", sid, err)
	}
	if len(msg.Data) == 0 {
		return nil
	}
	key, err := listenerwire.DecodeFanout[listenerwire.FanoutWake](msg.Data)
	if err != nil {
		t.Fatalf("decode the wake key of %s: %v", sid, err)
	}
	return &key
}

func (w *world) updateNotifications(t *testing.T, what string, update func(*jetstream.StreamConfig)) {
	t.Helper()
	js := w.ops.JetStream(bus.Stream)
	stream, err := js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	cfg := stream.CachedInfo().Config
	update(&cfg)
	if _, err := js.UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatalf("set %s of %s: %v", what, bus.Stream, err)
	}
}

func (w *world) setNotificationsSubjects(t *testing.T, subjects []string) {
	t.Helper()
	w.updateNotifications(t, "the subjects", func(cfg *jetstream.StreamConfig) { cfg.Subjects = subjects })
}

func (w *world) setNotificationsMaxBytes(t *testing.T, maxBytes int64) {
	t.Helper()
	w.updateNotifications(t, "the byte limit", func(cfg *jetstream.StreamConfig) { cfg.MaxBytes = maxBytes })
}

func (w *world) notificationsInfo(t *testing.T) *jetstream.StreamInfo {
	t.Helper()
	stream, err := w.ops.JetStream(bus.Stream).Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	info, err := stream.Info(testnats.Context(t))
	if err != nil {
		t.Fatalf("read the state of %s: %v", bus.Stream, err)
	}
	return info
}

func (w *world) notificationsSubjects(t *testing.T) []string {
	t.Helper()
	return slices.Clone(w.notificationsInfo(t).Config.Subjects)
}

func (w *world) notificationsBytes(t *testing.T) uint64 {
	t.Helper()
	return w.notificationsInfo(t).State.Bytes
}

func (w *world) sessionIn(t *testing.T, prefix string, partition uint32) string {
	t.Helper()
	for n := range 10000 {
		if sid := prefix + "_" + strconv.Itoa(n); native.FanoutPartition(sid, w.partitions) == partition {
			return sid
		}
	}
	t.Fatalf("no session id of prefix %s falls in partition %d of %d", prefix, partition, w.partitions)
	return ""
}

var wakesRefusedLine = regexp.MustCompile(`(?m)^` + service.WakesRefusedSeries + ` (\d+)$`)

func (r *replica) wakesRefused(t *testing.T) int {
	t.Helper()
	match := wakesRefusedLine.FindStringSubmatch(r.metrics(t))
	if match == nil {
		t.Fatalf("/metrics of %s has no series %s", r.holder, service.WakesRefusedSeries)
	}
	n, err := strconv.Atoi(match[1])
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func publicLane(t *testing.T, project string) string {
	t.Helper()
	lane, err := listenerwire.ProjectWakeSubject(project, false)
	if err != nil {
		t.Fatalf("the public wake lane of %s: %v", project, err)
	}
	return lane
}

func privateLane(t *testing.T, project string) string {
	t.Helper()
	lane, err := listenerwire.ProjectWakeSubject(project, true)
	if err != nil {
		t.Fatalf("the private wake lane of %s: %v", project, err)
	}
	return lane
}

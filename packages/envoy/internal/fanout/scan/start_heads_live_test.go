//go:build natslive

package scan_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// After a restart whose checkpoint is below ENVOY_NOTIFICATIONS' first sequence, the owner reads
// every head key of its partition and sets each context's state at the first retained source: a
// head that has not changed within the stream's age is in force there, and a head whose change's
// record the stream retains is unknown until that record. Replica A owns partition 1 while its
// session has no context, and crashes. Then contexts 1 and 2 register following alpha, an alpha
// source is stored, and age takes every record before it. Then a bravo source, context 2's follow
// of bravo, a second bravo source and a second alpha source are stored. Replica B copies each
// alpha source to context 1, whose registration left the stream, and to context 2 only the sources
// after its follow's record, not the first alpha source.
func TestARestartBelowTheFirstSequenceSetsEachContextAtTheFirstRetainedSource(t *testing.T) {
	t.Parallel()
	const partition = 1
	const alpha, bravo = "notifications.team.alpha", "notifications.team.bravo"
	w := startWorld(t, 2, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_retained", partition)
	a := w.startArm(t, 0, w.config("replica-a"))
	w.awaitOwned(t, a.Arm, "replica A to own both partitions")
	s0 := w.directMail(t, sid)
	w.awaitCheckpoint(t, partition, s0)
	a.crash(t)

	w.register(t, sid, ctxN(1), alpha)
	second := w.heads.Context(sid, native.ProjectScopePerson, false, contextProjects(t, ctxN(2))...)
	second.Register(alpha)
	fanouttest.AwaitAgeGap(t, w.ops)
	t1 := w.topic(t, alpha)
	fanouttest.AgeOutControl(t, w.ops, t1)
	fanouttest.AgeOut(t, w.ops, t1)
	u1 := w.topic(t, bravo)
	if follow := second.Follow(bravo); follow <= u1 {
		t.Fatalf("context 2's follow landed at %d, at or below the bravo source at %d", follow, u1)
	}
	u2 := w.topic(t, bravo)
	t2 := w.topic(t, alpha)

	w.startArm(t, 1, w.config("replica-b"))
	w.awaitCopies(t, "context 1, registered before the first retained source", sid, ctxN(1), t1, t2)
	w.awaitCopies(t, "context 2, unknown until its follow's record", sid, ctxN(2), u2, t2)
}

// After a restart below the first sequence the owner copies nothing until each head value it read
// has landed in ENVOY_NOTIFICATIONS, and its start wait counts from the stored start_wait_since
// across a takeover. Context 3 registers following gamma and unfollows it; with the bucket's source
// paused it follows gamma again, a value the stream does not hold; then a gamma source v1 is stored,
// and age takes every record before it. Replica B stores its start wait and copies nothing;
// replica C, which takes the partition over, keeps B's start and serves the wait from it.
// Once the source resumes, the follow's record lands after v1: v1 is copied nowhere, and the gamma
// source after the follow is copied, with the start wait at 0 and no longer stored.
func TestAStartBelowTheFirstSequenceCopiesNothingUntilItsHeadValuesLand(t *testing.T) {
	t.Parallel()
	const partition = 1
	const gamma = "notifications.team.gamma"
	w := startWorld(t, 2, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_unlanded", partition)
	a := w.startArm(t, 0, w.config("replica-a"))
	w.awaitOwned(t, a.Arm, "replica A to own both partitions")
	s0 := w.directMail(t, sid)
	w.awaitCheckpoint(t, partition, s0)
	a.crash(t)

	third := w.heads.Context(sid, native.ProjectScopePerson, false, contextProjects(t, ctxN(3))...)
	third.Register(gamma)
	third.Unfollow(gamma)
	w.pauseHeadsSource(t, 1, true)
	revision := w.writeUnlanded(t, third, followOf(t, third.Head(), gamma))
	fanouttest.AwaitAgeGap(t, w.ops)
	v1 := w.topic(t, gamma)
	fanouttest.AgeOutControl(t, w.ops, v1)
	fanouttest.AgeOut(t, w.ops, v1)

	bWait := metrics.New()
	b := w.startArm(t, 1, w.withLandingWait(w.config("replica-b"), bWait))
	since := w.awaitStartWait(t, partition, "replica B to store its start wait")
	testwait.Until(t, "replica B's start wait to pass 2 s", func() (float64, bool) {
		wait := startWait(t, bWait)
		return wait, wait > 2
	})
	w.requireCopies(t, "while B waits for the follow to land", sid, ctxN(3))
	b.crash(t)
	waited := time.Since(since)

	cWait := metrics.New()
	w.startArm(t, 0, w.withLandingWait(w.config("replica-c"), cWait))
	first := testwait.Until(t, "replica C's start wait", func() (float64, bool) {
		wait := startWait(t, cWait)
		return wait, wait > 0
	})
	if first < waited.Seconds()-1 {
		t.Fatalf("replica C's start wait first reads %g s; want it to count from B's start %s, %g s or more", first, since.Format(time.RFC3339Nano), waited.Seconds()-1)
	}
	if kept := w.startWaitSince(t, partition); !kept.Equal(since) {
		t.Fatalf("replica C's checkpoint holds the start wait %s; want B's %s kept", kept.Format(time.RFC3339Nano), since.Format(time.RFC3339Nano))
	}
	w.requireCopies(t, "while C waits for the follow to land", sid, ctxN(3))

	w.pauseHeadsSource(t, 1, false)
	if follow := w.awaitSourced(t, sid, ctxN(3), revision); follow <= v1 {
		t.Fatalf("context 3's follow landed at %d, at or below v1 at %d", follow, v1)
	}
	v2 := w.topic(t, gamma)
	w.awaitCopies(t, "the gamma source after the follow's record", sid, ctxN(3), v2)
	testwait.Until(t, "replica C's start wait to end", func() (float64, bool) {
		wait := startWait(t, cWait)
		return wait, wait == 0
	})
	w.awaitCheckpoint(t, partition, v2)
	if kept := w.startWaitSince(t, partition); !kept.IsZero() {
		t.Fatalf("partition %d's checkpoint holds the start wait %s after it ended; want none", partition, kept.Format(time.RFC3339Nano))
	}
}

// After a restore of envoy_context_records the owner reads every head key of its partition before
// it copies a source. Replica A owns partition 1 and copies d0 to context 1. The bucket is restored
// under epoch 2, whose source is paused, and context 1's head is written again, a value above the
// restore's restored_through that the stream does not hold. Replica B, whose stored state names only
// epoch 1, stores its start wait and copies nothing, a direct message d1 included, until the source
// resumes; then it copies d1.
func TestABucketRestoreReadsEveryHeadKeyBeforeACopy(t *testing.T) {
	t.Parallel()
	const partition = 1
	const alpha = "notifications.team.alpha"
	w := startWorld(t, 2, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_bucket", partition)
	first := w.heads.Context(sid, native.ProjectScopePerson, false, contextProjects(t, ctxN(1))...)
	first.Register(alpha)
	a := w.startArm(t, 0, w.config("replica-a"))
	w.awaitOwned(t, a.Arm, "replica A to own both partitions")
	w.awaitMarker(t, sid, ctxN(1))
	d0 := w.directMail(t, sid)
	w.awaitCopies(t, "before the bucket's restore", sid, ctxN(1), d0)
	w.awaitCheckpoint(t, partition, d0)
	a.crash(t)

	w.recordBucketRestore(t, w.bucketLastSequence(t), 2)
	w.heads.AttachNextEpochAfterBucket()
	w.pauseHeadsSource(t, 2, true)
	w.writeUnlanded(t, first, followOf(t, first.Head(), alpha))
	d1 := w.directMail(t, sid)

	w.startArm(t, 1, w.config("replica-b"))
	w.awaitStartWait(t, partition, "replica B to store its start wait")
	w.requireCopies(t, "while B waits for the head written after the restore", sid, ctxN(1), d0)
	w.pauseHeadsSource(t, 2, false)
	w.awaitCopies(t, "once the head written after the restore landed", sid, ctxN(1), d0, d1)
}

// After a writer hold that comes with a restore of envoy_context_records alone, a live owner reads
// every head key of its partition before its next copy and copies nothing until each value it read
// has landed. Replica A, whose connection reconnects as a deployed replica's does, owns partition 1
// and copies d0 to context 1. The bucket is restored under epoch 2, whose source is paused, and
// context 1's head is written again, a value above the restore's restored_through that the stream
// does not hold; then A's connection is cut and let back, as a writer hold leaves it. A serves its
// wait on envoy_fanout_landing_wait_seconds{wait="start"} and copies nothing, a direct message d1
// included, until the source resumes; then it copies d1 and its wait reads 0.
func TestABucketRestoreUnderAWriterHoldStopsALiveOwnersCopiesUntilItsHeadsLand(t *testing.T) {
	t.Parallel()
	const partition = 1
	const alpha = "notifications.team.alpha"
	w := startWorld(t, 2, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_live_bucket", partition)
	first := w.heads.Context(sid, native.ProjectScopePerson, false, contextProjects(t, ctxN(1))...)
	first.Register(alpha)
	aWait := metrics.New()
	a := w.startArm(t, 0, w.withLandingWait(w.config("replica-a"), aWait),
		func(o *natsgo.Options) error { o.AllowReconnect = true; return nil }, natsgo.MaxReconnects(-1), natsgo.ReconnectWait(10*time.Millisecond))
	w.awaitOwned(t, a.Arm, "replica A to own both partitions")
	w.awaitMarker(t, sid, ctxN(1))
	d0 := w.directMail(t, sid)
	w.awaitCopies(t, "before the bucket's restore", sid, ctxN(1), d0)

	w.recordBucketRestore(t, w.bucketLastSequence(t), 2)
	w.heads.AttachNextEpochAfterBucket()
	w.pauseHeadsSource(t, 2, true)
	w.writeUnlanded(t, first, followOf(t, first.Head(), alpha))
	reconnects := a.conn.Stats().Reconnects
	a.proxy.Cut()
	testwait.Until(t, "replica A's connection to drop", func() (bool, bool) { return a.conn.IsConnected(), !a.conn.IsConnected() })
	a.proxy.Restore()
	testwait.Until(t, "replica A's connection to come back", func() (uint64, bool) {
		return a.conn.Stats().Reconnects, a.conn.IsConnected() && a.conn.Stats().Reconnects > reconnects
	})
	testwait.Until(t, "replica A's wait for the head written after the bucket's restore", func() (float64, bool) {
		wait := startWait(t, aWait)
		return wait, wait > 0
	})
	d1 := w.directMail(t, sid)
	w.requireCopies(t, "while A waits for the head written after the restore", sid, ctxN(1), d0)
	w.pauseHeadsSource(t, 2, false)
	w.awaitCopies(t, "once the head written after the restore landed", sid, ctxN(1), d0, d1)
	testwait.Until(t, "replica A's wait to end", func() (float64, bool) {
		wait := startWait(t, aWait)
		return wait, wait == 0
	})
}

func (w *world) pauseHeadsSource(t *testing.T, epoch uint64, paused bool) {
	t.Helper()
	body := []byte(`{}`)
	if paused {
		body = []byte(`{"pause_until":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano) + `"}`)
	}
	msg, err := w.ops.Leader(store.ContextRecordsStream).Conn.RequestWithContext(testnats.Context(t),
		"$JS.API.CONSUMER.PAUSE."+store.ContextRecordsStream+"."+store.ContextHeadsConsumer(epoch), body)
	if err != nil || strings.Contains(string(msg.Data), `"error"`) {
		t.Fatalf("pause the bucket's source of epoch %d (%t): %v, %+v", epoch, paused, err, msg)
	}
}

func followOf(t *testing.T, head listenerwire.CatchupContextHead, topic string) listenerwire.CatchupContextHead {
	t.Helper()
	digest, err := native.TopicDigest(topic)
	if err != nil {
		t.Fatalf("the digest of %s: %v", topic, err)
	}
	follows := map[string]bool{digest: true}
	for _, d := range head.Follows {
		follows[d] = true
	}
	before := slices.Contains(head.Follows, digest)
	head.StatusBefore = head.Status
	head.Follows = slices.Sorted(maps.Keys(follows))
	head.Change = listenerwire.CatchupHeadChange{
		ID: id.New(), Identity: listenerwire.CatchupHeadIdentity{Origin: head.Change.Identity.Origin}, Kind: listenerwire.CatchupChangeFollow,
		Topics: []listenerwire.CatchupHeadTouch{{ContextManifestTopic: native.ContextManifestTopic{Digest: digest, Follows: true}, B: before}},
	}
	head.Collect = nil
	return head
}

func (w *world) writeUnlanded(t *testing.T, c *fanouttest.HeadContext, head listenerwire.CatchupContextHead) uint64 {
	t.Helper()
	ctx := testnats.Context(t)
	kv, err := w.ops.JetStream(store.ContextRecordsStream).KeyValue(ctx, native.ContextRecordsBucket)
	if err != nil {
		t.Fatalf("open %s: %v", native.ContextRecordsBucket, err)
	}
	key, err := native.ContextHeadKey(c.SID, c.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := kv.Get(ctx, key)
	if err != nil {
		t.Fatalf("read the head key %s: %v", key, err)
	}
	value, err := listenerwire.EncodeCatchup(head)
	if err != nil {
		t.Fatal(err)
	}
	revision, err := kv.Update(ctx, key, value, entry.Revision())
	if err != nil {
		t.Fatalf("write the head key %s on revision %d: %v", key, entry.Revision(), err)
	}
	return revision
}

func (w *world) bucketLastSequence(t *testing.T) uint64 {
	t.Helper()
	status, err := w.ops.Leader(store.ContextRecordsStream).StreamStatus(testnats.Context(t), store.ContextRecordsStream, "")
	if err != nil {
		t.Fatalf("read %s: %v", store.ContextRecordsStream, err)
	}
	return status.LastSequence
}

func (w *world) recordBucketRestore(t *testing.T, restoredThrough, epoch uint64) {
	t.Helper()
	js := w.ops.JetStream(store.ContextRecordsStream)
	s, err := js.Stream(testnats.Context(t), store.ContextRecordsStream)
	if err != nil {
		t.Fatal(err)
	}
	config := s.CachedInfo().Config
	restored := id.New()
	record, err := listenerwire.EncodeCatchup(listenerwire.CatchupBucketRecoveryRecord{
		RecoveryID: fmt.Sprintf("bucket-restore-%d", epoch), PreviousStreamID: config.Metadata[bus.StreamIDMetadataKey], StreamID: restored,
		RestoredThrough: restoredThrough, Epoch: epoch, SyncCompleted: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	config.Metadata = maps.Clone(config.Metadata)
	config.Metadata[bus.StreamIDMetadataKey] = restored
	config.Metadata[listenerwire.CatchupRecoveryMetadataPrefix+restored] = string(record)
	if _, err := js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatalf("record the bucket's restore: %v", err)
	}
}

func (w *world) withLandingWait(cfg scan.Config, registry *metrics.Registry) scan.Config {
	values := make([]string, w.partitions)
	for p := range values {
		values[p] = strconv.Itoa(p)
	}
	cfg.LandingWait = registry.NewFixedGauge("envoy_fanout_landing_wait_seconds", "The rig's landing waits.",
		metrics.Label{Name: "partition", Values: values},
		metrics.Label{Name: "wait", Values: []string{scan.LandingWaitStart, scan.LandingWaitBoundary}})
	return cfg
}

func startWait(t *testing.T, registry *metrics.Registry) float64 {
	t.Helper()
	const name = "envoy_fanout_landing_wait_seconds"
	text := string(registry.Text(name))
	prefix := name + `{partition="1",wait="` + scan.LandingWaitStart + `"} `
	for line := range strings.Lines(text) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok {
			seconds, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("the series %s%s: %v", prefix, value, err)
			}
			return seconds
		}
	}
	t.Fatalf("the registry serves no series %s; it serves:\n%s", prefix, text)
	return 0
}

func (w *world) startWaitSince(t *testing.T, partition uint32) time.Time {
	t.Helper()
	stream, key := "KV_"+topology.FanoutStateBucket, "$KV."+topology.FanoutStateBucket+"."+listenerwire.CheckpointKey(partition)
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, key)
	if errors.Is(err, bus.ErrNoMessage) {
		return time.Time{}
	}
	if err != nil {
		t.Fatalf("read partition %d's checkpoint at the leader: %v", partition, err)
	}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data)
	if err != nil {
		t.Fatalf("decode partition %d's checkpoint: %v", partition, err)
	}
	return checkpoint.StartWaitSince
}

func (w *world) awaitStartWait(t *testing.T, partition uint32, what string) time.Time {
	t.Helper()
	return testwait.Until(t, what, func() (time.Time, bool) {
		since := w.startWaitSince(t, partition)
		return since, !since.IsZero()
	})
}

func (w *world) awaitSourced(t *testing.T, sid, n string, revision uint64) uint64 {
	t.Helper()
	subject, err := native.ContextSubject(sid, contextOf(t, sid, n))
	if err != nil {
		t.Fatal(err)
	}
	return testwait.Until(t, fmt.Sprintf("the sourced head of %s at revision %d", subject, revision), func() (uint64, bool) {
		for _, msg := range w.messagesOn(t, bus.Stream, subject) {
			if fanouttest.SourcedRevision(t, msg.Header) == revision {
				return msg.Sequence, true
			}
		}
		return 0, false
	})
}

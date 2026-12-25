//go:build natslive

package envoyload

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// On a three-server cluster with a scan run's stores, a snapshot of each stream of the stores,
// taken once a build's quiet point holds for the context heads' source and the buckets' readers
// (snapshotQuietDurables), answers the stream's identity, sequences, messages and consumers as
// its leader held them; a restore of a stream that still exists is refused, naming it; and every
// stream deleted and restored in a warm start's order keeps what fan-out reads: each stream's
// identity, last sequence, messages and consumers, and its first sequence where it holds a
// message, the empty ENVOY_CONTROL among them, whose restore reads first sequence 1 where its
// snapshot read 0; ENVOY_MAILBOXES' first sequence past its deleted first message; a consumer's
// acknowledged floor and pending count; a key's revision in envoy_fanout; and ENVOY_NOTIFICATIONS'
// source of the context heads, which copies a head written after the restore at the stream's next
// sequence and none of the three written before it again. Controls: a snapshotQuietDurables
// without the heads' source, and a restoredAsSnapshot that compares an empty stream's first
// sequence, each fail it.
func TestASnapshotRestoresEachStreamWithWhatFanoutReads(t *testing.T) {
	ctx := testwait.Context(t)
	setup := NativeSetup{Layout: NativeLayoutScan, Partitions: 1}
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Durables: []string{scan.Durable(0)}, Partitions: setup.Partitions})
	operators := rig.ConnectOperators(t, 0)
	if _, err := ApplyNativeSetup(ctx, operators.Conn, setup, NativeStreamLimits{Mailboxes: 64 << 20, Notifications: 32 << 20, Control: 16 << 20}); err != nil {
		t.Fatalf("the run's native setup: %v", err)
	}
	if err := checkSnapshotStreams(ctx, operators.Conn); err != nil {
		t.Fatalf("the run's stores: %v", err)
	}
	const sid = "ses_snapshot"
	ctxID, err := native.ContextID(sid, native.ProjectScopePerson, false, []string{nativeTestProject})
	if err != nil {
		t.Fatal(err)
	}
	headKey := func(sid string) string {
		subject, err := native.ContextHeadKeySubject(sid, ctxID)
		if err != nil {
			t.Fatal(err)
		}
		return subject
	}
	headCopy := func(sid string) (bus.SubjectMessage, bool) {
		subject, err := native.ContextSubject(sid, ctxID)
		if err != nil {
			t.Fatal(err)
		}
		msg, err := operators.Leader(bus.Stream).LastBySubject(ctx, bus.Stream, subject)
		return msg, err == nil
	}

	notifications := operators.JetStream(bus.Stream)
	for i := range 10 {
		if _, err := notifications.Publish(ctx, "notifications.load.snapshot", []byte("source "+strconv.Itoa(i))); err != nil {
			t.Fatalf("publish source %d: %v", i, err)
		}
	}
	probe, err := notifications.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: "snapshot-probe", AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: "notifications.load.>"})
	if err != nil {
		t.Fatal(err)
	}
	batch, err := probe.Fetch(4)
	if err != nil {
		t.Fatal(err)
	}
	acked := 0
	for msg := range batch.Messages() {
		if err := msg.DoubleAck(ctx); err != nil {
			t.Fatal(err)
		}
		acked++
	}
	if err := batch.Error(); err != nil || acked != 4 {
		t.Fatalf("the probe acknowledged %d sources (%v), want 4", acked, err)
	}
	before := map[string]uint64{}
	for _, writer := range []string{"ses_before_0", "ses_before_1", "ses_before_2"} {
		if _, err := operators.JetStream("KV_"+native.ContextRecordsBucket).Publish(ctx, headKey(writer), []byte("head of "+writer)); err != nil {
			t.Fatal(err)
		}
		before[writer] = testwait.Until(t, "ENVOY_NOTIFICATIONS' copy of "+writer+"'s head", func() (bus.SubjectMessage, bool) {
			return headCopy(writer)
		}).Sequence
	}
	mailbox, err := native.SessionMailboxSubject(sid, ctxID)
	if err != nil {
		t.Fatal(err)
	}
	mailboxes := operators.JetStream(native.MailboxStream)
	for i := range 5 {
		if _, err := mailboxes.Publish(ctx, mailbox, []byte("copy "+strconv.Itoa(i))); err != nil {
			t.Fatalf("publish copy %d: %v", i, err)
		}
	}
	mailboxStream, err := mailboxes.Stream(ctx, native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	if err := mailboxStream.DeleteMsg(ctx, 1); err != nil {
		t.Fatal(err)
	}
	state, err := operators.JetStream("KV_"+topology.FanoutStateBucket).KeyValue(ctx, topology.FanoutStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	var revision uint64
	for i := range 3 {
		if revision, err = state.Put(ctx, "snapshot-probe", []byte(strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	quiet, err := snapshotQuietDurables(ctx, operators.Conn, nil)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "a quiet point of the context heads' source and the buckets' readers", func() (string, bool) {
		busy, err := quietBusy(ctx, operators.Conn, quiet)
		return busy, err == nil && busy == ""
	})

	dir := t.TempDir()
	snapshots := map[string]SnapshotStream{}
	for _, name := range nativeSnapshotStreams {
		conn := operators.Conn(name)
		held, err := readStreamInfo(ctx, conn, name)
		if err != nil {
			t.Fatal(err)
		}
		consumers, err := streamConsumers(ctx, conn, name)
		if err != nil {
			t.Fatal(err)
		}
		s, err := snapshotStream(ctx, conn, name, filepath.Join(dir, name), func() {})
		if err != nil {
			t.Fatalf("snapshot %s: %v", name, err)
		}
		if id := held.Config.Metadata[bus.StreamIDMetadataKey]; s.Identity != id || s.FirstSeq != held.State.FirstSeq || s.LastSeq != held.State.LastSeq ||
			s.Messages != held.State.Messages || !slices.Equal(s.Consumers, consumers) {
			t.Fatalf("the snapshot of %s answers identity %q, sequences %d to %d with %d messages and consumers %v, want the stream's %q, %d to %d with %d and %v",
				name, s.Identity, s.FirstSeq, s.LastSeq, s.Messages, s.Consumers, id, held.State.FirstSeq, held.State.LastSeq, held.State.Messages, consumers)
		}
		snapshots[name] = s
	}
	if s := snapshots[native.MailboxStream]; s.FirstSeq != 2 || s.LastSeq != 5 || s.Messages != 4 {
		t.Fatalf("ENVOY_MAILBOXES' snapshot holds sequences %d to %d with %d messages, want 2 to 5 with 4", s.FirstSeq, s.LastSeq, s.Messages)
	}
	if s := snapshots[topology.ControlStream]; s.Messages != 0 || s.LastSeq != 0 {
		t.Fatalf("ENVOY_CONTROL's snapshot holds %d messages through %d, want an empty stream", s.Messages, s.LastSeq)
	}
	if s := snapshots[bus.Stream]; s.Identity == "" || !slices.Contains(s.Consumers, "snapshot-probe") || !slices.Contains(s.Consumers, scan.Durable(0)) {
		t.Fatalf("ENVOY_NOTIFICATIONS' snapshot holds identity %q and consumers %v, want an identity and the probe and partition 0's durable", s.Identity, s.Consumers)
	}

	err = restoreStream(ctx, operators.Conn(bus.Stream), snapshots[bus.Stream], filepath.Join(dir, bus.Stream), func() {})
	if err == nil || !strings.Contains(err.Error(), bus.Stream) {
		t.Fatalf("a restore of ENVOY_NOTIFICATIONS while it exists answers %v, want a refusal naming it", err)
	}

	for _, name := range slices.Backward(nativeSnapshotStreams) {
		if err := deleteStream(ctx, operators.Conn(name), name); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range nativeSnapshotStreams {
		if err := restoreStream(ctx, operators.Conn(name), snapshots[name], filepath.Join(dir, name), func() {}); err != nil {
			t.Fatal(err)
		}
		if err := restoredAsSnapshot(ctx, operators.Conn(name), snapshots[name], func() {}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range nativeSnapshotStreams {
		s := snapshots[name]
		got, err := readStreamInfo(ctx, operators.Conn(name), name)
		if err != nil {
			t.Fatal(err)
		}
		consumers, err := streamConsumers(ctx, operators.Conn(name), name)
		if err != nil {
			t.Fatal(err)
		}
		heldFirst := s.Messages == 0 || got.State.FirstSeq == s.FirstSeq
		if id := got.Config.Metadata[bus.StreamIDMetadataKey]; id != s.Identity || !heldFirst || got.State.LastSeq != s.LastSeq ||
			got.State.Messages != s.Messages || !slices.Equal(consumers, s.Consumers) {
			t.Errorf("restored %s holds identity %q, sequences %d to %d with %d messages and consumers %v, want the snapshot's %q, %d to %d with %d and %v",
				name, id, got.State.FirstSeq, got.State.LastSeq, got.State.Messages, consumers, s.Identity, s.FirstSeq, s.LastSeq, s.Messages, s.Consumers)
		}
	}
	if copied, err := mailboxStream.GetMsg(ctx, 5); err != nil || string(copied.Data) != "copy 4" || copied.Subject != mailbox {
		t.Errorf("restored ENVOY_MAILBOXES holds at 5 %+v (%v), want copy 4 on %s", copied, err, mailbox)
	}
	floor := testwait.Until(t, "the restored probe's state", func() (*jetstream.ConsumerInfo, bool) {
		info, err := notifications.Consumer(ctx, bus.Stream, "snapshot-probe")
		if err != nil {
			return nil, false
		}
		got, err := info.Info(ctx)
		return got, err == nil
	})
	if floor.AckFloor.Stream != 4 || floor.NumPending != 6 {
		t.Errorf("the restored probe acknowledged through %d with %d pending, want 4 with 6", floor.AckFloor.Stream, floor.NumPending)
	}
	if entry, err := state.Get(ctx, "snapshot-probe"); err != nil || entry.Revision() != revision || string(entry.Value()) != "2" {
		t.Errorf("restored envoy_fanout holds snapshot-probe %v (%v), want revision %d of value 2", entry, err, revision)
	}
	if _, err := operators.JetStream("KV_"+native.ContextRecordsBucket).Publish(ctx, headKey("ses_after"), []byte("head after")); err != nil {
		t.Fatal(err)
	}
	after := testwait.Until(t, "ENVOY_NOTIFICATIONS' copy of the head written after the restore", func() (bus.SubjectMessage, bool) {
		return headCopy("ses_after")
	})
	if last := snapshots[bus.Stream].LastSeq; after.Sequence != last+1 {
		t.Errorf("the head written after the restore is copied at %d, want the restored stream's next sequence %d", after.Sequence, last+1)
	}
	for writer, seq := range before {
		if again, ok := headCopy(writer); !ok || again.Sequence != seq {
			t.Errorf("%s's head, written before the snapshot, is last copied at %d (%t), want only its copy at %d", writer, again.Sequence, ok, seq)
		}
	}
}

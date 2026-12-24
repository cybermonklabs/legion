//go:build unix

package fanouttest

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The readers of envoy_presence and envoy_session_positions: one pull durable for each partition on
// each bucket (scan.ReaderConsumerConfig), which provisioning makes and fan-out never creates.
// Fan-out's user reads through them by the crossings nativeaccounts declares for them.

// ReaderConsumer is one reader durable as provisioning makes it: the stream of its bucket and its
// configuration.
type ReaderConsumer struct {
	Stream string
	Config jetstream.ConsumerConfig
}

// ReaderConsumers are the reader durables of each partition below partitions on each bucket of
// nativeaccounts.ReaderBuckets, which the rig makes (ProvisionReaders) and a benchmark harness or a
// replay of its own cluster makes the same way.
func ReaderConsumers(partitions uint32) []ReaderConsumer {
	var out []ReaderConsumer
	for _, bucket := range nativeaccounts.ReaderBuckets {
		for p := range partitions {
			out = append(out, ReaderConsumer{Stream: "KV_" + bucket, Config: scan.ReaderConsumerConfig(bucket, p)})
		}
	}
	return out
}

// ProvisionReaders makes the reader durables of each partition below partitions
// (ReaderConsumers), each as the operator of the store account that holds its bucket.
func ProvisionReaders(t testing.TB, ops Operators, partitions uint32) {
	t.Helper()
	for _, c := range ReaderConsumers(partitions) {
		if _, err := ops.JetStream(c.Stream).CreateConsumer(testnats.Context(t), c.Stream, c.Config); err != nil {
			t.Fatalf("make the reader durable %s on %s as provisioning does: %v", c.Config.Durable, c.Stream, err)
		}
	}
}

// EndReaderConsumers are the end durables of each partition below partitions on
// envoy_session_ends (scan.EndReaderConsumerConfig), which the rig makes where Options.Marks is set
// (ProvisionEndReaders); a durable of that bucket is no row of nativeaccounts.ReaderBuckets, since
// every rig makes those.
func EndReaderConsumers(partitions uint32) []ReaderConsumer {
	var out []ReaderConsumer
	for p := range partitions {
		out = append(out, ReaderConsumer{Stream: "KV_" + topology.SessionEndsBucket, Config: scan.EndReaderConsumerConfig(p)})
	}
	return out
}

// ProvisionEndReaders makes the end durables of each partition below partitions
// (EndReaderConsumers), as the operator of the store account that holds envoy_session_ends.
func ProvisionEndReaders(t testing.TB, ops Operators, partitions uint32) {
	t.Helper()
	for _, c := range EndReaderConsumers(partitions) {
		if _, err := ops.JetStream(c.Stream).CreateConsumer(testnats.Context(t), c.Stream, c.Config); err != nil {
			t.Fatalf("make the end durable %s on %s as provisioning does: %v", c.Config.Durable, c.Stream, err)
		}
	}
}

// OwnerLaneConsumer is the lane durable of nativeaccounts.RigOwner's owner on ENVOY_NOTIFICATIONS
// (nativeaccounts.OwnerLaneDurable), filtered to its lane alone, every message acknowledged one
// by one, from the stream's first message.
func OwnerLaneConsumer() jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:       nativeaccounts.OwnerLaneDurable(nativeaccounts.RigOwner),
		FilterSubject: native.OwnerWakePrefix + nativeaccounts.RigOwner,
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy:     jetstream.AckExplicitPolicy,
	}
}

// ProvisionOwnerLane makes the owner's lane durable (OwnerLaneConsumer) as the operator of
// ENVOY_NOTIFICATIONS' account, which the rig makes where Options.Marks is set: the owner's grant
// reads through it and creates no consumer.
func ProvisionOwnerLane(t testing.TB, ops Operators) {
	t.Helper()
	config := OwnerLaneConsumer()
	if _, err := ops.JetStream(bus.Stream).CreateConsumer(testnats.Context(t), bus.Stream, config); err != nil {
		t.Fatalf("make the owner's lane durable %s as provisioning does: %v", config.Durable, err)
	}
}

// PutPresence stores, as the operator of envoy_presence's account, a presence of sid's client
// instance in envoy_presence, as its library does, and returns its sequence.
func PutPresence(t testing.TB, ops Operators, sid, instance string) uint64 {
	t.Helper()
	p := native.Presence{SessionID: sid, ClientInstanceID: instance, Plugin: "envoy-test", PluginVersion: "1.0.0", Host: "host-a", Dir: "/work", Title: "a test session"}
	key, err := p.Key()
	if err != nil {
		t.Fatalf("the presence key of %s: %v", sid, err)
	}
	raw, err := native.EncodePresence(p)
	if err != nil {
		t.Fatalf("encode a presence of %s: %v", sid, err)
	}
	kv, err := ops.JetStream("KV_"+native.PresenceBucket).KeyValue(testnats.Context(t), native.PresenceBucket)
	if err != nil {
		t.Fatalf("open %s: %v", native.PresenceBucket, err)
	}
	revision, err := kv.Put(testnats.Context(t), key, raw)
	if err != nil {
		t.Fatalf("store a presence of %s: %v", sid, err)
	}
	return revision
}

// AgeOutPresence has envoy_presence's stream remove every message it holds by age, as the operator
// of its account, and then keep its messages again: the stream's first sequence is then past each
// message stored before.
func AgeOutPresence(t testing.TB, ops Operators) {
	t.Helper()
	stream := "KV_" + native.PresenceBucket
	js := ops.JetStream(stream)
	s, err := js.Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	kept := s.CachedInfo().Config
	aged := kept
	aged.MaxAge, aged.Duplicates = time.Second, time.Second
	if _, err := js.UpdateStream(testnats.Context(t), aged); err != nil {
		t.Fatalf("give %s an age of a second: %v", stream, err)
	}
	testwait.Until(t, stream+" to remove its messages by age", func() (uint64, bool) {
		info, err := s.Info(testnats.Context(t))
		if err != nil {
			t.Fatalf("read %s: %v", stream, err)
		}
		return info.State.Msgs, info.State.Msgs == 0
	})
	if _, err := js.UpdateStream(testnats.Context(t), kept); err != nil {
		t.Fatalf("give %s its configuration back: %v", stream, err)
	}
}

// ReaderDelivered is the last stream sequence partition's reader durable on bucket has delivered,
// read as the operator of bucket's account: what the partition's owner has taken from it, or a pull
// outstanding on it.
func ReaderDelivered(t testing.TB, ops Operators, bucket string, partition uint32) uint64 {
	t.Helper()
	c, err := ops.JetStream("KV_"+bucket).Consumer(testnats.Context(t), "KV_"+bucket, scan.ReaderDurable(bucket, partition))
	if err != nil {
		t.Fatalf("read partition %d's reader durable of %s: %v", partition, bucket, err)
	}
	info, err := c.Info(testnats.Context(t))
	if err != nil {
		t.Fatalf("read partition %d's reader durable of %s: %v", partition, bucket, err)
	}
	return info.Delivered.Stream
}

// AwaitReaderDelivered waits until partition's reader durable on bucket has delivered the message at
// seq, or has started past it. A bucket that keeps one message a key loses a write once the next
// write of the key lands, so a test whose reader must see each write of a key waits on each.
func AwaitReaderDelivered(t testing.TB, ops Operators, bucket string, partition uint32, seq uint64) {
	t.Helper()
	testwait.Until(t, "the reader of "+bucket+" to read or start past the write it must see", func() (uint64, bool) {
		got := ReaderDelivered(t, ops, bucket, partition)
		return got, got >= seq
	})
}

// BucketLast is bucket's stream's last sequence, read as the operator of its account.
func BucketLast(t testing.TB, ops Operators, bucket string) uint64 {
	t.Helper()
	s, err := ops.JetStream("KV_"+bucket).Stream(testnats.Context(t), "KV_"+bucket)
	if err != nil {
		t.Fatalf("read %s's stream: %v", bucket, err)
	}
	return s.CachedInfo().State.LastSeq
}

// PausedPull sends, on conn, a connection as fan-out's storage user, a pull of one delivery of
// partition's reader durable on bucket that waits two minutes, as a former owner's reader leaves its
// pull outstanding when its process pauses, and answers the subscription of the pull's inbox.
func PausedPull(t testing.TB, conn *natsgo.Conn, bucket string, partition uint32) *natsgo.Subscription {
	t.Helper()
	inbox := conn.NewInbox()
	sub, err := conn.SubscribeSync(inbox)
	if err != nil {
		t.Fatalf("subscribe to the paused pull's inbox: %v", err)
	}
	next := "$JS.API.CONSUMER.MSG.NEXT.KV_" + bucket + "." + scan.ReaderDurable(bucket, partition)
	if err := conn.PublishRequest(next, inbox, []byte(`{"batch":1,"expires":120000000000}`)); err != nil {
		t.Fatalf("send the paused pull: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("send the paused pull: %v", err)
	}
	return sub
}

// ResetReader resets partition's reader durable on bucket to deliver from seq on, on conn, a
// connection as fan-out's storage user, as a former owner's activation that resumed resets it.
func ResetReader(t testing.TB, conn *natsgo.Conn, bucket string, partition uint32, seq uint64) {
	t.Helper()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.ResetConsumerToSequence(testnats.Context(t), "KV_"+bucket, scan.ReaderDurable(bucket, partition), seq); err != nil {
		t.Fatalf("reset partition %d's reader durable of %s to %d: %v", partition, bucket, seq, err)
	}
}

// PositionWriter stores a native context's positions in envoy_session_positions as its session's
// library does, each write from the one before it, under the key n.<pkey> of its session and
// context.
type PositionWriter struct {
	kv       jetstream.KeyValue
	key      string
	position native.NativePosition
}

// NewPositionWriter is a writer, as the operator of envoy_session_positions' account, of the
// positions of sid's context ctx, whose mailbox is mailbox in ENVOY_MAILBOXES of identity
// mailboxes, registered at sequence 1 of ENVOY_NOTIFICATIONS of identity notifications.
func NewPositionWriter(t testing.TB, ops Operators, sid, ctx, mailbox, mailboxes, notifications string) *PositionWriter {
	t.Helper()
	key, err := native.NativePositionKey(sid, ctx)
	if err != nil {
		t.Fatalf("the position key of %s/%s: %v", sid, ctx, err)
	}
	kv, err := ops.JetStream("KV_"+native.PositionsBucket).KeyValue(testnats.Context(t), native.PositionsBucket)
	if err != nil {
		t.Fatalf("open %s: %v", native.PositionsBucket, err)
	}
	registrationStream := sha256.Sum256([]byte(notifications))
	return &PositionWriter{kv: kv, key: key, position: native.NativePosition{
		MailboxStreamID:    mailboxes,
		MailboxSubject:     mailbox,
		RegistrationSeq:    1,
		RegistrationStream: hex.EncodeToString(registrationStream[:]),
		Outcome:            native.OutcomeRegistered,
	}}
}

// Write stores the position change makes of the last one, and returns its sequence.
func (p *PositionWriter) Write(t testing.TB, change func(*native.NativePosition)) uint64 {
	t.Helper()
	change(&p.position)
	raw, err := native.EncodeNativePosition(p.position)
	if err != nil {
		t.Fatalf("encode the position %+v: %v", p.position, err)
	}
	revision, err := p.kv.Put(testnats.Context(t), p.key, raw)
	if err != nil {
		t.Fatalf("store the position of %s: %v", p.key, err)
	}
	return revision
}

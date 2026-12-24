//go:build unix

package fanouttest

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

// The restores of a bucket fan-out reads, envoy_presence or envoy_session_positions. Each is
// JetStream's own stream restore of a snapshot the test takes, or a delete and a create, both made
// as the operator of the bucket's account: fan-out's storage user is granted neither. A snapshot
// takes none of the stream's consumers (testnats.SnapshotStream), so each restore makes the
// partitions' reader durables again, as provisioning makes them. Each recovery record is
// test-written into the restored stream's configuration with the identity the restore gives it,
// in the shared form (listenerwire.CatchupRecoveryRecord under
// listenerwire.CatchupRecoveryMetadataPrefix), before any writer resumes, as a restore does.

// BucketSnapshot is a snapshot of a bucket's stream, and when the writer hold it was taken under
// started, which a repair of envoy_session_marks alone bounds (RestoreMarks).
type BucketSnapshot struct {
	Stream    testnats.StreamSnapshot
	HoldStart time.Time
}

// SnapshotBucket is a snapshot of bucket's stream, taken as the operator of its account under a
// writer hold that starts as it does.
func SnapshotBucket(t testing.TB, ops Operators, bucket string) BucketSnapshot {
	t.Helper()
	stream := "KV_" + bucket
	start := time.Now()
	snap, err := testnats.SnapshotStream(testnats.Context(t), ops.Conn(stream), stream)
	if err != nil {
		t.Fatalf("snapshot %s: %v", stream, err)
	}
	return BucketSnapshot{Stream: snap, HoldStart: start}
}

// RestoreBucket deletes bucket's stream and restores snap in its place, as the operator of its
// account, which keeps the snapshot's messages at their sequences and its configuration; then writes
// the restore's recovery record, naming recoveryID, the snapshot's identity as the previous one and
// the restored stream's last sequence as restored_through, with identity as the stream's identity;
// and makes the reader durables of the partitions below partitions again. It returns the record as
// a link of the stream's chain.
func RestoreBucket(t testing.TB, ops Operators, bucket string, snap BucketSnapshot, partitions uint32, identity, recoveryID string) listenerwire.RecoveryLink {
	t.Helper()
	stream := "KV_" + bucket
	if err := ops.JetStream(stream).DeleteStream(testnats.Context(t), stream); err != nil {
		t.Fatalf("delete %s before its restore: %v", stream, err)
	}
	if err := testnats.RestoreStream(testnats.Context(t), ops.Conn(stream), stream, snap.Stream); err != nil {
		t.Fatalf("restore %s: %v", stream, err)
	}
	awaitCopies(t, ops, stream)
	link := Reidentify(t, ops, bucket, identity, recoveryID)
	provisionReadersOf(t, ops, stream, partitions)
	return link
}

// RecreateBucket deletes bucket's stream and makes it again, empty, with its configuration, as the
// operator of its account, under identity with the recovery record of a restore that brought back
// none of it: recoveryID, the identity it held as the previous one and restored_through 0. It makes
// the reader durables of the partitions below partitions again, and returns the record as a link of
// the stream's chain.
func RecreateBucket(t testing.TB, ops Operators, bucket string, partitions uint32, identity, recoveryID string) listenerwire.RecoveryLink {
	t.Helper()
	stream := "KV_" + bucket
	js := ops.JetStream(stream)
	s, err := js.Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	config := s.CachedInfo().Config
	link := listenerwire.RecoveryLink{RecoveryID: recoveryID, From: config.Metadata[bus.StreamIDMetadataKey], To: identity}
	config.Metadata = recorded(t, config.Metadata, link)
	if err := js.DeleteStream(testnats.Context(t), stream); err != nil {
		t.Fatalf("delete %s: %v", stream, err)
	}
	if _, err := js.CreateStream(testnats.Context(t), config); err != nil {
		t.Fatalf("make %s again under %s: %v", stream, identity, err)
	}
	awaitCopies(t, ops, stream)
	provisionReadersOf(t, ops, stream, partitions)
	return link
}

// Reidentify gives bucket's stream identity in place, as the operator of its account, with the
// recovery record of a recovery that kept the stream and its reader durables but may have lost
// acknowledged writes of it: recoveryID, the identity it held as the previous one and its last
// sequence as restored_through. It returns the record as a link of the stream's chain.
func Reidentify(t testing.TB, ops Operators, bucket, identity, recoveryID string) listenerwire.RecoveryLink {
	t.Helper()
	stream := "KV_" + bucket
	js := ops.JetStream(stream)
	s, err := js.Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	info := s.CachedInfo()
	link := listenerwire.RecoveryLink{RecoveryID: recoveryID, From: info.Config.Metadata[bus.StreamIDMetadataKey], To: identity, RestoredThrough: info.State.LastSeq}
	config := info.Config
	config.Metadata = recorded(t, config.Metadata, link)
	if _, err := js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatalf("give %s the identity %s: %v", stream, identity, err)
	}
	return link
}

// recorded is metadata with link's recovery record and link.To as the stream's identity.
func recorded(t testing.TB, metadata map[string]string, link listenerwire.RecoveryLink) map[string]string {
	t.Helper()
	record, err := listenerwire.EncodeCatchup(listenerwire.CatchupRecoveryRecord{
		RecoveryID:       link.RecoveryID,
		PreviousStreamID: link.From,
		StreamID:         link.To,
		RestoredThrough:  link.RestoredThrough,
	})
	if err != nil {
		t.Fatalf("encode the test-written recovery record: %v", err)
	}
	out := maps.Clone(metadata)
	if out == nil {
		out = map[string]string{}
	}
	out[bus.StreamIDMetadataKey] = link.To
	out[listenerwire.CatchupRecoveryMetadataPrefix+link.To] = string(record)
	return out
}

// awaitCopies waits until stream holds its three settled copies, read as the operator of its
// account.
func awaitCopies(t testing.TB, ops Operators, stream string) {
	t.Helper()
	legacy, err := ops.Conn(stream).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testnats.AwaitStreamCopies(t, legacy, stream, 3)
}

// provisionReadersOf makes the reader durables on stream of the partitions below partitions
// (ReaderConsumers), and on envoy_session_ends the end durables (EndReaderConsumers), as the
// operator of the store account that holds it.
func provisionReadersOf(t testing.TB, ops Operators, stream string, partitions uint32) {
	t.Helper()
	for _, c := range slices.Concat(ReaderConsumers(partitions), EndReaderConsumers(partitions)) {
		if c.Stream != stream {
			continue
		}
		if _, err := ops.JetStream(c.Stream).CreateConsumer(testnats.Context(t), c.Stream, c.Config); err != nil {
			t.Fatalf("make the reader durable %s on %s again as provisioning does: %v", c.Config.Durable, c.Stream, err)
		}
	}
}

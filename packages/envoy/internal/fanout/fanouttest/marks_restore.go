//go:build natslive

package fanouttest

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// MarksRepairBackupAge is the most a repair of envoy_session_marks alone lets the writer hold of the
// snapshot it admits have started before the repair's own (INFRA-7052's v108, its L71).
const MarksRepairBackupAge = 72 * time.Hour

// RestoreMarksOptions are a restore of envoy_session_marks (RestoreMarks).
type RestoreMarksOptions struct {
	// Proxies are fan-out's proxies, each of which drops fan-out's puts to envoy_session_marks
	// from before the restore until MarksRestore.Lift, as the writer hold refuses them.
	Proxies []*testnats.Proxy
	// MarksAlone is a repair of envoy_session_marks alone, which admits the snapshot only where its
	// writer hold started less than MarksRepairBackupAge before the repair's, and otherwise takes the
	// empty path.
	MarksAlone bool
	// SnapshotHoldStart, where it is not zero, is the start of the snapshot's writer hold in place of
	// the one SnapshotBucket recorded, which a test sets back.
	SnapshotHoldStart time.Time
	// Identity and RecoveryID name the restored stream's identity and its recovery record; empty
	// for a fresh identity and a recovery id after it.
	Identity, RecoveryID string
}

// MarksRestore is a restore of envoy_session_marks under the writer hold, which holds until Lift.
type MarksRestore struct {
	// Admitted reports whether the restore admitted the snapshot, false where it took the empty
	// path.
	Admitted bool
	// Generation is reconcile-gen as the restore put it and read it back under the hold.
	Generation native.ReconcileGen
	// Link is the restored stream's recovery record.
	Link listenerwire.RecoveryLink
	held []*testnats.RecordedPublishes
}

// Lift lifts the writer hold: fan-out's puts to envoy_session_marks cross again.
func (r *MarksRestore) Lift() {
	for _, h := range r.held {
		h.Release()
	}
}

// RestoreMarks stands in for INFRA-7052's restore and repair of envoy_session_marks (its v108, L71),
// as the operator of the bucket's account: under the writer hold, which refuses fan-out's puts to
// the bucket on each of opts.Proxies, it restores snap (RestoreBucket), or, for a repair of the
// bucket alone (opts.MarksAlone) from a snapshot whose own hold started MarksRepairBackupAge or more
// before the repair's, takes the empty path (RecreateBucket); then puts reconcile-gen at the
// generation g the restored bucket holds, 0 where none, as {max(g, 1), ended false}, and reads it
// back before it returns. The hold stands until the test lifts it (MarksRestore.Lift).
func RestoreMarks(t testing.TB, ops Operators, snap BucketSnapshot, opts RestoreMarksOptions) *MarksRestore {
	t.Helper()
	start := time.Now()
	restore := &MarksRestore{}
	for _, proxy := range opts.Proxies {
		restore.held = append(restore.held, proxy.DropPublishes("$KV."+native.MarksBucket+"."))
	}
	identity := opts.Identity
	if identity == "" {
		identity = id.New()
	}
	recoveryID := opts.RecoveryID
	if recoveryID == "" {
		recoveryID = "restore-marks-" + identity
	}
	held := snap.HoldStart
	if !opts.SnapshotHoldStart.IsZero() {
		held = opts.SnapshotHoldStart
	}
	restore.Admitted = !opts.MarksAlone || start.Sub(held) < MarksRepairBackupAge
	if restore.Admitted {
		restore.Link = RestoreBucket(t, ops, native.MarksBucket, snap, 0, identity, recoveryID)
	} else {
		restore.Link = RecreateBucket(t, ops, native.MarksBucket, 0, identity, recoveryID)
	}
	stream := "KV_" + native.MarksBucket
	subject := "$KV." + native.MarksBucket + "." + native.ReconcileGenKey
	var restored uint64
	msg, err := ops.Leader(stream).LastBySubject(testnats.Context(t), stream, subject)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
	case err != nil:
		t.Fatalf("read the restored reconcile-gen: %v", err)
	default:
		gen, err := native.DecodeReconcileGen(msg.Data)
		if err != nil {
			t.Fatalf("decode the restored reconcile-gen: %v", err)
		}
		restored = gen.Generation
	}
	value, err := native.EncodeReconcileGen(native.ReconcileGen{Generation: max(restored, 1)})
	if err != nil {
		t.Fatalf("encode reconcile-gen: %v", err)
	}
	put, err := ops.JetStream(stream).Publish(testnats.Context(t), subject, value)
	if err != nil {
		t.Fatalf("put reconcile-gen under the writer hold: %v", err)
	}
	back, err := ops.Leader(stream).LastBySubject(testnats.Context(t), stream, subject)
	if err != nil || back.Sequence != put.Sequence {
		t.Fatalf("read reconcile-gen back under the writer hold at %d: %v, want the put at %d", back.Sequence, err, put.Sequence)
	}
	if restore.Generation, err = native.DecodeReconcileGen(back.Data); err != nil {
		t.Fatalf("decode reconcile-gen read back: %v", err)
	}
	return restore
}

// RolesFenceKey is the role service's key in envoy_session_marks that no reader of fan-out's takes.
const RolesFenceKey = "roles-fence"

// PutRolesFence stands in for the role service's put of RolesFenceKey into envoy_session_marks, a
// value of size bytes, as the operator of the bucket's account, which fills the bucket to its test
// limit after a restore's reconcile-gen put has landed (marks-v-copy (7)). It returns the put's
// sequence.
func PutRolesFence(t testing.TB, ops Operators, size int) uint64 {
	t.Helper()
	stream := "KV_" + native.MarksBucket
	ack, err := ops.JetStream(stream).Publish(testnats.Context(t), "$KV."+native.MarksBucket+"."+RolesFenceKey, []byte(strings.Repeat("r", size)))
	if err != nil {
		t.Fatalf("put %s of %d bytes into %s: %v", RolesFenceKey, size, stream, err)
	}
	return ack.Sequence
}

// HeldPurge stands in for INFRA-7052's held purge of planted keys, as the operator of each
// bucket's account: a subject-filtered purge of KV_envoy_fanout for each subject of envoy_fanout,
// and the delete by sequence of each planted record of envoy_session_marks, which refuses purges
// (spec v17, component 8). It fails the test on any other subject.
func HeldPurge(t testing.TB, ops Operators, subjects ...string) {
	t.Helper()
	ctx := testnats.Context(t)
	for _, subject := range subjects {
		switch {
		case strings.HasPrefix(subject, "$KV."+native.FanoutBucket+"."):
			stream := "KV_" + native.FanoutBucket
			s, err := ops.JetStream(stream).Stream(ctx, stream)
			if err != nil {
				t.Fatalf("read %s: %v", stream, err)
			}
			if err := s.Purge(ctx, jetstream.WithPurgeSubject(subject)); err != nil {
				t.Fatalf("purge %s from %s: %v", subject, stream, err)
			}
		case strings.HasPrefix(subject, "$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix):
			stream := "KV_" + native.MarksBucket
			msg, err := ops.Leader(stream).LastBySubject(ctx, stream, subject)
			if err != nil {
				t.Fatalf("read the planted %s at %s's leader: %v", subject, stream, err)
			}
			s, err := ops.JetStream(stream).Stream(ctx, stream)
			if err != nil {
				t.Fatalf("read %s: %v", stream, err)
			}
			if err := s.DeleteMsg(ctx, msg.Sequence); err != nil {
				t.Fatalf("delete the planted %s at %d from %s: %v", subject, msg.Sequence, stream, err)
			}
		default:
			t.Fatalf("the held purge takes planted keys of %s and records of %s, not %s", native.FanoutBucket, native.MarksBucket, subject)
		}
	}
}

//go:build natslive

package fanouttest_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// reconcileGen reads reconcile-gen at envoy_session_marks' leader as its operator.
func reconcileGen(t *testing.T, ops fanouttest.Operators) native.ReconcileGen {
	t.Helper()
	marks := "KV_" + native.MarksBucket
	msg, err := ops.Leader(marks).LastBySubject(testnats.Context(t), marks, "$KV."+native.MarksBucket+"."+native.ReconcileGenKey)
	if err != nil {
		t.Fatalf("read reconcile-gen: %v", err)
	}
	gen, err := native.DecodeReconcileGen(msg.Data)
	if err != nil {
		t.Fatalf("decode reconcile-gen: %v", err)
	}
	return gen
}

// The restore stand-in restores envoy_session_marks from a snapshot under the writer hold and puts
// reconcile-gen at the generation the snapshot holds, 1 where it holds none, with ended false,
// reading it back while fan-out's puts to the bucket are refused; once the test lifts the hold
// fan-out's put lands. A repair of envoy_session_marks alone from a snapshot whose own hold started
// 72 hours before the repair's admits none of it: the bucket is made again empty, and holds the
// same put alone.
func TestTheRestoreStandInPutsTheGenerationAndBoundsTheBackup(t *testing.T) {
	t.Parallel()
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{Marks: true})
	conn, proxy := rig.ConnectFanout(t, 1)
	client := &bus.Client{Conn: conn}
	marks := "KV_" + native.MarksBucket
	kv, err := ops.JetStream(marks).KeyValue(testnats.Context(t), native.MarksBucket)
	if err != nil {
		t.Fatalf("open %s: %v", native.MarksBucket, err)
	}
	record := native.MarkRecordKeyPrefix + "ses_restored"
	if _, err := kv.Put(testnats.Context(t), record, []byte("{}")); err != nil {
		t.Fatalf("put %s: %v", record, err)
	}
	none := fanouttest.SnapshotBucket(t, ops, native.MarksBucket)
	held, err := native.EncodeReconcileGen(native.ReconcileGen{Generation: 3, Ended: true})
	if err != nil {
		t.Fatalf("encode reconcile-gen: %v", err)
	}
	if _, err := kv.Put(testnats.Context(t), native.ReconcileGenKey, held); err != nil {
		t.Fatalf("put reconcile-gen: %v", err)
	}
	three := fanouttest.SnapshotBucket(t, ops, native.MarksBucket)

	fanoutPut := func(key string) error {
		ctx, cancel := context.WithTimeout(testnats.Context(t), 2*time.Second)
		defer cancel()
		_, err := client.PublishIfLastSubjectSequence(ctx, marks, bus.SubjectWrite{Subject: "$KV." + native.MarksBucket + "." + key, Data: []byte("{}")}, "", 0)
		return err
	}
	for _, row := range []struct {
		name string
		snap fanouttest.BucketSnapshot
		want native.ReconcileGen
	}{
		{"a snapshot holding generation 3", three, native.ReconcileGen{Generation: 3}},
		{"a snapshot holding none", none, native.ReconcileGen{Generation: 1}},
	} {
		restore := fanouttest.RestoreMarks(t, ops, row.snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{proxy}})
		if !restore.Admitted || restore.Generation != row.want || reconcileGen(t, ops) != row.want {
			t.Fatalf("the restore of %s admitted %t and put %+v, reading %+v; want it admitted and %+v", row.name, restore.Admitted, restore.Generation, reconcileGen(t, ops), row.want)
		}
		key := native.MarkRecordKeyPrefix + "ses_" + map[bool]string{true: "three", false: "none"}[row.want.Generation == 3]
		if err := fanoutPut(key); err == nil {
			t.Fatalf("fan-out's put under the writer hold after the restore of %s landed, want it refused", row.name)
		}
		if _, err := client.LastBySubject(testnats.Context(t), marks, "$KV."+native.MarksBucket+"."+key); !errors.Is(err, bus.ErrNoMessage) {
			t.Fatalf("the bucket holds fan-out's put under the hold after the restore of %s: %v", row.name, err)
		}
		restore.Lift()
		if err := fanoutPut(key); err != nil {
			t.Fatalf("fan-out's put once the hold lifted after the restore of %s: %v", row.name, err)
		}
		if _, err := client.LastBySubject(testnats.Context(t), marks, "$KV."+native.MarksBucket+"."+record); err != nil {
			t.Fatalf("the restore of %s holds no %s: %v", row.name, record, err)
		}
	}

	old := fanouttest.RestoreMarks(t, ops, three, fanouttest.RestoreMarksOptions{MarksAlone: true, SnapshotHoldStart: time.Now().Add(-72 * time.Hour)})
	old.Lift()
	if want := (native.ReconcileGen{Generation: 1}); old.Admitted || old.Generation != want || reconcileGen(t, ops) != want {
		t.Fatalf("the repair from a snapshot 72 hours old admitted %t and put %+v; want the empty path and %+v", old.Admitted, old.Generation, want)
	}
	status, err := ops.Leader(marks).StreamStatus(testnats.Context(t), marks, "$KV."+native.MarksBucket+".>")
	if err != nil || len(status.Subjects) != 1 || status.Subjects["$KV."+native.MarksBucket+"."+native.ReconcileGenKey] != 1 {
		t.Fatalf("the repaired bucket holds %v, %v; want reconcile-gen alone", status.Subjects, err)
	}
	recent := fanouttest.RestoreMarks(t, ops, three, fanouttest.RestoreMarksOptions{MarksAlone: true, SnapshotHoldStart: time.Now().Add(-71 * time.Hour)})
	recent.Lift()
	if want := (native.ReconcileGen{Generation: 3}); !recent.Admitted || recent.Generation != want {
		t.Fatalf("the repair from a snapshot 71 hours old admitted %t and put %+v; want it admitted and %+v", recent.Admitted, recent.Generation, want)
	}
}

// INFRA-7052's held purge stand-in removes a planted key of envoy_fanout by a subject-filtered
// purge and a planted record of envoy_session_marks, which refuses purges, by the delete of its
// message by sequence; the roles-fence stand-in puts a value of the size it is given into
// envoy_session_marks.
func TestTheHeldPurgeRemovesEachPlantedKeyAndTheRolesFenceTakesItsSize(t *testing.T) {
	t.Parallel()
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{Marks: true})
	ctx := testnats.Context(t)
	marks, state := "KV_"+native.MarksBucket, "KV_"+native.FanoutBucket
	planted := map[string]string{
		marks: "$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix + "ses_planted",
		state: "$KV." + native.FanoutBucket + "." + native.WakeKeyKey,
	}
	for stream, subject := range planted {
		if _, err := ops.JetStream(stream).Publish(ctx, subject, []byte("{}")); err != nil {
			t.Fatalf("plant %s: %v", subject, err)
		}
	}
	if _, err := ops.JetStream(marks).Publish(ctx, "$KV."+native.MarksBucket+"."+native.ReconcileGenKey, []byte("{}")); err != nil {
		t.Fatalf("put reconcile-gen: %v", err)
	}
	fanouttest.HeldPurge(t, ops, planted[marks], planted[state])
	for stream, subject := range planted {
		if msg, err := ops.Leader(stream).LastBySubject(ctx, stream, subject); !errors.Is(err, bus.ErrNoMessage) {
			t.Fatalf("%s reads %v, %v after the held purge; want no message", subject, msg.Header, err)
		}
	}
	if _, err := ops.Leader(marks).LastBySubject(ctx, marks, "$KV."+native.MarksBucket+"."+native.ReconcileGenKey); err != nil {
		t.Fatalf("the held purge took reconcile-gen too: %v", err)
	}

	const size = 2000
	seq := fanouttest.PutRolesFence(t, ops, size)
	msg, err := ops.Leader(marks).MessageAt(ctx, marks, seq)
	if err != nil || msg.Subject != "$KV."+native.MarksBucket+"."+fanouttest.RolesFenceKey || len(msg.Data) != size {
		t.Fatalf("the roles fence reads %s of %d bytes, %v; want %d bytes on %s", msg.Subject, len(msg.Data), err, size, fanouttest.RolesFenceKey)
	}
}

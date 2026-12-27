package testnats_test

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
)

// write stores a record on the fence's subject under id, and answers its sequence.
func (r heldRig) write(t *testing.T, ctx context.Context, subject, id string) uint64 {
	t.Helper()
	ack, err := r.untilAnswered(ctx, &natsgo.Msg{Subject: subject, Data: []byte("fence"), Header: natsgo.Header{jetstream.MsgIDHeader: {id}}})
	if err != nil {
		t.Fatal(err)
	}
	return ack.Sequence
}

// late is a copy that names the fence at seq of subject, and answers whether the stream stored it.
func (r heldRig) late(t *testing.T, ctx context.Context, key, subject string, seq uint64) bool {
	t.Helper()
	_, err := r.untilAnswered(ctx, &natsgo.Msg{Subject: copyOf(key), Data: []byte("late"), Header: natsgo.Header{
		jetstream.MsgIDHeader: {key + ":late"}, expectSeq: {strconv.FormatUint(seq, 10)}, expectOnSub: {subject},
	}})
	return err == nil
}

func (r heldRig) loseAndRestore(t *testing.T, ctx context.Context, snap testnats.StreamSnapshot) {
	t.Helper()
	// One lost answer must not use up ctx: a second delete of a stream that is gone says so.
	for {
		one, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := r.js.DeleteStream(one, heldStream)
		cancel()
		if err == nil || errors.Is(err, jetstream.ErrStreamNotFound) {
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("delete the stream: %v", err)
		}
		t.Logf("delete the stream again: %v", err)
	}
	restoring, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := testnats.RestoreStream(restoring, r.conn, heldStream, snap); err != nil {
		t.Fatal(err)
	}
}

// A store that comes back from a backup still holds the fence of a try made before the backup, so
// it takes that try's late copy until something moves the fence.
func TestARestoredFenceIsMovedBeforeItsLateCopyIsRefused(t *testing.T) {
	for _, moved := range []bool{false, true} {
		t.Run("moved="+strconv.FormatBool(moved), func(t *testing.T) {
			r := startHeldRig(t, time.Hour)
			ctx := testnats.Context(t)
			seq := r.write(t, ctx, fenceOf("kept"), "kept:fence-1")
			snap, err := testnats.SnapshotStream(ctx, r.conn, heldStream)
			if err != nil {
				t.Fatal(err)
			}
			r.loseAndRestore(t, ctx, snap)
			if moved {
				r.write(t, ctx, fenceOf("kept"), "kept:restored")
			}
			if stored := r.late(t, ctx, "kept", fenceOf("kept"), seq); stored == moved {
				t.Fatalf("with the fence moved %t, the late copy was stored %t", moved, stored)
			}
		})
	}
}

// A restored store gives the sequences after its backup out again, so a new fence can carry the
// number of a lost one. A fence subject that names its store tells the two apart.
func TestALostFencesNumberComesBackOnlyUnderItsOwnStore(t *testing.T) {
	for _, named := range []bool{false, true} {
		t.Run("named="+strconv.FormatBool(named), func(t *testing.T) {
			r := startHeldRig(t, time.Hour)
			ctx := testnats.Context(t)
			lost, renewed := fenceOf("again"), fenceOf("again")
			if named {
				lost, renewed = fenceOf("store-1.again"), fenceOf("store-2.again")
			}
			r.write(t, ctx, fenceOf("other"), "other:fence-1")
			snap, err := testnats.SnapshotStream(ctx, r.conn, heldStream)
			if err != nil {
				t.Fatal(err)
			}
			before := r.write(t, ctx, lost, "again:fence-1")
			r.loseAndRestore(t, ctx, snap)
			if after := r.write(t, ctx, renewed, "again:fence-2"); after != before {
				t.Fatalf("the restored store gave the new fence %d, not the lost fence's %d, so this shows nothing", after, before)
			}
			if stored := r.late(t, ctx, "again", lost, before); stored == named {
				t.Fatalf("with the store named %t, the late copy was stored %t", named, stored)
			}
		})
	}
}

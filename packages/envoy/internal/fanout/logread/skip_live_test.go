//go:build natslive && unix

package logread

import (
	"errors"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/testwait"
)

func plantConsumerSkip(t *testing.T, rig liveRig, r *Reader, from uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := rig.js.DeleteConsumer(ctx, "LOG", r.consumer); err != nil {
		t.Fatal(err)
	}
	consumer, err := rig.js.CreateConsumer(ctx, "LOG", jetstream.ConsumerConfig{
		DeliverPolicy: jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:   from,
		AckPolicy:     jetstream.AckNonePolicy,
		MemoryStorage: true,
		Replicas:      1,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.handle, r.consumer = consumer, consumer.CachedInfo().Name
	r.deliverySeq = 0
}

func TestLiveReaderFillsConsumerSkipFromLeader(t *testing.T) {
	for _, from := range []uint64{1, 3} {
		t.Run(fmt.Sprintf("from_%d", from), func(t *testing.T) {
			rig := newLiveRig(t)
			rig.publish(t, 6)
			r := openReader(t, rig, from)
			if from == 3 {
				got, err := r.Next(testwait.Context(t))
				if err != nil || got.Seq != 3 {
					t.Fatalf("first: %+v %v", got, err)
				}
				r.endBatch()
				from++
			}
			plantConsumerSkip(t, rig, r, 6)
			for seq := from; seq <= 6; seq++ {
				got, err := r.Next(testwait.Context(t))
				if err != nil || got.Seq != seq || got.StoredAt == 0 {
					t.Fatalf("recovered %d: %+v %v", seq, got, err)
				}
			}
			if r.Dropped() != 0 {
				t.Fatalf("own skip counted as dropped: %d", r.Dropped())
			}
		})
	}
}

func TestLiveReaderReportsOnlyLeaderConfirmedHole(t *testing.T) {
	rig := newLiveRig(t)
	rig.publish(t, 6)
	for _, seq := range []uint64{3, 4} {
		if err := rig.stream.DeleteMsg(testwait.Context(t), seq); err != nil {
			t.Fatal(err)
		}
	}
	r := openReader(t, rig, 2)
	plantConsumerSkip(t, rig, r, 6)
	got, err := r.Next(testwait.Context(t))
	if err != nil || got.Seq != 2 {
		t.Fatalf("retained skipped message: %+v %v", got, err)
	}
	_, err = r.Next(testwait.Context(t))
	var hole *Hole
	if !errors.As(err, &hole) || hole.First != 3 || hole.Last != 4 {
		t.Fatalf("leader-confirmed hole: %+v %v", hole, err)
	}
}

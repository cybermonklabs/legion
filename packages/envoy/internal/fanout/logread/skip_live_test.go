//go:build natslive

package logread

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/unanswered"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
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
	r.consumer = consumer.CachedInfo().Name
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

func TestLiveASkippedMessageWithABrokenHeaderIsTheOneThatADeliveryGives(t *testing.T) {
	rig := newLiveRig(t)
	seed, _ := testnats.User(t)
	rig.publish(t, 1)
	testnats.PublishHeaderBlock(t, rig.conn.ConnectedUrl(), seed, "notifications.test", []byte("NATS/1.0\r\nno colon\r\n\r\n"), []byte("broken header"))
	rig.publish(t, 1)
	delivering, skipping := openReader(t, rig, 1), openReader(t, rig, 1)
	plantConsumerSkip(t, rig, skipping, 3)
	for seq := uint64(1); seq <= 3; seq++ {
		delivered, err := delivering.Next(testwait.Context(t))
		if err != nil || delivered.Seq != seq || (delivered.Header == nil) != (seq == 2) {
			t.Fatalf("delivery %d: %+v, %v", seq, delivered, err)
		}
		read, err := skipping.Next(testwait.Context(t))
		if err != nil {
			t.Fatalf("message %d, which the server skipped, ended the reading: %v", seq, err)
		}
		if !reflect.DeepEqual(read, delivered) {
			t.Errorf("the leader's message %d is %+v, want the delivered one, %+v", seq, read, delivered)
		}
	}
}

func TestLiveReaderReportsOnlyLeaderConfirmedHole(t *testing.T) {
	rig := newLiveRig(t)
	rig.publish(t, 5)
	rig.deleteThenPublish(t, 6, 3, 4)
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

func TestLiveAMessageThatTheServerCannotLoadIsAHole(t *testing.T) {
	rig := newOneServerRig(t)
	rig.publish(t, 6)
	rig.takeRequests(t, func(target string, req *nats.Msg) bool {
		if target != apiGet+"LOG" || string(req.Data) != `{"seq":4}` {
			return false
		}
		_ = req.Respond([]byte(`{"error":{"code":500,"err_code":10051,"description":"the message block does not open"}}`))
		return true
	})
	r := openReader(t, rig, 3)
	plantConsumerSkip(t, rig, r, 6)
	if got, err := r.Next(testwait.Context(t)); err != nil || got.Seq != 3 {
		t.Fatalf("the message before it: %d, %v", got.Seq, err)
	}
	_, err := r.Next(testwait.Context(t))
	var hole *Hole
	if !errors.As(err, &hole) || hole.First != 4 || hole.Last != 4 {
		t.Fatalf("a message that the server cannot load ends the read with %v, want a hole at 4", err)
	}
}

func TestLiveAReadThatGetsAnotherReadsAnswerIsAskedAgain(t *testing.T) {
	rig := newOneServerRig(t)
	rig.publish(t, 6)
	rig.crossFirst(t, apiGet+"LOG", apiGet+"LOG", `{"seq":5}`)
	r := openReader(t, rig, 3)
	plantConsumerSkip(t, rig, r, 6)
	for seq := uint64(3); seq <= 6; seq++ {
		if got, err := r.Next(testwait.Context(t)); err != nil || got.Seq != seq {
			t.Fatalf("the reader gave message %d (%v), want %d after a read that got the answer to a read of 5", got.Seq, err, seq)
		}
	}
}

func TestLiveAReaderTakesNoOtherStreamForItsLog(t *testing.T) {
	rig := newOneServerRig(t)
	if _, err := rig.js.CreateStream(testwait.Context(t), jetstream.StreamConfig{Name: "OTHER", Subjects: []string{"other"}, Metadata: map[string]string{bus.StreamIDMetadataKey: "another-identity"}}); err != nil {
		t.Fatal(err)
	}
	rig.crossFirst(t, "$JS.API.STREAM.INFO.LOG", "$JS.API.STREAM.INFO.OTHER", "")
	if _, err := Open(testwait.Context(t), rig.js, "LOG", 1); !unanswered.Is(err) {
		t.Fatalf("Open got another stream's state and answers %v, want a missing answer", err)
	}
	if info, err := openReader(t, rig, 1).Info(testwait.Context(t)); err != nil || info.LogID != "log-identity" {
		t.Fatalf("the log's state: %+v, %v", info, err)
	}
}

func TestLiveTheLogsStateIsTakenFromItsLeaderAlone(t *testing.T) {
	rig := newOneServerRig(t)
	rig.publish(t, 3)
	member := testnats.StartStartingMember(t, rig.conn.ConnectedUrl(), "LOG")
	conn := testnats.Connect(t, member.URL())
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	member.Answers(func(bool) bool { return true })
	if info, err := ReadInfo(ctx, js, "LOG"); !errors.Is(err, bus.ErrNotFromLeader) {
		t.Fatalf("a member that has just started says that the log goes from %d to %d (%v), want no answer", info.First, info.Last, err)
	}
	if _, err := Open(ctx, js, "LOG", 1); !errors.Is(err, bus.ErrNotFromLeader) {
		t.Fatalf("a reader opens by the answer of a member that has just started: %v", err)
	}
	member.Answers(nil)
	if info, err := ReadInfo(ctx, js, "LOG"); err != nil || info.First != 1 || info.Last != 3 || info.Lead.Server == "" {
		t.Fatalf("the leader says that the log goes from %d to %d under %+v (%v), want 1 to 3", info.First, info.Last, info.Lead, err)
	}
}

func TestLiveAReaderTakesNoOtherConsumerForItsOwn(t *testing.T) {
	rig := newOneServerRig(t)
	rig.publish(t, 2)
	if _, err := rig.js.CreateConsumer(testwait.Context(t), "LOG", jetstream.ConsumerConfig{Name: "other", AckPolicy: jetstream.AckNonePolicy}); err != nil {
		t.Fatal(err)
	}
	rig.crossFirst(t, apiCreate+"LOG.", "$JS.API.CONSUMER.INFO.LOG.other", "")
	if _, err := Open(testwait.Context(t), rig.js, "LOG", 1); !unanswered.Is(err) {
		t.Fatalf("Open got another reader's consumer and answers %v, want a missing answer", err)
	}
	testwait.Eventually(t, "the consumer whose making got another's answer is gone", func() bool {
		var names []string
		for name := range rig.stream.ConsumerNames(testwait.Context(t)).Name() {
			names = append(names, name)
		}
		return slices.Equal(names, []string{"other"})
	})
	if got, err := openReader(t, rig, 1).Next(testwait.Context(t)); err != nil || got.Seq != 1 {
		t.Fatalf("the next reader's first message: %d, %v", got.Seq, err)
	}
}

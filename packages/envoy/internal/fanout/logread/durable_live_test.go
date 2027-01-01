//go:build natslive

package logread

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

func provision(t *testing.T, rig liveRig, slice int) string {
	t.Helper()
	js, err := rig.conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	for _, reader := range topology.FanoutLogReaders() {
		if reader.Consumer.Config.Durable == topology.FanoutOldLogReaderName(slice) {
			cfg := reader.Consumer.Config
			if _, err := js.AddConsumer("LOG", &cfg); err != nil {
				t.Fatal(err)
			}
			return cfg.Durable
		}
	}
	t.Fatalf("no old-log reader is declared for slice %d", slice)
	return ""
}

func openDurable(t *testing.T, rig liveRig, name string, from uint64, opts ...Option) *Reader {
	t.Helper()
	r, err := OpenDurable(testwait.Context(t), rig.js, "LOG", name, from, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	return r
}

func nextWithin(ctx context.Context, r *Reader) (route.Message, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return r.Next(ctx)
}

func readThrough(t *testing.T, r *Reader, from, through uint64, broken string) {
	t.Helper()
	ctx := testwait.Context(t)
	for seq := from; seq <= through; seq++ {
		m, err := nextWithin(ctx, r)
		for errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			m, err = nextWithin(ctx, r)
		}
		if err != nil || m.Seq != seq {
			t.Fatalf("%s: got %d, want %d: %v", broken, m.Seq, seq, err)
		}
	}
}

func TestLiveDurableStartsWhereItIsSet(t *testing.T) {
	rig := newLiveRig(t)
	rig.publish(t, 6)
	name := provision(t, rig, 0)
	calls, err := rig.conn.SubscribeSync("$JS.API.>")
	if err != nil {
		t.Fatal(err)
	}
	for _, from := range []uint64{5, 2} {
		r := openDurable(t, rig, name, from)
		readThrough(t, r, from, 6, "a reading of a durable left its chosen start")
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := rig.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	seen, _, err := calls.Pending()
	if err != nil {
		t.Fatal(err)
	}
	if seen == 0 {
		t.Fatal("the audit of the durable readings' calls saw no call")
	}
	for range seen {
		call, err := calls.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		granted := false
		for _, name := range []string{"STREAM.INFO.", "STREAM.MSG.GET.", "CONSUMER.RESET.", "CONSUMER.MSG.NEXT."} {
			granted = granted || strings.HasPrefix(call.Subject, "$JS.API."+name)
		}
		if !granted {
			t.Fatalf("a durable reading made a call that its account is not granted: %s", call.Subject)
		}
	}
	if err := calls.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.js.Consumer(testwait.Context(t), "LOG", name); err != nil {
		t.Fatalf("Close took the provisioned reader away: %v", err)
	}
	quick, err := jetstream.New(rig.conn, jetstream.WithDefaultTimeout(100*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
	defer cancel()
	if _, err := OpenDurable(ctx, quick, "LOG", "not-provisioned", 2); err == nil || !strings.Contains(err.Error(), "not-provisioned") || ctx.Err() != nil {
		t.Fatalf("a reset that nobody answers: %v, and the caller's own deadline: %v", err, ctx.Err())
	}
	for from, durable := range map[uint64]string{0: name, 1: "", 8: name} {
		if _, err := OpenDurable(testwait.Context(t), rig.js, "LOG", durable, from); err == nil {
			t.Fatalf("durable %q opened from %d", durable, from)
		}
	}
	waiting := openDurable(t, rig, name, 7)
	rig.publish(t, 1)
	readThrough(t, waiting, 7, 7, "a reading from the log's next number")
	rig.deleteThenPublish(t, 8, 1, 2)
	below := openDurable(t, rig, name, 1)
	_, err = below.Next(testwait.Context(t))
	var hole *Hole
	if !errors.As(err, &hole) || hole.First != 1 || hole.Last != 2 {
		t.Fatalf("a start below the log's first number: %v, want the hole 1 through 2", err)
	}
}

func TestLiveDurableTakesNoOtherAnswerForItsReset(t *testing.T) {
	cluster := newLiveRig(t)
	cluster.publish(t, 6)
	name, other := provision(t, cluster, 0), provision(t, cluster, 1)
	for request, asked := range map[string]string{"another reader's reset": "$JS.API.CONSUMER.RESET.LOG." + other, "a read": apiGet + "LOG"} {
		t.Run(request, func(t *testing.T) {
			rig := cluster
			rig.crossFirst(t, "$JS.API.CONSUMER.RESET.LOG."+name, asked, `{"seq":5}`)
			if _, err := OpenDurable(testwait.Context(t), rig.js, "LOG", name, 5); !unanswered.Is(err) {
				t.Fatalf("OpenDurable got the answer to %s and answers %v, want a missing answer", request, err)
			}
			readThrough(t, openDurable(t, cluster, name, 5), 5, 6, "a reading after a reset that got the answer to "+request)
		})
	}
}

func TestLiveDurableEndsTheEarlierReading(t *testing.T) {
	rig := newLiveRig(t)
	for slice, test := range []struct {
		name               string
		read, laterStart   uint64
		undecided          bool
		published, through uint64
	}{
		{name: "its_numbers_start_again", read: 3, laterStart: 1, published: 3, through: 6},
		{name: "it_received_nothing_yet", read: 0, laterStart: 2, published: 3, through: 6},
		{name: "both_start_at_one_number", read: 0, laterStart: 4, undecided: true, published: 3, through: 6},
	} {
		t.Run(test.name, func(t *testing.T) {
			name := provision(t, rig, slice)
			first := uint64(slice*6 + 1)
			rig.publish(t, 3)
			earlier := openDurable(t, rig, name, first+3-test.read, WithWindow(3))
			readThrough(t, earlier, first+3-test.read, first+2, "the earlier reading")
			calls, err := rig.conn.SubscribeSync("$JS.API.CONSUMER.MSG.NEXT.LOG." + name)
			if err != nil {
				t.Fatal(err)
			}
			if err := rig.conn.Flush(); err != nil {
				t.Fatal(err)
			}
			type result struct {
				seq uint64
				err error
			}
			ended := make(chan result, 1)
			go func() {
				m, err := earlier.Next(testwait.Context(t))
				ended <- result{m.Seq, err}
			}()
			if _, err := calls.NextMsgWithContext(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			start := first + test.laterStart - 1
			later := openDurable(t, rig, name, start, WithWindow(3))
			rig.publish(t, int(test.published))
			end := testwait.Receive(t, "the earlier reading to end", ended)
			switch {
			case test.undecided:
				if end.err != nil || end.seq != first+3 {
					t.Fatalf("a delivery at the start of both readings: %+v", end)
				}
			case end.err == nil:
				t.Fatalf("the earlier reading returned message %d of the later reading", end.seq)
			case !errors.Is(end.err, ErrSetBack) || earlier.Dropped() == 0:
				t.Fatalf("the earlier reading ended with %v and counted %d foreign deliveries", end.err, earlier.Dropped())
			}
			readThrough(t, later, start, first+test.through-1, "the later reading lost what the earlier one was sent")
		})
	}
}

func TestLiveDurableJumpIsReadAtTheLeader(t *testing.T) {
	rig := newLiveRig(t)
	for slice, test := range []struct {
		name   string
		place  uint64
		window int
	}{
		{"a_later_first_delivery", 5, DefaultWindow},
		{"a_place_at_the_end", 7, DefaultWindow},
		{"a_place_above_the_end", 12, DefaultWindow},
		{"a_far_first_delivery", 5, 2},
		{"a_far_place_above_the_end", 12, 2},
	} {
		if !t.Run(test.name, func(t *testing.T) {
			name := provision(t, rig, slice)
			base := uint64(slice * 7)
			rig.publish(t, 6)
			r := openDurable(t, rig, name, base+2, WithWindow(test.window))
			if _, err := rig.js.ResetConsumerToSequence(testwait.Context(t), "LOG", name, base+test.place); err != nil {
				t.Fatal(err)
			}
			readThrough(t, r, base+2, base+6, "a reading counts from its first delivery and not from its start")
			rig.publish(t, 1)
			readThrough(t, r, base+7, base+7, "a reading stalled behind a place that is too high")
			if r.Dropped() > 1 {
				t.Fatalf("one jump set the reader back again: %d dropped", r.Dropped())
			}
		}) {
			return
		}
	}
}

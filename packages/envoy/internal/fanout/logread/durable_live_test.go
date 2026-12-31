//go:build natslive

package logread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/fanout/route"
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
	if err := calls.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
	for seen, _, _ := calls.Pending(); seen > 0; seen-- {
		call, err := calls.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			break
		}
		granted := false
		for _, name := range []string{"STREAM.INFO.", "STREAM.MSG.GET.", "CONSUMER.RESET.", "CONSUMER.MSG.NEXT."} {
			granted = granted || strings.HasPrefix(call.Subject, "$JS.API."+name)
		}
		if !granted {
			t.Fatalf("a durable reading made a call that its account is not granted: %s", call.Subject)
		}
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
	for _, seq := range []uint64{1, 2} {
		if err := rig.stream.DeleteMsg(testwait.Context(t), seq); err != nil {
			t.Fatal(err)
		}
	}
	below := openDurable(t, rig, name, 1)
	_, err = below.Next(testwait.Context(t))
	var hole *Hole
	if !errors.As(err, &hole) || hole.First != 1 || hole.Last != 2 {
		t.Fatalf("a start below the log's first number: %v, want the hole 1 through 2", err)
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

type placeRead struct {
	*jetstream.ConsumerInfo
	err error
}

func (p placeRead) led() bool { return p.err == nil && p.Cluster != nil && p.Cluster.Leader != "" }

func TestLiveDurableSurvivesAServerThatMissedTheReset(t *testing.T) {
	rig := newLiveRig(t, func(o *nats.Options) error {
		o.AllowReconnect, o.MaxReconnect, o.ReconnectWait = true, -1, 50*time.Millisecond
		return nil
	})
	bound := testwait.Context(t)
	within := func(ask func(ctx context.Context) error) error {
		ctx, cancel := context.WithTimeout(bound, 2*time.Second)
		defer cancel()
		return ask(ctx)
	}
	name := provision(t, rig, 0)
	rig.publish(t, 20)
	before := openDurable(t, rig, name, 1)
	readThrough(t, before, 1, 20, "the reading before the reset")
	readPlace := func() (place placeRead) {
		place.err = within(func(ctx context.Context) error {
			consumer, err := rig.js.Consumer(ctx, "LOG", name)
			if err == nil {
				place.ConsumerInfo = consumer.CachedInfo()
			}
			return err
		})
		return place
	}
	info := testwait.Until(t, "every server to hold the reader's place", func() (placeRead, bool) {
		info := readPlace()
		if !info.led() || info.Delivered.Stream != 20 || len(info.Cluster.Replicas) != 2 {
			return info, false
		}
		for _, replica := range info.Cluster.Replicas {
			if !replica.Current || replica.Lag != 0 {
				return info, false
			}
		}
		return info, true
	})
	away := rig.cluster.Member(info.Cluster.Replicas[0].Name)
	rig.cluster.Servers[away].Stop(t)
	r := testwait.Until(t, "the reader to be set back while a server is away", func() (r *Reader, opened bool) {
		err := within(func(ctx context.Context) (err error) {
			r, err = OpenDurable(ctx, rig.js, "LOG", name, 5, WithWindow(4))
			return err
		})
		return r, err == nil
	})
	t.Cleanup(func() { _ = r.Close() })
	readThrough(t, r, 5, 8, "the reading after the reset")
	for i, server := range rig.cluster.Servers {
		if i != away {
			server.Stop(t)
		}
	}
	for _, server := range rig.cluster.Servers {
		server.Start(t)
	}
	rig.cluster.AwaitReady(t)
	request, err := json.Marshal(map[string]any{"placement": map[string]string{"preferred": rig.cluster.Name(away)}})
	if err != nil {
		t.Fatal(err)
	}
	led := testwait.Until(t, "the server that missed the reset to lead the reader", func() (placeRead, bool) {
		info := readPlace()
		if info.led() && info.Cluster.Leader != rig.cluster.Name(away) {
			_ = within(func(ctx context.Context) error {
				_, err := rig.conn.RequestWithContext(ctx, "$JS.API.CONSUMER.LEADER.STEPDOWN.LOG."+name, request)
				return err
			})
		}
		return info, info.led() && info.Cluster.Leader == rig.cluster.Name(away)
	})
	t.Logf("the server that missed the reset leads at log number %d, the reading at 8", led.Delivered.Stream)
	testwait.Until(t, "the log to take messages again", func() (error, bool) {
		err := within(func(ctx context.Context) error {
			_, err := rig.js.Publish(ctx, "notifications.test", nil, jetstream.WithExpectLastSequence(20))
			return err
		})
		var refused *jetstream.APIError
		return err, err == nil || errors.As(err, &refused) && refused.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence
	})
	rig.publish(t, 4)
	readThrough(t, r, 9, 25, fmt.Sprintf("a reading followed the place %d of a server that missed its reset", led.Delivered.Stream))
}

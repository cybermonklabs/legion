//go:build natslive

package service

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/copywrite"
	fanoutmetrics "github.com/cybermonklabs/legion/packages/envoy/internal/fanout/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/state"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

// withoutAnswer is a connection whose writes get no answer before end, whether or not the server stores them.
type withoutAnswer struct {
	jetstream.JetStream
	stores       bool
	written, end chan struct{}
}

func (w withoutAnswer) PublishMsg(ctx context.Context, msg *nats.Msg, options ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	if w.stores {
		if _, err := w.JetStream.PublishMsg(ctx, msg, options...); err != nil {
			return nil, err
		}
	}
	close(w.written)
	<-w.end
	return nil, nats.ErrTimeout
}

type counted struct {
	jetstream.JetStream
	writes atomic.Int32
}

func (c *counted) PublishMsg(ctx context.Context, msg *nats.Msg, options ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	c.writes.Add(1)
	return c.JetStream.PublishMsg(ctx, msg, options...)
}

func TestTheNextConnectionsLookForACopyUnderWayAndDoNotSendIt(t *testing.T) {
	conn := testnats.Connect(t, testnats.StartCluster(t, 3).URL())
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.CreateStream(testwait.Context(t), jetstream.StreamConfig{Name: native.MailboxStream, Subjects: []string{native.SessionMailboxPrefix + ">"}, Replicas: 3, AllowDirect: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		session string
		stores  bool
		want    copywrite.Outcome
		cause   copywrite.Cause
		stands  uint64
	}{
		{"ses_absent", false, copywrite.Unknown, copywrite.NoAnswer, 0},
		{"ses_stored", true, copywrite.Stored, copywrite.NoCause, 1},
	} {
		t.Run(row.session, func(t *testing.T) {
			first := withoutAnswer{JetStream: js, stores: row.stores, written: make(chan struct{}), end: make(chan struct{})}
			second := &counted{JetStream: js}
			on := func(write jetstream.JetStream) *Stores {
				return &Stores{Life: &Life{ctx: t.Context(), clock: clock.Real(), until: time.Now().Add(time.Hour)}, Mailboxes: Servers{Write: write, Read: js}, QuietCopies: 1}
			}
			c := newCopying(Values{}, clock.Real())
			number := topology.FanoutSliceOf(row.session)
			s := &copier{of: c, taken: Taken{Slice: number, Claim: func() (state.Owner, bool) { return state.Owner{}, true }}}
			s.values = fanoutmetrics.New(metrics.New(), clock.Real()).Slice(number, nil)
			c.slices[number].Store(s)
			s.Move(on(first))
			writer := s.writer("mailbox")
			t.Cleanup(func() {
				ended, end := context.WithCancel(context.Background())
				end()
				_ = c.writer("mailbox").Close(ended)
			})
			results := make(chan copywrite.Result, 2)
			send := func(seq uint64, id string) {
				writer.Send(route.Copy{Session: row.session, Context: strings.Repeat("a", 64), Kind: native.SessionMailCopyKindMessage, ListSeq: 1, Change: 1, MessageID: strings.Repeat(id, 64), Body: []byte("{}")},
					route.Message{LogID: "log", Seq: seq, StoredAt: 1}, func(r copywrite.Result) { results <- r })
			}
			send(1, "b")
			testwait.Receive(t, "the write without an answer", first.written)
			s.Move(on(second))
			close(first.end)
			if got := testwait.Receive(t, "the copy to have its result", results); got.Answer.Outcome != row.want || got.Cause != row.cause {
				t.Errorf("the copy under way ended with %+v, want the outcome %d for the cause %d", got, row.want, row.cause)
			}
			info, err := stream.Info(testwait.Context(t), jetstream.WithSubjectFilter(native.SessionMailboxPrefix+row.session+".>"))
			if err != nil {
				t.Fatal(err)
			}
			var stood uint64
			for _, copies := range info.State.Subjects {
				stood += copies
			}
			if stood != row.stands || second.writes.Load() != 0 {
				t.Fatalf("the mailbox holds %d copies and the next connection wrote %d times, want %d copies and no write", stood, second.writes.Load(), row.stands)
			}
			writer.Known(row.session, info.State.LastSeq*row.stands, 1)
			send(2, "c")
			if got := testwait.Receive(t, "a copy judged on the next connections", results); got.Answer.Outcome != copywrite.Stored || second.writes.Load() != 1 {
				t.Errorf("a copy judged on the next connections ended with %+v after %d writes, want it stored by one", got, second.writes.Load())
			}
		})
	}
}

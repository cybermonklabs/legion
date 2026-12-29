//go:build natslive

package copywrite

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestLowerNumberHoldsOnlyItsSession(t *testing.T) {
	js, reads := clusterWriter(t)
	w := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	c, m := copyFor("held", strings.Repeat("a", 64), 1)
	if got := send(t, w, c, m); got.Answer.Outcome != Stored {
		t.Fatal(got)
	}
	if _, err := js.Publish(context.Background(), "notifications.envoy.mailbox.session.other."+strings.Repeat("a", 64), nil); err != nil {
		t.Fatal(err)
	}
	w.Known("held", 2, time.Now().UnixNano())
	c.MessageID, m.Seq = "message-2", 2
	if got := send(t, w, c, m); got.Answer.Outcome != Unknown || got.Err == nil {
		t.Fatalf("lower number did not hold session: %+v", got)
	}
	waiting := make(chan Result, 1)
	w.Send(c, m, func(r Result) { waiting <- r })
	c.Session = "passing"
	if got := send(t, w, c, m); got.Answer.Outcome != Stored {
		t.Fatalf("recovery hold blocked another session: %+v", got)
	}
	info, err := reads.StreamInfo("ENVOY_MAILBOXES")
	if err != nil || info.State.Msgs != 3 {
		t.Fatalf("held session wrote again: %+v, %v", info, err)
	}
	w.Known("held", 1, time.Now().UnixNano())
	if got := result(t, waiting); got.Answer.Outcome != Stored || got.Before != 1 {
		t.Fatalf("recovered session did not resume: %+v", got)
	}
	closeWriter(t, w)
}

func TestLostAnswerRaisesThroughInterveningCopies(t *testing.T) {
	js, reads := clusterWriter(t)
	transport := intercepted{JetStream: js}
	var lose sync.Once
	transport.publish = func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		ack, err := js.PublishMsg(ctx, msg, opts...)
		if err != nil {
			return ack, err
		}
		lose.Do(func() {
			other := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
			other.Known("session", ack.Sequence, time.Now().UnixNano())
			c, m := copyFor("session", strings.Repeat("b", 64), 2)
			if got := send(t, other, c, m); got.Answer.Outcome != Stored {
				t.Errorf("intervening copy: %+v", got)
			}
			closeWriter(t, other)
			ack, err = nil, nats.ErrTimeout
		})
		return ack, err
	}
	w := New(transport, Config{MailboxID: "mailbox", QuietOpen: 1})
	c, m := copyFor("session", strings.Repeat("a", 64), 1)
	if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Answer.Seq != 1 {
		t.Fatalf("own copy before intervening copy not found: %+v", got)
	}
	c.MessageID, m.Seq = "message-3", 3
	if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Before != 2 {
		t.Fatalf("known number did not include intervening copy: %+v", got)
	}
	info, err := reads.StreamInfo("ENVOY_MAILBOXES")
	if err != nil || info.State.Msgs != 3 {
		t.Fatalf("lost answer repeated: %+v, %v", info, err)
	}
	closeWriter(t, w)
}

type withoutConditions struct{ nats.JetStreamContext }

func (j withoutConditions) GetLastMsg(stream, subject string, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	raw, err := j.JetStreamContext.GetLastMsg(stream, subject, opts...)
	if err == nil {
		raw.Header.Del(jetstream.ExpectedLastSubjSeqHeader)
		raw.Header.Del(jetstream.ExpectedLastSubjSeqSubjHeader)
	}
	return raw, err
}

func TestLostGapAnswerFindsOwnCopyWithoutTransportHeaders(t *testing.T) {
	js, reads := clusterWriter(t)
	for _, reason := range []string{native.FanoutGapMessageIDTooLong, native.FanoutGapListChainBroken, native.FanoutGapBucketLost} {
		t.Run(reason, func(t *testing.T) {
			var lose sync.Once
			transport := intercepted{JetStream: js}
			transport.publish = func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
				ack, err := js.PublishMsg(ctx, msg, opts...)
				if err == nil {
					lose.Do(func() { ack, err = nil, nats.ErrTimeout })
				}
				return ack, err
			}
			w := New(transport, Config{MailboxID: "mailbox", QuietOpen: 1})
			w.reads = withoutConditions{JetStreamContext: reads}
			defer closeWriter(t, w)
			c, m := copyFor(reason, strings.Repeat("a", 64), 1)
			c.Kind, c.MessageID, c.ListSeq, c.Change = native.CopyKindGap, "", 0, 0
			var err error
			c.Body, err = (native.FanoutGap{Reason: reason, Since: 1}).Encode()
			if err != nil {
				t.Fatal(err)
			}
			before, err := reads.StreamInfo("ENVOY_MAILBOXES")
			if err != nil {
				t.Fatal(err)
			}
			got := send(t, w, c, m)
			after, err := reads.StreamInfo("ENVOY_MAILBOXES")
			if err != nil {
				t.Fatal(err)
			}
			if got.Answer.Outcome != Stored || got.Answer.Seq != before.State.LastSeq+1 || after.State.Msgs != before.State.Msgs+1 {
				t.Fatalf("lost gap was repeated or unresolved: %+v; messages %d -> %d", got, before.State.Msgs, after.State.Msgs)
			}
		})
	}
}

func TestRefusalDropsEveryCoveredWaitingCopy(t *testing.T) {
	js, reads := clusterWriter(t)
	contextID := strings.Repeat("a", 64)
	old := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	for _, seq := range []uint64{10, 20} {
		c, m := copyFor("session", contextID, seq)
		if got := send(t, old, c, m); got.Answer.Outcome != Stored {
			t.Fatal(got)
		}
	}
	closeWriter(t, old)

	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	transport := intercepted{JetStream: js}
	transport.publish = func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		var wait bool
		once.Do(func() { close(entered); wait = true })
		if wait {
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return js.PublishMsg(ctx, msg, opts...)
	}
	w := New(transport, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	done := make(chan Result, 5)
	enqueue := func(seq uint64) {
		c, m := copyFor("session", contextID, seq)
		w.Send(c, m, func(r Result) { done <- r })
	}
	enqueue(10)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first publish did not start")
	}
	enqueue(15)
	gap, gapMessage := copyFor("session", contextID, 15)
	gap.Kind, gap.MessageID = native.CopyKindGap, ""
	var err error
	gap.Body, err = (native.FanoutGap{Reason: native.FanoutGapBucketLost, Since: 1}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	w.Send(gap, gapMessage, func(r Result) { done <- r })
	enqueue(20)
	enqueue(30)
	close(release)
	for i := range 5 {
		got := result(t, done)
		if got.Answer.Outcome != Stored || got.Err != nil {
			t.Fatalf("covered queue result: %+v", got)
		}
		if i == 0 || i == 1 || i == 3 {
			if got.Answer.Seq != 2 || got.Header.LogSeq != 20 || got.Header.MessageID != "message-20" {
				t.Fatalf("covered result does not name standing copy: %+v", got)
			}
		}
		if i == 2 && (got.Copy.Kind != native.CopyKindGap || got.Answer.Seq != 3) {
			t.Fatalf("source watermark suppressed gap: %+v", got)
		}
	}
	info, err := reads.StreamInfo("ENVOY_MAILBOXES")
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != 4 {
		t.Fatalf("refusal repeated covered waiting copies: messages=%d, want 4", info.State.Msgs)
	}
	last, err := reads.GetMsg("ENVOY_MAILBOXES", 4)
	if err != nil {
		t.Fatal(err)
	}
	if last.Header.Get(native.CopyHeaderLogSeq) != "30" || last.Header.Get(native.CopyHeaderMailboxBefore) != "3" {
		t.Fatalf("later copy was not written after gap: %v", last.Header)
	}
	c, m := copyFor("session", contextID, 5)
	m.LogID = "another-log"
	if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Answer.Seq != 5 {
		t.Fatalf("standing copy suppressed another log: %+v", got)
	}
}

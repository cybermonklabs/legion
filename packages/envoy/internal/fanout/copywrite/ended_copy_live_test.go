//go:build natslive

package copywrite

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestCopyAfterAnEndedOneNamesItAsTheOneBefore(t *testing.T) {
	js, reads := clusterWriter(t)
	contextID := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name          string
		older, stands bool
		answer        error
	}{
		{name: "nothing-left"},
		{name: "older-copy-left", older: true},
		{name: "found-by-the-read", answer: nats.ErrTimeout},
		{name: "lagging-leader", stands: true, answer: &jetstream.APIError{Code: 400, ErrorCode: jetstream.JSErrCodeStreamWrongLastSequence, Description: "wrong last sequence: 0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var answered atomic.Bool
			answered.Store(true)
			transport := intercepted{JetStream: js}
			transport.publish = func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
				if !answered.Swap(true) {
					return nil, tc.answer
				}
				return js.PublishMsg(ctx, msg, opts...)
			}
			w := New(transport, Config{MailboxID: "mailbox", QuietOpen: 1})
			defer closeWriter(t, w)
			var left uint64
			if tc.older {
				c, m := copyFor(tc.name, contextID, 1)
				left = send(t, w, c, m).Answer.Seq
			}
			c, m := copyFor(tc.name, contextID, 2)
			own := send(t, w, c, m)
			if own.Answer.Outcome != Stored || own.Before != left {
				t.Fatalf("own copy: %+v, want it stored after %d", own, left)
			}
			condition := own.Answer.Seq
			if !tc.stands {
				condition = left
				if err := reads.DeleteMsg(native.MailboxStream, own.Answer.Seq); err != nil {
					t.Fatal(err)
				}
			}

			answered.Store(tc.answer == nil)
			held, waiting := make(chan Result, 1), make(chan Result, 1)
			c, m = copyFor(tc.name, contextID, 3)
			next, nextMessage := copyFor(tc.name, contextID, 4)
			w.Send(c, m, func(r Result) { held <- r })
			w.Send(next, nextMessage, func(r Result) { waiting <- r })
			if got := result(t, held); got.Answer != (Answer{Outcome: Unknown, Seq: left}) || got.Cause != LowerNumber || got.Before != own.Answer.Seq || got.Err == nil {
				t.Fatalf("copy after an ended one: %+v, want LowerNumber with %d", got, left)
			}
			copies := mailboxCopies(t, reads)
			other, otherMessage := copyFor("other-"+tc.name, contextID, 1)
			if got := send(t, w, other, otherMessage); got.Answer.Outcome != Stored {
				t.Fatalf("held session stopped another one: %+v", got)
			}
			select {
			case got := <-waiting:
				t.Fatalf("held session went on before its caller said so: %+v", got)
			default:
			}
			if got := mailboxCopies(t, reads); got != copies+1 {
				t.Fatalf("held session wrote before its caller said so: %d copies, want %d", got, copies+1)
			}

			w.TakeBack(tc.name)
			if got := result(t, waiting); got.Answer.Outcome != NotSent {
				t.Fatalf("waiting copy was not taken back: %+v", got)
			}
			w.Recover(tc.name, own.Answer.Seq, own.At, condition)
			w.Known(tc.name, own.Answer.Seq, own.At)
			stored := send(t, w, c, m)
			if stored.Answer.Outcome != Stored {
				t.Fatalf("recovered session did not go on: %+v", stored)
			}
			raw, err := reads.GetMsg(native.MailboxStream, stored.Answer.Seq)
			if err != nil {
				t.Fatal(err)
			}
			header, err := native.ParseCopyHeader(raw.Header)
			if err != nil {
				t.Fatal(err)
			}
			if header.MailboxBefore != own.Answer.Seq {
				t.Fatalf("the copy after an ended one names %d as the one before, want %d", header.MailboxBefore, own.Answer.Seq)
			}
			if got := send(t, w, next, nextMessage); got.Answer.Outcome != Stored || got.Before != stored.Answer.Seq {
				t.Fatalf("copy after the recovered one: %+v, want it stored after %d", got, stored.Answer.Seq)
			}
		})
	}
}

func TestRecoveredSessionFindsCopiesThatNameTheEndedOne(t *testing.T) {
	js, reads := clusterWriter(t)
	contextID := strings.Repeat("a", 64)
	var lose atomic.Bool
	transport := intercepted{JetStream: js}
	transport.publish = func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		ack, err := js.PublishMsg(ctx, msg, opts...)
		if err == nil && lose.Swap(false) {
			return nil, nats.ErrTimeout
		}
		return ack, err
	}
	first := New(transport, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, first)
	c, m := copyFor("session", contextID, 1)
	own := send(t, first, c, m)
	if own.Answer.Outcome != Stored {
		t.Fatal(own)
	}
	second := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, second)
	second.Recover("session", own.Answer.Seq, own.At, 0)
	c, m = copyFor("session", contextID, 2)
	last := send(t, second, c, m)
	if last.Answer.Outcome != Stored || last.Before != own.Answer.Seq {
		t.Fatalf("copy on a condition below an own copy that still stands: %+v", last)
	}
	for _, seq := range []uint64{own.Answer.Seq, last.Answer.Seq} {
		if err := reads.DeleteMsg(native.MailboxStream, seq); err != nil {
			t.Fatal(err)
		}
	}

	first.Recover("session", last.Answer.Seq, last.At, 0)
	lose.Store(true)
	c, m = copyFor("session", contextID, 3)
	landed := send(t, first, c, m)
	if landed.Answer.Outcome != Stored || landed.Before != last.Answer.Seq || mailboxCopies(t, reads) != 1 {
		t.Fatalf("lost answer after an ended copy was repeated or unresolved: %+v, copies %d", landed, mailboxCopies(t, reads))
	}

	third := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, third)
	third.Recover("session", last.Answer.Seq, last.At, 0)
	if got := send(t, third, c, m); got.Answer != landed.Answer || mailboxCopies(t, reads) != 1 {
		t.Fatalf("former owner's copy after an ended one was repeated or unresolved: %+v, copies %d", got, mailboxCopies(t, reads))
	}
	c, m = copyFor("session", contextID, 4)
	if got := send(t, third, c, m); got.Answer.Outcome != Stored || got.Before != landed.Answer.Seq {
		t.Fatalf("copy after the former owner's: %+v, want it stored after %d", got, landed.Answer.Seq)
	}
}

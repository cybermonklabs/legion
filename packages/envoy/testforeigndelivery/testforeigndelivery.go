// Package testforeigndelivery hands a reader that pulls from JetStream two messages that its own
// consumer did not deliver, as a server that serves the pull across accounts can. The reader has to be
// in the stream's own account: across accounts the server rewrites the reply of the plain message, so
// the test would not see an answer to it.
package testforeigndelivery

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsconn"
)

const (
	nextAPI    = "$JS.API.CONSUMER.MSG.NEXT."
	ackSubject = "$JS.ACK."
)

// Handed is what one reader's pull was handed.
type Handed struct {
	conn                  *nats.Conn
	plainReply            string
	inbox                 string
	stream, reader, other string
	answers               *nats.Subscription
	acks                  *nats.Subscription
	pulls                 *nats.Subscription
	done                  chan error
}

// OnNextPull waits, beside the test, for the next pull of reader on stream. It then puts two messages
// on that pull's inbox: a plain one, which names no consumer, and the one message that the consumer
// other holds, which the server delivers there for other.
func OnNextPull(t testing.TB, conn *nats.Conn, stream, reader, other string) *Handed {
	t.Helper()
	return onNextPull(t, conn, stream, reader, other, true)
}

// OthersOnNextPull is OnNextPull without the plain message.
func OthersOnNextPull(t testing.TB, conn *nats.Conn, stream, reader, other string) *Handed {
	t.Helper()
	return onNextPull(t, conn, stream, reader, other, false)
}

func onNextPull(t testing.TB, conn *nats.Conn, stream, reader, other string, plain bool) *Handed {
	t.Helper()
	h := &Handed{conn: conn, plainReply: conn.NewInbox(), stream: stream, reader: reader, other: other, done: make(chan error, 1)}
	subscribe := func(subject string) *nats.Subscription {
		sub, err := conn.SubscribeSync(subject)
		if err != nil {
			t.Fatalf("testforeigndelivery: subscribe to %s: %v", subject, err)
		}
		t.Cleanup(func() { _ = sub.Unsubscribe() })
		return sub
	}
	h.answers, h.acks = subscribe(h.plainReply), subscribe(ackSubject+stream+".>")
	h.pulls = subscribe(nextAPI + stream + "." + reader)
	if err := conn.Flush(); err != nil {
		t.Fatalf("testforeigndelivery: flush the subscriptions: %v", err)
	}
	ctx := testwait.Context(t)
	go func() { h.done <- h.hand(ctx, plain) }()
	return h
}

func (h *Handed) hand(ctx context.Context, plain bool) error {
	pull, err := h.pulls.NextMsgWithContext(ctx)
	if err != nil {
		return fmt.Errorf("wait for a pull of %s: %w", h.reader, err)
	}
	h.inbox = pull.Reply
	handed := make(chan *nats.Msg, 16)
	inbox, err := h.conn.ChanSubscribe(h.inbox, handed)
	if err != nil {
		return err
	}
	if plain {
		if err := h.conn.PublishRequest(h.inbox, h.plainReply, []byte("plain")); err != nil {
			return err
		}
	}
	if err := h.conn.PublishRequest(nextAPI+h.stream+"."+h.other, h.inbox, []byte(`{"batch":1}`)); err != nil {
		return err
	}
	for others := ackSubject + h.stream + "." + h.other + "."; ; {
		select {
		case msg := <-handed:
			if !strings.HasPrefix(msg.Reply, others) {
				continue
			}
			if err := inbox.Unsubscribe(); err != nil {
				return err
			}
			return h.conn.FlushWithContext(ctx)
		case <-ctx.Done():
			return fmt.Errorf("wait for the message of %s on the inbox of %s: %w", h.other, h.reader, ctx.Err())
		}
	}
}

// Await returns once the server has put both messages on the pull's inbox, so a message that the test
// stores now reaches the reader after them. By then only the reader listens there: while anyone does,
// the server gives the reader's messages to that pull, also after the reader left it.
func (h *Handed) Await(t testing.TB) {
	t.Helper()
	if err := testwait.Receive(t, "both messages on the inbox of the reader's pull", h.done); err != nil {
		t.Fatalf("testforeigndelivery: %v", err)
	}
}

// AwaitNewInbox returns once the reader pulls for an inbox other than the one that Await saw, as it
// does when it reads on with a new handle of its consumer. Call it after Await.
func (h *Handed) AwaitNewInbox(t testing.TB) {
	t.Helper()
	for ctx := testwait.Context(t); ; {
		pull, err := h.pulls.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("testforeigndelivery: wait for a pull of %s for a new inbox: %v", h.reader, err)
		}
		if pull.Reply != h.inbox {
			h.inbox = pull.Reply
			return
		}
	}
}

// RefusePull sends a malformed pull of the reader's consumer for the inbox that the reader pulls for
// now, so the server answers 400 there. Call it after Await.
func (h *Handed) RefusePull(t testing.TB) {
	t.Helper()
	if err := h.conn.PublishRequest(nextAPI+h.stream+"."+h.reader, h.inbox, []byte(`{"batch":`)); err != nil {
		t.Fatalf("testforeigndelivery: send a malformed pull of %s: %v", h.reader, err)
	}
}

// RequireLeft waits for the reader's answer to its own message and fails the test if that is no
// acknowledgement, if anything answered one of the two messages before it, or if other no longer holds
// its message unacknowledged.
func (h *Handed) RequireLeft(t testing.TB) {
	t.Helper()
	ack, err := h.acks.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("testforeigndelivery: wait for the reader's acknowledgement of its own message: %v", err)
	}
	if strings.HasPrefix(ack.Subject, ackSubject+h.stream+"."+h.other+".") {
		t.Errorf("the reader answered %q to the message that %s delivered", ack.Data, h.other)
	} else if answer := string(ack.Data); answer != "" && answer != "+ACK" {
		t.Errorf("the reader answered %q to its own message, want its acknowledgement", answer)
	}
	if answer, err := h.answers.NextMsg(0); err == nil {
		t.Errorf("the reader answered %q to the message that names no consumer", answer.Data)
	}
	js, err := h.conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.ConsumerInfo(h.stream, h.other, nats.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("testforeigndelivery: read %s: %v", h.other, err)
	}
	if info.NumAckPending != 1 {
		t.Errorf("%s holds %d messages unacknowledged, want its one", h.other, info.NumAckPending)
	}
}

// RequireOneLine fails the test unless log, the text of the reader's log, holds one line for the two
// messages: that of the plain one, which came first, with the reader's names and the reply address.
func (h *Handed) RequireOneLine(t testing.TB, log string) {
	t.Helper()
	var lines []string
	for line := range strings.Lines(log) {
		if strings.Contains(line, natsconn.ForeignDeliveryLine) {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("the reader logged %d lines for the messages it ignored within one minute, want 1: %q", len(lines), lines)
	}
	for _, name := range []string{h.stream, h.reader, h.plainReply, "WARN"} {
		if !strings.Contains(lines[0], name) {
			t.Errorf("the line %q does not name %s", lines[0], name)
		}
	}
}

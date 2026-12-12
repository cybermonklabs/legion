package listenerclient

import (
	"bytes"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

// A relay frame is read whole from its headers, its reply subject and its body, a connection
// probe is told from a frame, and each of the four replies goes out on the frame's reply subject
// as the one word it is. The listener's side is a connection of its own that sends each frame as
// the session relay does, with a reply subject it subscribes; the session's side subscribes the
// relay subject on another, as a session does, so each reply crosses the server. A word that is
// no reply, and a reply to a message with no reply subject, are refused and send nothing: the
// next reply that subject gets is the one sent after the refusal.
func TestAFrameIsReadAndAnsweredWithEachWord(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	listener := testnats.Connect(t, uri)
	session := testnats.Connect(t, uri)
	ctx := testnats.Context(t)
	relaySubject := bus.DeliverSubject("ses-frame")
	frames, err := session.SubscribeSync(relaySubject)
	if err != nil {
		t.Fatalf("subscribe the relay subject: %v", err)
	}
	replySubject := listener.NewRespInbox()
	replies, err := listener.SubscribeSync(replySubject)
	if err != nil {
		t.Fatalf("subscribe the frames' reply subject: %v", err)
	}
	if err := session.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the session's subscription: %v", err)
	}
	if err := listener.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the listener's subscription: %v", err)
	}
	// take sends msg on the relay subject from the listener's side and returns it as the session
	// got it.
	take := func(msg *nats.Msg) *nats.Msg {
		t.Helper()
		if err := listener.PublishMsg(msg); err != nil {
			t.Fatalf("send the message on the relay subject: %v", err)
		}
		got, err := frames.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("the session's copy of the message: %v", err)
		}
		return got
	}
	// answered requires the next reply on the reply subject to be word.
	answered := func(word string) {
		t.Helper()
		reply, err := replies.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("the reply %s: %v", word, err)
		}
		if string(reply.Data) != word {
			t.Fatalf("the reply carries %q, want %q", reply.Data, word)
		}
	}

	storedAt := time.Date(2026, 12, 9, 10, 4, 5, 123456789, time.UTC)
	for i, word := range []string{bus.RelayReplyReceived, bus.RelayReplyProgress, bus.RelayReplyDone, bus.RelayReplyNak} {
		seq := uint64(40 + i)
		body := []byte(`{"event_id":"e-` + word + `"}`)
		sent := nats.NewMsg(relaySubject)
		sent.Reply = replySubject
		sent.Data = body
		sent.Header.Set(HeaderSubject, "notifications.dispatch.issue.LGA-1.comment")
		sent.Header.Set(HeaderStreamSeq, strconv.FormatUint(seq, 10))
		sent.Header.Set(HeaderStreamID, "stream-a")
		sent.Header.Set(HeaderDelivered, "2")
		sent.Header.Set(HeaderStoredAt, storedAt.Format(time.RFC3339Nano))
		sent.Header.Set(HeaderGap, "true")
		m := take(sent)
		if IsConnectionProbe(m) {
			t.Fatalf("the frame of sequence %d reads as a connection probe", seq)
		}
		frame := ReadRelayFrame(m)
		if frame.Subject != "notifications.dispatch.issue.LGA-1.comment" || frame.StreamSeq != seq || frame.StreamID != "stream-a" ||
			frame.Delivered != 2 || !frame.StoredAt.Equal(storedAt) || !frame.Gap || frame.Reply != replySubject || !bytes.Equal(frame.Data, body) {
			t.Fatalf("the frame reads %+v, want subject notifications.dispatch.issue.LGA-1.comment, sequence %d of stream-a, delivered 2, stored at %s, a gap, reply subject %s and body %s",
				frame, seq, storedAt.Format(time.RFC3339Nano), replySubject, body)
		}
		if err := Reply(m, word); err != nil {
			t.Fatalf("answer the frame %s: %v", word, err)
		}
		answered(word)
	}

	// A frame with none of the headers reads as the zero frame but for its reply subject and body.
	bare := nats.NewMsg(relaySubject)
	bare.Reply = replySubject
	bare.Data = []byte("{}")
	bare.Header.Set(HeaderStreamSeq, "not a sequence")
	bare.Header.Set(HeaderStoredAt, "yesterday")
	m := take(bare)
	if frame := ReadRelayFrame(m); frame.Subject != "" || frame.StreamSeq != 0 || frame.StreamID != "" || frame.Delivered != 0 ||
		!frame.StoredAt.IsZero() || frame.Gap || frame.Reply != replySubject || string(frame.Data) != "{}" {
		t.Fatalf("the frame without readable headers reads %+v, want only its reply subject and body", frame)
	}
	if err := Reply(m, "ack"); err == nil {
		t.Fatal("the word ack was sent as a reply to a relay frame")
	}
	if err := Reply(m, bus.RelayReplyDone); err != nil {
		t.Fatalf("answer the frame done after the refused word: %v", err)
	}
	answered(bus.RelayReplyDone)

	// The listener's connection probe carries its one header and no body.
	probe := nats.NewMsg(relaySubject)
	probe.Reply = replySubject
	probe.Header.Set(bus.ConnectionProbeHeader, "1")
	m = take(probe)
	if !IsConnectionProbe(m) {
		t.Fatalf("the connection probe does not read as one: headers %v", m.Header)
	}
	if err := Reply(m, bus.RelayReplyDone); err != nil {
		t.Fatalf("answer the connection probe done: %v", err)
	}
	answered(bus.RelayReplyDone)

	// A frame with no reply subject is answered nothing.
	unanswerable := nats.NewMsg(relaySubject)
	unanswerable.Header.Set(HeaderStreamSeq, "50")
	m = take(unanswerable)
	if err := Reply(m, bus.RelayReplyReceived); err == nil {
		t.Fatal("a reply to a frame with no reply subject was sent")
	}
}

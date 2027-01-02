//go:build natslive

package copywrite

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/internal/testnats"
)

type checkedReads struct {
	nats.JetStreamContext
	before func() error
}

func (r checkedReads) GetLastMsg(stream, subject string, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	if err := r.before(); err != nil {
		return nil, err
	}
	return r.JetStreamContext.GetLastMsg(stream, subject, opts...)
}

func (r checkedReads) GetMsg(stream string, seq uint64, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	if err := r.before(); err != nil {
		return nil, err
	}
	return r.JetStreamContext.GetMsg(stream, seq, opts...)
}

func TestAReadWhoseFirstQuestionHasNoAnswerIsAskedAgain(t *testing.T) {
	js, _ := clusterWriter(t)
	w := New(js, Config{MailboxID: "mailbox"})
	c, m := copyFor("session", strings.Repeat("a", 64), 1)
	stored := send(t, w, c, m).Answer.Seq
	closeWriter(t, w)
	infos := testnats.StartUnansweredRelayOn(t, js.Conn().ConnectedUrl(), "$JS.API.STREAM.INFO.ENVOY_MAILBOXES")
	gets := testnats.StartUnansweredRelayOn(t, infos.URL(), "$JS.API.STREAM.MSG.GET.ENVOY_MAILBOXES")
	conn := testnats.Connect(t, gets.URL())
	t.Cleanup(conn.Close)
	relayed, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	mail, err := NewMailboxes(relayed, "ENVOY_MAILBOXES", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	type back struct {
		name      string
		seq, want uint64
		err       error
	}
	reads := map[string]func() back{
		"the newest entry of a session": func() back {
			got, err := mail.Newest(t.Context(), "session")
			if err != nil {
				return back{err: err}
			}
			return back{seq: got.Sequence, want: stored}
		},
		"an entry by its number": func() back {
			got, err := mail.At(t.Context(), stored)
			if err != nil {
				return back{err: err}
			}
			return back{seq: got.Sequence, want: stored}
		},
		"the newest entry of a session without one": func() back {
			if _, err := mail.Newest(t.Context(), "another"); !errors.Is(err, nats.ErrMsgNotFound) {
				return back{err: fmt.Errorf("%v, want %w", err, nats.ErrMsgNotFound)}
			}
			return back{}
		},
	}
	infos.Arm(1)
	gets.Arm(len(reads))
	ended := make(chan back, len(reads))
	for name, read := range reads {
		go func() { got := read(); got.name = name; ended <- got }()
	}
	const within = 10 * time.Second
	late := time.After(within)
	for range len(reads) {
		select {
		case got := <-ended:
			if got.err != nil || got.seq != got.want {
				t.Errorf("%s: entry %d, %v; want entry %d", got.name, got.seq, got.err, got.want)
			}
			delete(reads, got.name)
		case <-late:
			t.Fatalf("after %s these reads wait for the answer to their first question: %v", within, slices.Collect(maps.Keys(reads)))
		}
	}
}

func TestACopyWaitsForAsLongAsNoServerAnswers(t *testing.T) {
	js, reads := clusterWriter(t)
	var writes, lookups atomic.Int32
	transport := intercepted{JetStream: js, publish: func(ctx context.Context, m *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		switch writes.Add(1) {
		case 1, 2:
			return nil, jetstream.ErrNoStreamResponse
		case 3:
			return nil, &jetstream.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"}
		}
		return js.PublishMsg(ctx, m, opts...)
	}}
	w := New(transport, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	w.mail.reads = checkedReads{reads, func() error {
		switch lookups.Add(1) {
		case 1, 2, 3:
			return nats.ErrNoResponders
		case 4:
			return &nats.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"}
		case 5:
			return &nats.APIError{Code: 500, ErrorCode: 10009, Description: "JetStream cluster can not handle request"}
		}
		return nil
	}}
	c, m := copyFor("session", strings.Repeat("a", 64), 1)
	got := send(t, w, c, m)
	info, err := reads.StreamInfo("ENVOY_MAILBOXES")
	if err != nil {
		t.Fatal(err)
	}
	if got.Answer.Outcome != Stored || got.Answer.Seq != 1 || info.State.Msgs != 1 || writes.Load() != 4 {
		t.Fatalf("a copy that no server answered at first: %+v after %d writes with %d stored, want it stored once at the fourth", got, writes.Load(), info.State.Msgs)
	}
}

func TestEachReadBehindACopyHasItsOwnLimit(t *testing.T) {
	js, reads := clusterWriter(t)
	earlier := New(js, Config{MailboxID: "mailbox"})
	for seq := range uint64(4) {
		c, m := copyFor("session", strings.Repeat("a", 64), seq+1)
		if got := send(t, earlier, c, m); got.Answer.Outcome != Stored {
			t.Fatalf("copy %d: %+v", seq+1, got)
		}
	}
	closeWriter(t, earlier)
	const limit = time.Second
	w := New(js, Config{MailboxID: "mailbox", RequestTimeout: limit})
	defer closeWriter(t, w)
	w.mail.reads = checkedReads{reads, func() error { time.Sleep(limit * 2 / 5); return nil }}
	c, m := copyFor("session", strings.Repeat("a", 64), 5)
	if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Before != 4 {
		t.Fatalf("a copy behind four that are each read in under half the limit: %+v, want it stored after them", got)
	}
}

func TestALateCopyIsRefusedAfterItsSecondWrite(t *testing.T) {
	js, reads := clusterWriter(t)
	var writes atomic.Int32
	var late *nats.Msg
	transport := intercepted{JetStream: js, publish: func(ctx context.Context, m *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		if writes.Add(1) == 1 {
			late = &nats.Msg{Subject: m.Subject, Header: m.Header, Data: m.Data}
			return nil, nats.ErrTimeout
		}
		return js.PublishMsg(ctx, m, opts...)
	}}
	w := New(transport, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	c, m := copyFor("session", strings.Repeat("a", 64), 1)
	if got := send(t, w, c, m); got.Answer.Outcome != Stored {
		t.Fatalf("the second write: %+v", got)
	}
	if _, err := js.PublishMsg(context.Background(), late); err == nil {
		t.Fatal("the first write was stored after the second")
	}
	if info, err := reads.StreamInfo("ENVOY_MAILBOXES"); err != nil || info.State.Msgs != 1 {
		t.Fatalf("the mailbox: %+v, %v; want one copy", info, err)
	}
}

func TestACopyEndsUnwrittenOnceItsSessionIsLostInAWait(t *testing.T) {
	js, reads := clusterWriter(t)
	var writes atomic.Int32
	transport := intercepted{JetStream: js, publish: func(ctx context.Context, m *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		if writes.Add(1) == 1 {
			return nil, jetstream.ErrNoStreamResponse
		}
		return js.PublishMsg(ctx, m, opts...)
	}}
	lost := errors.New("another process has the session")
	var notes []unanswered.Note
	w := New(transport, Config{
		MailboxID: "mailbox", QuietOpen: 1, Owned: func(string) error { return lost },
		Noted: func(_ string, n unanswered.Note) { notes = append(notes, n) },
	})
	c, m := copyFor("session", strings.Repeat("a", 64), 1)
	got := send(t, w, c, m)
	info, err := reads.StreamInfo("ENVOY_MAILBOXES")
	if err != nil {
		t.Fatal(err)
	}
	if got.Answer.Outcome != Unknown || !errors.Is(got.Err, lost) || writes.Load() != 1 || info.State.Msgs != 0 {
		t.Fatalf("a copy whose session is lost in its wait: %+v after %d writes with %d stored, want none written after it", got, writes.Load(), info.State.Msgs)
	}
	if len(notes) != 1 || notes[0].Kind != unanswered.Waited || notes[0].What != "copy" || notes[0].Tries != 1 || notes[0].Took < 10*time.Millisecond {
		t.Fatalf("the copy's notes: %+v, want its one wait", notes)
	}
}

func TestARefusedCopyAsksForNoClaim(t *testing.T) {
	js, _ := clusterWriter(t)
	earlier := New(js, Config{MailboxID: "mailbox"})
	c, m := copyFor("session", strings.Repeat("a", 64), 1)
	if got := send(t, earlier, c, m); got.Answer.Outcome != Stored {
		t.Fatalf("the earlier copy: %+v", got)
	}
	closeWriter(t, earlier)
	var asked atomic.Int32
	w := New(js, Config{MailboxID: "mailbox", Owned: func(string) error { asked.Add(1); return nil }})
	defer closeWriter(t, w)
	c, m = copyFor("session", strings.Repeat("a", 64), 2)
	if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Before != 1 || asked.Load() != 0 {
		t.Fatalf("a copy whose first number is refused: %+v after %d questions for the claim, want it stored after none", got, asked.Load())
	}
}

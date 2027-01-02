//go:build natslive

package copywrite

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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
	c.MessageID, m.Seq = fmt.Sprintf("%064x", 2), 2
	if got := send(t, w, c, m); got.Answer != (Answer{Outcome: Unknown, Seq: 1}) || got.Cause != LowerNumber || got.Err == nil {
		t.Fatalf("lower number did not hold session: %+v", got)
	}
	if got := send(t, w, c, m); got.Answer.Outcome != Unknown || !errors.Is(got.Err, errHeld) {
		t.Fatalf("a held session's copy: %+v, want it to end unwritten", got)
	}
	c.Session = "passing"
	if got := send(t, w, c, m); got.Answer.Outcome != Stored {
		t.Fatalf("recovery hold blocked another session: %+v", got)
	}
	info, err := reads.StreamInfo("ENVOY_MAILBOXES")
	if err != nil || info.State.Msgs != 3 {
		t.Fatalf("held session wrote again: %+v, %v", info, err)
	}
	if !w.Known("held", 1, time.Now().UnixNano()) {
		t.Fatal("Known did not end the hold of an idle session")
	}
	c.Session = "held"
	if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Before != 1 {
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
	c.MessageID, m.Seq = fmt.Sprintf("%064x", 3), 3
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
	for _, reason := range []string{native.FanoutGapStoodStill, native.FanoutGapListChainBroken, native.FanoutGapBeforeFirstCopy} {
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
			w.mail.reads = withoutConditions{JetStreamContext: reads}
			defer closeWriter(t, w)
			c, m := copyFor(reason, strings.Repeat("a", 64), 1)
			c.Kind, c.ListSeq = native.SessionLiveGap, 0
			var err error
			c.Body, err = (native.FanoutGap{Reason: reason, LastLostLogSeq: 50, Since: 1}).Encode()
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
			if got.Answer.Outcome != Stored || got.Answer.Seq != before.State.LastSeq+1 || after.State.Msgs != before.State.Msgs+1 || got.Gap.LastLostLogSeq != 50 || got.Gap.Reason != reason {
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
	done := make(chan Result, 4)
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
	gap, gapMessage := copyFor("session", contextID, 15)
	gap.Kind = native.SessionLiveGap
	var err error
	gap.Body, err = (native.FanoutGap{Reason: native.FanoutGapBeforeFirstCopy, Since: 1}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	w.Send(gap, gapMessage, func(r Result) { done <- r })
	enqueue(20)
	enqueue(30)
	close(release)
	for i := range 4 {
		got := result(t, done)
		if got.Answer.Outcome != Stored || got.Err != nil {
			t.Fatalf("covered queue result: %+v", got)
		}
		if want, covered := map[int]uint64{0: 10, 2: 20}[i]; covered && (got.Answer.Seq != want/10 || got.Header.LogSeq != want || got.Header.MessageID != fmt.Sprintf("%064x", want)) {
			t.Fatalf("covered result does not name its own standing copy, that of %d: %+v", want, got)
		}
		if i == 1 && (got.Copy.Kind != native.SessionLiveGap || got.Answer.Seq != 3) {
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
	if last.Header.Get(native.HeaderLogSeq) != "30" || last.Header.Get(native.HeaderMailboxBefore) != "3" {
		t.Fatalf("later copy was not written after gap: %v", last.Header)
	}
	c, m := copyFor("session", contextID, 5)
	m.LogID = "another-log"
	if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Answer.Seq != 5 {
		t.Fatalf("standing copy suppressed another log: %+v", got)
	}
}

func TestRefusalFloorCoversCopiesQueuedLater(t *testing.T) {
	js, reads := clusterWriter(t)
	contextID := strings.Repeat("a", 64)
	old := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	for _, seq := range []uint64{1, 2} {
		c, m := copyFor("session", contextID, seq)
		if got := send(t, old, c, m); got.Answer.Outcome != Stored {
			t.Fatal(got)
		}
	}
	closeWriter(t, old)
	messages := func() uint64 {
		t.Helper()
		info, err := reads.StreamInfo("ENVOY_MAILBOXES")
		if err != nil {
			t.Fatal(err)
		}
		return info.State.Msgs
	}
	w := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	idle := func() {
		t.Helper()
		w.mu.Lock()
		drained := w.drained
		w.mu.Unlock()
		select {
		case <-drained:
		case <-time.After(5 * time.Second):
			t.Fatal("writer turn did not finish")
		}
	}
	c, m := copyFor("session", contextID, 1)
	if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Answer.Seq != 1 {
		t.Fatalf("refusal did not name the copy that stands: %+v", got)
	}
	idle()
	c, m = copyFor("session", contextID, 2)
	if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Answer.Seq != 2 || messages() != 2 {
		t.Fatalf("copy queued after refusal was written again: %+v, messages %d", got, messages())
	}
	idle()
	w.Known("session", 1, time.Now().UnixNano())
	if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Answer.Seq != 2 || messages() != 2 {
		t.Fatalf("a copy that stands was stored again after a Known below it: %+v, messages %d", got, messages())
	}
	idle()
	c, m = copyFor("session", contextID, 3)
	if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Answer.Seq != 3 || got.Before != 2 {
		t.Fatalf("copy above floor: %+v", got)
	}
	idle()
	w.Known("session", 3, time.Now().UnixNano())
	w.js = intercepted{JetStream: js, publish: func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		return nil, &jetstream.APIError{Code: 400, ErrorCode: jetstream.JSErrCodeStreamWrongLastSequence, Description: "wrong last sequence: 0"}
	}}
	c, m = copyFor("session", contextID, 1)
	if got := send(t, w, c, m); got.Answer.Outcome != Unknown {
		t.Fatalf("Known at or past floor did not end it: %+v", got)
	}
}

func TestAWriteThatIsTriedAgainKeepsNoEntryTwice(t *testing.T) {
	js, _ := clusterWriter(t)
	mail := func(seq uint64) owed {
		return func() (route.Copy, route.Message) { return copyFor("session", strings.Repeat("a", 64), seq) }
	}
	store(t, js, "session", mail(10))
	var writes atomic.Int32
	w := New(intercepted{JetStream: js, publish: func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		if writes.Add(1) <= 5 {
			return nil, &jetstream.APIError{Code: 503, ErrorCode: 10023, Description: "insufficient resources"}
		}
		return js.PublishMsg(ctx, msg, opts...)
	}}, Config{MailboxID: "mailbox"})
	defer closeWriter(t, w)
	w.Known("session", 1, 1)
	c, m := mail(11)()
	got := send(t, w, c, m)
	w.mu.Lock()
	kept := len(w.sessions["session"].read)
	w.mu.Unlock()
	if got.Answer.Outcome != Stored || got.Answer.Seq != 2 || kept > 1 {
		t.Fatalf("a copy stored at its sixth write: %+v; the writer keeps %d entries of a mailbox that held one", got, kept)
	}
}

func TestAnEntryThatCannotBeReadIsNotTheMailboxesEnd(t *testing.T) {
	notLoaded := &nats.APIError{Code: 500, ErrorCode: 10051, Description: "the message block does not open"}
	gap := func() (route.Copy, route.Message) { return gapFor(t, 10, 0, 3) }
	word := func() (route.Copy, route.Message) { return removalWord(t, "ACME", 1) }
	other := func() (route.Copy, route.Message) { return copyFor("other", strings.Repeat("a", 64), 1) }
	for _, tc := range []struct {
		name          string
		lost          func(stream jetstream.Stream, gapAt uint64) error
		missed, times int32
		miss          error
	}{
		{"the gap is found at the second try", nil, 2, 2, nats.ErrMsgNotFound},
		{"the known entry is found at the second try", nil, 1, 2, nats.ErrMsgNotFound},
		{"the server loads the gap at the second try", nil, 2, 2, notLoaded},
		{"the server loads the known entry at the second read", nil, 1, 1, notLoaded},
		{"the known entry is found by the second read", nil, 1, 1, nats.ErrMsgNotFound},
		{"the gap was removed from inside the stream", func(stream jetstream.Stream, gapAt uint64) error {
			return stream.DeleteMsg(context.Background(), gapAt)
		}, 0, 0, nil},
		{"the gap ended with all that stood below it", func(stream jetstream.Stream, gapAt uint64) error {
			return stream.Purge(context.Background(), jetstream.WithPurgeSequence(gapAt+1))
		}, 0, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			js, reads := clusterWriter(t)
			store(t, js, "other", other)
			stood := store(t, js, "session", gap, word)
			if tc.lost != nil {
				stream, err := js.Stream(context.Background(), "ENVOY_MAILBOXES")
				if err != nil {
					t.Fatal(err)
				}
				if err := tc.lost(stream, stood[1]); err != nil {
					t.Fatal(err)
				}
			}
			w := New(js, Config{MailboxID: "mailbox"})
			defer closeWriter(t, w)
			w.Known("session", stood[2], 0)
			var lookups atomic.Int32
			w.mail.reads = checkedReads{reads, func() error {
				if n := lookups.Add(1); n >= tc.missed && n < tc.missed+tc.times {
					return tc.miss
				}
				return nil
			}}
			c, m := gap()
			got := send(t, w, c, m)
			if got.Answer.Outcome != Stored || got.Damaged != 0 {
				t.Errorf("the gap: %+v, want it stored, and no damaged entry", got)
			}
			info, err := reads.StreamInfo("ENVOY_MAILBOXES", &nats.StreamInfoRequest{SubjectsFilter: mailbox("session") + "*"})
			if err != nil {
				t.Fatal(err)
			}
			standing := uint64(0)
			for _, entries := range info.State.Subjects {
				standing += entries
			}
			if standing != 2 {
				t.Fatalf("the mailbox holds %d entries, want the word and one gap", standing)
			}
		})
	}
}

type firstAnswer struct {
	bus.Requester
	answer string
	asked  atomic.Int32
}

func (f *firstAnswer) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if f.asked.Add(1) == 1 {
		return &nats.Msg{Data: []byte(f.answer)}, nil
	}
	return f.Requester.RequestWithContext(ctx, subject, data)
}

func TestOnlyTheStreamsLeaderSaysThatAnEntryIsGone(t *testing.T) {
	const info = `{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"%s","num_replicas":1},"state":{"first_seq":%d,"last_seq":%d},"cluster":{"leader":"n1","replicas":[%s]}}`
	gap := func() (route.Copy, route.Message) { return gapFor(t, 10, 0, 3) }
	word := func() (route.Copy, route.Message) { return removalWord(t, "ACME", 1) }
	for _, tc := range []struct {
		name, stream, others string
		first, last          int
		outcome              Outcome
		cause                Cause
		want                 int
	}{
		{"the leader's stream starts after the known entry", "ENVOY_MAILBOXES", ``, 3, 3, Stored, NoCause, 3},
		{"another server's stream starts after the known entry", "ENVOY_MAILBOXES", `{"name":"n1"}`, 3, 3, Stored, NoCause, 2},
		{"another stream starts after the known entry", "OTHER", ``, 3, 3, Stored, NoCause, 2},
		{"the leader's stream ends before the known entry", "ENVOY_MAILBOXES", ``, 1, 1, Unknown, LowerNumber, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			js, reads := clusterWriter(t)
			stood := store(t, js, "session", gap, word)
			w := New(js, Config{MailboxID: "mailbox"})
			defer closeWriter(t, w)
			w.mail.leader.Requests = &firstAnswer{Requester: w.mail.leader.Requests, answer: fmt.Sprintf(info, tc.stream, tc.first, tc.last, tc.others)}
			w.Known("session", stood[2], 0)
			var lookups atomic.Int32
			w.mail.reads = checkedReads{reads, func() error {
				if lookups.Add(1) == 1 {
					return nats.ErrMsgNotFound
				}
				return nil
			}}
			c, m := gap()
			if got := send(t, w, c, m); got.Answer.Outcome != tc.outcome || got.Cause != tc.cause {
				t.Errorf("the gap: %+v", got)
			}
			if standing := kinds(held(t, reads, "session")); len(standing) != tc.want {
				t.Fatalf("the mailbox holds %q, want %d entries", standing, tc.want)
			}
		})
	}
}

type crossedReads struct {
	nats.JetStreamContext
	other *nats.RawStreamMsg
	asked atomic.Int32
}

func (r *crossedReads) GetLastMsg(stream, subject string, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	if r.asked.Add(1) == 1 {
		return r.other, nil
	}
	return r.JetStreamContext.GetLastMsg(stream, subject, opts...)
}

func (r *crossedReads) GetMsg(stream string, seq uint64, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	if r.asked.Add(1) == 1 {
		return r.other, nil
	}
	return r.JetStreamContext.GetMsg(stream, seq, opts...)
}

func TestAWriteThatGetsAnotherWritesAnswerIsSettled(t *testing.T) {
	message := func(seq uint64) owed {
		return func() (route.Copy, route.Message) { return copyFor("session", strings.Repeat("a", 64), seq) }
	}
	for name, other := range map[string]jetstream.PubAck{
		"of a write to another stream":                 {Stream: "KV_OTHER", Sequence: 77},
		"that names no number above the session's own": {Stream: "ENVOY_MAILBOXES", Sequence: 1},
	} {
		t.Run(name, func(t *testing.T) {
			js, reads := clusterWriter(t)
			known := store(t, js, "session", message(1))[1]
			var writes atomic.Int32
			w := New(intercepted{JetStream: js, publish: func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
				ack, err := js.PublishMsg(ctx, msg, opts...)
				if writes.Add(1) == 1 {
					return &other, nil
				}
				return ack, err
			}}, Config{MailboxID: "mailbox"})
			defer closeWriter(t, w)
			w.Known("session", known, 0)
			store(t, js, "session", message(2))
			c, m := message(3)()
			got := send(t, w, c, m)
			if standing := kinds(held(t, reads, "session")); got.Answer.Outcome != Stored || len(standing) != 3 {
				t.Fatalf("the server refused message 3, and the writer got the answer %s: it reports %+v, and the mailbox holds %q; want messages 1, 2 and 3", name, got, standing)
			}
		})
	}
}

func TestAReadThatGetsAnotherReadsAnswerIsAskedAgain(t *testing.T) {
	gap := func() (route.Copy, route.Message) { return gapFor(t, 10, 0, 3) }
	for _, tc := range []struct {
		name string
		lost bool
	}{{"the read of the known entry", false}, {"the read of the newest entry after a lost answer", true}} {
		t.Run(tc.name, func(t *testing.T) {
			js, reads := clusterWriter(t)
			other, err := reads.GetMsg("ENVOY_MAILBOXES", store(t, js, "other", gap)[1])
			if err != nil {
				t.Fatal(err)
			}
			w := New(intercepted{JetStream: js, publish: func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
				ack, err := js.PublishMsg(ctx, msg, opts...)
				return ack, errors.Join(err, jetstream.ErrNoStreamResponse)
			}}, Config{MailboxID: "mailbox"})
			defer closeWriter(t, w)
			if !tc.lost {
				w.Known("session", store(t, js, "session", gap)[1], 0)
			}
			crossed := &crossedReads{JetStreamContext: reads, other: other}
			w.mail.reads = crossed
			c, m := gap()
			got := send(t, w, c, m)
			if standing := kinds(held(t, reads, "session")); got.Answer.Outcome != Stored || len(standing) != 1 || crossed.asked.Load() < 2 {
				t.Fatalf("%s got the entry of another session: %+v after %d reads, and the mailbox holds %q; want the gap found once", tc.name, got, crossed.asked.Load(), standing)
			}
		})
	}
}

func TestACopyGoesBehindAnEntryThatTheLeaderNeverGivesOut(t *testing.T) {
	js, reads := clusterWriter(t)
	stood := store(t, js, "session", messageUnder("log", 10, 1), messageUnder("log", 11, 1))
	newest := stood[2]
	for _, c := range []struct {
		name     string
		refusals int32
		seq      uint64
		stands   bool
	}{{"nineteen_tries", 2 * 19, 11, true}, {"every_try", 1 << 20, 31, false}} {
		t.Run(c.name, func(t *testing.T) {
			w := New(js, Config{MailboxID: "mailbox"})
			defer closeWriter(t, w)
			w.Known("session", stood[1], 0)
			var asked atomic.Int32
			w.mail.reads = checkedReads{reads, func() error {
				if asked.Add(1) <= c.refusals {
					return nats.ErrMsgNotFound
				}
				return nil
			}}
			message, m := messageUnder("log", c.seq, 1)()
			got := send(t, w, message, m)
			if got.Answer.Outcome != Stored || (got.Answer.Seq == newest) != c.stands || !c.stands && (got.Before != newest || got.Damaged != newest) || c.stands && got.Damaged != 0 {
				t.Fatalf("with no read of entry %d in %s message %d ends as %+v, want it to stand once, in that entry: %t, or right behind it", newest, c.name, c.seq, got, c.stands)
			}
		})
	}
}

type readsWithout struct {
	nats.JetStreamContext
	seq uint64
}

func (r readsWithout) GetMsg(stream string, seq uint64, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	if seq == r.seq {
		return nil, nats.ErrMsgNotFound
	}
	return r.JetStreamContext.GetMsg(stream, seq, opts...)
}

type readsWithoutHeader struct{ readsWithout }

func (r readsWithoutHeader) GetMsg(stream string, seq uint64, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	raw, err := r.JetStreamContext.GetMsg(stream, seq, opts...)
	if err == nil && seq == r.seq {
		raw.Header = nil
	}
	return raw, err
}

func TestAWordGoesPastADamagedEntryOfTheLogBefore(t *testing.T) {
	js, reads := clusterWriter(t)
	stood := store(t, js, "session", messageUnder("log-before", 10, 1), messageUnder("log-before", 11, 1), messageUnder("log-before", 12, 1))
	known, without := stood[3], readsWithout{reads, stood[2]}
	for n, damaged := range []nats.JetStreamContext{without, readsWithoutHeader{without}} {
		w := New(js, Config{MailboxID: "mailbox"})
		defer closeWriter(t, w)
		w.mail.reads = damaged
		w.Known("session", known, 0)
		word, m := removalWord(t, fmt.Sprintf("ACME%d", n), uint64(2*n+1))
		first := send(t, w, word, m)
		if first.Answer.Outcome != Stored || first.Before != known || first.Damaged != stood[2] {
			t.Fatalf("through %T the word ends as %+v, want it stored behind entry %d with the damaged entry %d named", damaged, first, known, stood[2])
		}
		next, m := removalWord(t, fmt.Sprintf("BETA%d", n), uint64(2*n+2))
		got := send(t, w, next, m)
		if got.Answer.Outcome != Stored || got.Before != first.Answer.Seq || got.Damaged != 0 {
			t.Fatalf("through %T the next word ends as %+v, want it stored behind the first one, with no damaged entry named again", damaged, got)
		}
		known = got.Answer.Seq
	}
}

func TestACopyWhoseAnswerIsLostStillNamesTheDamagedEntryBeforeIt(t *testing.T) {
	js, reads := clusterWriter(t)
	stood := store(t, js, "session", messageUnder("log", 10, 1), messageUnder("log", 11, 1))
	w := New(intercepted{JetStream: js, publish: func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		ack, err := js.PublishMsg(ctx, msg, opts...)
		if err == nil {
			err = jetstream.ErrNoStreamResponse
		}
		return ack, err
	}}, Config{MailboxID: "mailbox"})
	defer closeWriter(t, w)
	w.mail.reads = readsWithout{reads, stood[2]}
	w.Known("session", stood[1], 0)
	c, m := messageUnder("log", 12, 1)()
	got := send(t, w, c, m)
	if got.Answer.Outcome != Stored || got.Answer.Seq <= stood[2] || got.Before != stood[2] || got.Damaged != stood[2] {
		t.Fatalf("the copy ends as %+v, want it found in the mailbox behind the damaged entry %d, with that number", got, stood[2])
	}
}

func TestANewestEntryThatOneReadMissesIsReadAgain(t *testing.T) {
	js, reads := clusterWriter(t)
	stood := store(t, js, "session", messageUnder("log", 10, 1))
	w := New(intercepted{JetStream: js, publish: func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		ack, err := js.PublishMsg(ctx, msg, opts...)
		return ack, errors.Join(err, jetstream.ErrNoStreamResponse)
	}}, Config{MailboxID: "mailbox"})
	defer closeWriter(t, w)
	w.Known("session", stood[1], 0)
	var lookups atomic.Int32
	w.mail.reads = checkedReads{reads, func() error {
		if lookups.Add(1) == 1 {
			return nats.ErrMsgNotFound
		}
		return nil
	}}
	c, m := messageUnder("log", 11, 1)()
	got := send(t, w, c, m)
	if standing := kinds(held(t, reads, "session")); got.Answer.Outcome != Stored || len(standing) != 2 {
		t.Fatalf("the read of the newest entry after a lost answer found nothing at first: %+v, and the mailbox holds %q, want the copy found", got, standing)
	}
}

func TestARefusalAtZeroEndsTheCopyAndHoldsItsSession(t *testing.T) {
	js, reads := clusterWriter(t)
	var refused atomic.Int32
	w := New(intercepted{JetStream: js, publish: func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		if strings.HasPrefix(msg.Subject, mailbox("session")) {
			refused.Add(1)
			return nil, &jetstream.APIError{Code: 400, ErrorCode: jetstream.JSErrCodeStreamWrongLastSequence, Description: "wrong last sequence: 0"}
		}
		return js.PublishMsg(ctx, msg, opts...)
	}}, Config{MailboxID: "mailbox", QuietOpen: 1})
	t.Cleanup(w.cancel)
	done := make(chan Result, 1)
	c, m := copyFor("session", strings.Repeat("a", 64), 1)
	w.Send(c, m, func(r Result) { done <- r })
	select {
	case got := <-done:
		if got.Answer.Outcome != Unknown || !errors.Is(got.Err, bus.ErrUnreadableSubject) || refused.Load() != 1 {
			t.Fatalf("the copy whose mailbox the server cannot read: %+v after %d writes, want no answer after one", got, refused.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("the copy whose mailbox the server cannot read has no result after %d writes", refused.Load())
	}
	next, message := copyFor("session", strings.Repeat("a", 64), 2)
	if got := send(t, w, next, message); got.Answer.Outcome != Unknown || !errors.Is(got.Err, errHeld) {
		t.Fatalf("the held session's next copy: %+v, want it to end unwritten", got)
	}
	other, message := copyFor("other", strings.Repeat("a", 64), 3)
	if got := send(t, w, other, message); got.Answer.Outcome != Stored {
		t.Fatalf("another quiet session's copy: %+v", got)
	}
	if standing := held(t, reads, "session"); len(standing) != 0 || refused.Load() != 1 {
		t.Fatalf("the mailbox holds %q after %d writes, want nothing written for the held session", kinds(standing), refused.Load())
	}
}

func TestRefusalFloorDoesNotCoverAnEarlierStay(t *testing.T) {
	js, reads := clusterWriter(t)
	contextID := strings.Repeat("a", 64)
	old := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	c, m := copyFor("session", contextID, 100)
	c.Change = 1
	if got := send(t, old, c, m); got.Answer.Outcome != Stored {
		t.Fatal(got)
	}
	closeWriter(t, old)
	w := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	for seq := uint64(51); seq <= 100; seq++ {
		c, m = copyFor("session", contextID, seq)
		c.Change = 2
		if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Header.Change != 2 || got.Header.LogSeq != seq {
			t.Fatalf("earlier-stay floor suppressed source %d: %+v", seq, got)
		}
	}
	info, err := reads.StreamInfo("ENVOY_MAILBOXES")
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != 51 {
		t.Fatalf("new stay lost sources 51-100: messages=%d, want 51", info.State.Msgs)
	}
}

func TestSettleDoesNotReuseTheSameSourceFromAnEarlierStay(t *testing.T) {
	js, reads := clusterWriter(t)
	contextID := strings.Repeat("a", 64)
	old := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	c, m := copyFor("session", contextID, 100)
	c.Change = 1
	if got := send(t, old, c, m); got.Answer.Outcome != Stored {
		t.Fatal(got)
	}
	closeWriter(t, old)
	w := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	c.Change = 2
	got := send(t, w, c, m)
	info, err := reads.StreamInfo("ENVOY_MAILBOXES")
	if err != nil {
		t.Fatal(err)
	}
	if got.Answer.Outcome != Stored || got.Answer.Seq != 2 || got.Header.Change != 2 || info.State.Msgs != 2 {
		t.Fatalf("settle reused the same source from an earlier stay: %+v messages=%d", got, info.State.Msgs)
	}
}

func TestStayChangeClearsTheRefusalFloor(t *testing.T) {
	js, reads := clusterWriter(t)
	contextID := strings.Repeat("a", 64)
	old := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	c, m := copyFor("session", contextID, 100)
	if got := send(t, old, c, m); got.Answer.Outcome != Stored {
		t.Fatal(got)
	}
	closeWriter(t, old)
	w := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	c, m = copyFor("session", contextID, 100)
	if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Answer.Seq != 1 {
		t.Fatalf("present-stay refusal did not cover source 100: %+v", got)
	}
	c, m = copyFor("session", contextID, 51)
	c.Change = 2
	if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Answer.Seq != 2 || got.Before != 1 || got.Header.Change != 2 {
		t.Fatalf("floor of the earlier stay covered the new stay: %+v", got)
	}
	info, err := reads.StreamInfo("ENVOY_MAILBOXES")
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != 2 {
		t.Fatalf("new stay's source 51 was not written: messages=%d, want 2", info.State.Msgs)
	}
}

func TestGapHeaderKeepsItsIdentity(t *testing.T) {
	js, reads := clusterWriter(t)
	w := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	c, m := copyFor("session", strings.Repeat("a", 64), 90)
	c.Kind, c.Change, c.MessageID = native.SessionLiveGap, 7, strings.Repeat("b", 64)
	m.LogID = "gap-log"
	var err error
	c.Body, err = (native.FanoutGap{Reason: native.FanoutGapListChainBroken, LastLostLogSeq: 50, Since: 1}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	got := send(t, w, c, m)
	if got.Answer.Outcome != Stored || got.Err != nil {
		t.Fatalf("gap identity was not writable: %+v", got)
	}
	raw, err := reads.GetMsg("ENVOY_MAILBOXES", got.Answer.Seq)
	if err != nil {
		t.Fatal(err)
	}
	raw.Header.Del(jetstream.ExpectedLastSubjSeqHeader)
	raw.Header.Del(jetstream.ExpectedLastSubjSeqSubjHeader)
	header, err := native.ParseCopyHeader(raw.Header)
	if err != nil {
		t.Fatal(err)
	}
	if header.LogID != m.LogID || header.Change != c.Change || header.MessageID != c.MessageID || header.Kind != native.SessionLiveGap || header.LogSeq != 0 || header.ListSeq != 0 || header.LogTime != 0 || got.Gap.LastLostLogSeq != 50 {
		t.Fatalf("gap lost its own identity or named a source: %+v", header)
	}
}

func TestInvalidHeaderDoesNotPublish(t *testing.T) {
	js, reads := clusterWriter(t)
	for _, name := range []string{"message-id", "log-seq", "list-seq", "mailbox-before"} {
		t.Run(name, func(t *testing.T) {
			w := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
			defer closeWriter(t, w)
			c, m := copyFor(name, strings.Repeat("a", 64), 1)
			switch name {
			case "message-id":
				c.MessageID = "not-a-digest"
			case "log-seq":
				m.Seq = native.JSONSequenceMax + 1
			case "list-seq":
				c.ListSeq = native.JSONSequenceMax + 1
			case "mailbox-before":
				w.Known(name, native.JSONSequenceMax+1, time.Now().UnixNano())
			}
			if got := send(t, w, c, m); got.Answer.Outcome != Unknown || got.Cause != InvalidCopy || got.Err == nil {
				t.Fatalf("invalid header accepted: %+v", got)
			}
		})
	}
	info, err := reads.StreamInfo("ENVOY_MAILBOXES")
	if err != nil || info.State.Msgs != 0 {
		t.Fatalf("invalid header was published: %+v, %v", info, err)
	}
}

func TestRefusalGapFloorCoversWaitingCopies(t *testing.T) {
	js, reads := clusterWriter(t)
	contextID := strings.Repeat("a", 64)
	old := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	gap, gapMessage := copyFor("session", contextID, 90)
	gap.Kind, gap.MessageID = native.SessionLiveGap, strings.Repeat("b", 64)
	var err error
	gap.Body, err = (native.FanoutGap{Reason: native.FanoutGapListChainBroken, LastLostLogSeq: 50, Since: 1}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	if got := send(t, old, gap, gapMessage); got.Answer.Outcome != Stored {
		t.Fatal(got)
	}
	closeWriter(t, old)

	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	transport := intercepted{JetStream: js}
	transport.publish = func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		var held bool
		once.Do(func() { close(entered); held = true })
		if held {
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
	done := make(chan Result, 3)
	for _, seq := range []uint64{40, 50, 51} {
		c, m := copyFor("session", contextID, seq)
		w.Send(c, m, func(r Result) { done <- r })
		if seq == 40 {
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("first copy did not reach the gap's condition")
			}
		}
	}
	close(release)
	for _, seq := range []uint64{40, 50} {
		got := result(t, done)
		if got.Answer.Outcome != Stored || got.Answer.Seq != 1 || got.Header.Kind != native.SessionLiveGap || got.Header.LogID != "log" || got.Header.Change != 1 || got.Header.MessageID != gap.MessageID || got.Header.LogSeq != 0 || got.Copy.MessageID != fmt.Sprintf("%064x", seq) || got.Gap.LastLostLogSeq != 50 {
			t.Fatalf("gap floor did not cover source %d with the standing gap: %+v", seq, got)
		}
	}
	got := result(t, done)
	if got.Answer.Outcome != Stored || got.Answer.Seq != 2 || got.Before != 1 || got.Header.LogSeq != 51 || got.Header.Kind != native.SessionMailCopyKindMessage {
		t.Fatalf("source above gap floor was not copied: %+v", got)
	}
	info, err := reads.StreamInfo("ENVOY_MAILBOXES")
	if err != nil || info.State.Msgs != 2 {
		t.Fatalf("gap-covered sources were written: %+v, %v", info, err)
	}
}

func TestGapFloorNeedsItsStayLogAndLostNumber(t *testing.T) {
	js, reads := clusterWriter(t)
	contextID := strings.Repeat("a", 64)
	for _, name := range []string{"earlier-stay", "another-log", "unknown-last-lost", "stored-before-the-message", "missing-change", "bad-change"} {
		t.Run(name, func(t *testing.T) {
			header := native.CopyHeader{MailboxID: "mailbox", LogID: "log", Change: 1, MessageID: strings.Repeat("a", 64), Kind: native.SessionLiveGap}
			gap := native.FanoutGap{Reason: native.FanoutGapListChainBroken, LastLostLogSeq: 50, Since: 1}
			switch name {
			case "earlier-stay":
				header.Change = 0
			case "another-log":
				header.LogID = "old-log"
			case "unknown-last-lost":
				gap.LastLostLogSeq = 0
			}
			lines, err := header.Encode()
			if err != nil {
				t.Fatal(err)
			}
			switch name {
			case "missing-change":
				delete(lines, native.HeaderChange)
			case "bad-change":
				lines[native.HeaderChange] = []string{"not-a-change"}
			}
			body, err := gap.Encode()
			if err != nil {
				t.Fatal(err)
			}
			subject, err := native.SessionMailboxSubject(name, contextID)
			if err != nil {
				t.Fatal(err)
			}
			ack, err := js.PublishMsg(context.Background(), &nats.Msg{Subject: subject, Header: nats.Header(lines), Data: body})
			if err != nil {
				t.Fatal(err)
			}
			w := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
			defer closeWriter(t, w)
			c, m := copyFor(name, contextID, 40)
			if name == "stored-before-the-message" {
				m.StoredAt = time.Now().Add(time.Hour).UnixNano()
			}
			got := send(t, w, c, m)
			if name == "missing-change" || name == "bad-change" {
				if got.Answer.Outcome != Unknown || got.Cause != RecoveryRequired || got.Err == nil {
					t.Fatalf("bad gap header established a floor: %+v", got)
				}
				return
			}
			if got.Answer.Outcome != Stored || got.Answer.Seq != ack.Sequence+1 || got.Header.Kind != native.SessionMailCopyKindMessage || got.Header.LogSeq != 40 || got.Header.Change != 1 {
				t.Fatalf("unrelated gap suppressed source 40: %+v", got)
			}
			raw, err := reads.GetMsg("ENVOY_MAILBOXES", got.Answer.Seq)
			if err != nil || raw.Header.Get(native.HeaderMailboxBefore) != strconv.FormatUint(ack.Sequence, 10) {
				t.Fatalf("gap revision was not the next write's condition: %+v, %v", raw, err)
			}
		})
	}
}

func TestGapIsNotSettledByASourceCopy(t *testing.T) {
	js, reads := clusterWriter(t)
	old := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	c, m := copyFor("session", strings.Repeat("a", 64), 1)
	if got := send(t, old, c, m); got.Answer.Outcome != Stored {
		t.Fatal(got)
	}
	closeWriter(t, old)
	w := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	c.Kind, c.MessageID = native.SessionLiveGap, strings.Repeat("c", 64)
	var err error
	c.Body, err = (native.FanoutGap{Reason: native.FanoutGapListChainBroken, Since: 1}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	got := send(t, w, c, m)
	info, err := reads.StreamInfo("ENVOY_MAILBOXES")
	if got.Answer.Outcome != Stored || got.Answer.Seq != 2 || got.Header.Kind != native.SessionLiveGap || err != nil || info.State.Msgs != 2 {
		t.Fatalf("gap settled as a source copy instead of its own notice: %+v, %+v, %v", got, info, err)
	}
}

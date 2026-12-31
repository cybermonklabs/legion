//go:build natslive

package copywrite

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func removalWord(t *testing.T, project string, id uint64) (route.Copy, route.Message) {
	t.Helper()
	c, m := copyFor("session", strings.Repeat("a", 64), 10)
	body, err := native.RemovalBody{FirstAt: 123, OriginProject: project}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	c.Kind, c.ListSeq, c.MessageID, c.Body = native.SessionMailCopyKindProjectRemoved, 10, fmt.Sprintf("%064x", id), body
	return c, m
}

func gapFor(t *testing.T, seq, lastLost, id uint64) (route.Copy, route.Message) {
	t.Helper()
	c, m := copyFor("session", strings.Repeat("a", 64), seq)
	body, err := (native.FanoutGap{Reason: native.FanoutGapListChainBroken, LastLostLogSeq: lastLost, Since: 1}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	c.Kind, c.MessageID, c.Body = native.SessionLiveGap, fmt.Sprintf("%064x", id), body
	return c, m
}

func store(t *testing.T, js jetstream.JetStream, known uint64, copies ...func() (route.Copy, route.Message)) {
	t.Helper()
	w := New(js, Config{MailboxID: "mailbox"})
	defer closeWriter(t, w)
	w.Known("session", known, 0)
	for _, next := range copies {
		c, m := next()
		if got := send(t, w, c, m); got.Answer.Outcome != Stored {
			t.Errorf("the other owner's copy of %d: %+v", m.Seq, got)
		}
	}
}

func kinds(headers []native.CopyHeader) []string {
	var out []string
	for _, h := range headers {
		out = append(out, fmt.Sprintf("%s %d@%d", h.Kind, h.LogSeq, h.Change))
	}
	return out
}

func TestEachProjectsRemovalWordOfOneEntryStandsOnce(t *testing.T) {
	first := func() (route.Copy, route.Message) { return removalWord(t, "ACME", 1) }
	second := func() (route.Copy, route.Message) { return removalWord(t, "BETA", 2) }
	message := func(seq, change uint64) func() (route.Copy, route.Message) {
		return func() (route.Copy, route.Message) {
			c, m := copyFor("session", strings.Repeat("a", 64), seq)
			c.Change = change
			return c, m
		}
	}
	gap := func(lastLost uint64) func() (route.Copy, route.Message) {
		return func() (route.Copy, route.Message) { return gapFor(t, 10, lastLost, 3) }
	}
	inOldLog := func(word func() (route.Copy, route.Message)) func() (route.Copy, route.Message) {
		return func() (route.Copy, route.Message) {
			c, m := word()
			m.LogID, m.Seq, c.Change = "old-log", 700, 4
			return c, m
		}
	}
	for _, tc := range []struct {
		name   string
		former []func() (route.Copy, route.Message)
		known  uint64
		want   int
	}{
		{"nothing stands", nil, 0, 2},
		{"the first stands, nothing known", []func() (route.Copy, route.Message){first}, 0, 2},
		{"both stand, nothing known", []func() (route.Copy, route.Message){first, second}, 0, 2},
		{"the first stands and is known", []func() (route.Copy, route.Message){first}, 1, 2},
		{"both stand, the first is known", []func() (route.Copy, route.Message){first, second}, 1, 2},
		{"both stand and are known", []func() (route.Copy, route.Message){first, second}, 2, 2},
		{"a gap stands above both", []func() (route.Copy, route.Message){first, second, gap(0)}, 3, 3},
		{"a gap with the entry's own number stands above the first", []func() (route.Copy, route.Message){first, gap(10)}, 2, 3},
		{"a later message stands above both", []func() (route.Copy, route.Message){first, second, message(11, 1)}, 3, 3},
		{"a later stay stands above both", []func() (route.Copy, route.Message){first, second, message(20, 2)}, 3, 3},
		{"an earlier message stands", []func() (route.Copy, route.Message){message(9, 1)}, 1, 3},
		{"both stand under the log before", []func() (route.Copy, route.Message){inOldLog(first), inOldLog(second)}, 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			js, reads := clusterWriter(t)
			store(t, js, 0, tc.former...)
			w := New(js, Config{MailboxID: "mailbox"})
			defer closeWriter(t, w)
			w.Known("session", tc.known, 0)
			for _, word := range []func() (route.Copy, route.Message){first, second} {
				c, m := word()
				if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Err != nil {
					t.Errorf("the word %s: %+v", c.Body, got)
				}
			}
			standing := held(t, reads)
			words := map[string]int{}
			for _, h := range standing {
				if h.Kind == native.SessionMailCopyKindProjectRemoved {
					words[h.MessageID]++
				}
			}
			a, _ := first()
			b, _ := second()
			if len(standing) != tc.want || words[a.MessageID] != 1 || words[b.MessageID] != 1 {
				t.Fatalf("the mailbox holds %q, want %d entries with each project's word once", kinds(standing), tc.want)
			}
		})
	}
}

func TestARemovalWordThatLandsLateLeavesTheNextOneToBeWritten(t *testing.T) {
	js, reads := clusterWriter(t)
	var writes atomic.Int32
	var late *nats.Msg
	transport := intercepted{JetStream: js, publish: func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		switch writes.Add(1) {
		case 1:
			late = &nats.Msg{Subject: msg.Subject, Header: msg.Header, Data: msg.Data}
			return nil, nats.ErrTimeout
		case 2:
			if _, err := js.PublishMsg(ctx, late); err != nil {
				t.Errorf("the late write: %v", err)
			}
		}
		return js.PublishMsg(ctx, msg, opts...)
	}}
	w := New(transport, Config{MailboxID: "mailbox"})
	defer closeWriter(t, w)
	for id, project := range []string{"ACME", "BETA"} {
		c, m := removalWord(t, project, uint64(id+1))
		if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Header.MessageID != c.MessageID {
			t.Errorf("the word for %s: %+v", project, got)
		}
	}
	if standing := held(t, reads); len(standing) != 2 || standing[0].MessageID == standing[1].MessageID {
		t.Fatalf("the mailbox holds %q, want each project's word once", kinds(standing))
	}
}

func TestWhatStandsIsKeptWithoutAnAnswerToo(t *testing.T) {
	other := func(t *testing.T, js jetstream.JetStream) {
		copies := []func() (route.Copy, route.Message){}
		for _, seq := range []uint64{10, 11} {
			copies = append(copies, func() (route.Copy, route.Message) { return copyFor("session", strings.Repeat("a", 64), seq) })
		}
		store(t, js, 0, copies...)
	}
	for _, name := range []string{"the refusal arrives", "the refusal is lost", "the copy stands and its answer is lost"} {
		t.Run(name, func(t *testing.T) {
			js, reads := clusterWriter(t)
			landed := name == "the copy stands and its answer is lost"
			if !landed {
				other(t, js)
			}
			var writes atomic.Int32
			w := New(intercepted{JetStream: js, publish: func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
				ack, err := js.PublishMsg(ctx, msg, opts...)
				if writes.Add(1) == 1 && name != "the refusal arrives" {
					if landed {
						other(t, js)
					}
					return nil, nats.ErrTimeout
				}
				return ack, err
			}}, Config{MailboxID: "mailbox"})
			defer closeWriter(t, w)
			for _, seq := range []uint64{10, 11} {
				c, m := copyFor("session", strings.Repeat("a", 64), seq)
				if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Header.LogSeq != seq {
					t.Errorf("the copy of %d: %+v", seq, got)
				}
			}
			if standing := held(t, reads); len(standing) != 2 || writes.Load() != 1 {
				t.Fatalf("the mailbox holds %q after %d writes, want 10 and 11 once each after one", kinds(standing), writes.Load())
			}
		})
	}
}

func TestACopyIsNotWrittenBehindALaterStay(t *testing.T) {
	lost := errors.New("another process has the session")
	for name, owned := range map[string]error{"the session is still this process's": nil, "another process has the session": lost} {
		t.Run(name, func(t *testing.T) {
			js, reads := clusterWriter(t)
			copies := []func() (route.Copy, route.Message){}
			for _, seq := range []uint64{10, 20} {
				copies = append(copies, func() (route.Copy, route.Message) {
					c, m := copyFor("session", strings.Repeat("a", 64), seq)
					c.Change = seq / 10
					return c, m
				})
			}
			store(t, js, 0, copies...)
			var asked atomic.Int32
			w := New(js, Config{MailboxID: "mailbox", Owned: func(string) error { asked.Add(1); return owned }})
			defer closeWriter(t, w)
			c, m := copyFor("session", strings.Repeat("a", 64), 10)
			if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Answer.Seq != 1 || asked.Load() != 0 {
				t.Errorf("the copy that stands below the later stay: %+v after %d questions for the claim", got, asked.Load())
			}
			c, m = copyFor("session", strings.Repeat("a", 64), 11)
			got := send(t, w, c, m)
			if got.Answer.Outcome != Unknown || !errors.Is(got.Err, errLaterStay) || !errors.Is(got.Err, owned) && owned != nil || asked.Load() != 1 {
				t.Errorf("the copy that does not stand: %+v after %d questions for the claim, want it unwritten after one", got, asked.Load())
			}
			if standing := held(t, reads); len(standing) != 2 {
				t.Fatalf("the mailbox holds %q, want nothing of the earlier stay behind the later one", kinds(standing))
			}
		})
	}
}

func TestAGapStandsOnceForTwoOwners(t *testing.T) {
	js, reads := clusterWriter(t)
	copies := []func() (route.Copy, route.Message){
		func() (route.Copy, route.Message) { return copyFor("session", strings.Repeat("a", 64), 10) },
		func() (route.Copy, route.Message) { return gapFor(t, 11, 0, 3) },
		func() (route.Copy, route.Message) { return gapFor(t, 12, 12, 4) },
		func() (route.Copy, route.Message) { return copyFor("session", strings.Repeat("a", 64), 13) },
	}
	store(t, js, 0, copies...)
	store(t, js, 0, copies...)
	standing := held(t, reads)
	var gaps []string
	for _, h := range standing {
		if h.Kind == native.SessionLiveGap {
			gaps = append(gaps, h.MessageID)
		}
	}
	if slices.Sort(gaps); len(standing) != 4 || len(slices.Compact(gaps)) != 2 {
		t.Fatalf("the mailbox holds %q, want each copy and each gap once", kinds(standing))
	}
}

func TestADefiniteRefusalEndsTheCopyAndHoldsItsSession(t *testing.T) {
	js, reads := clusterWriter(t)
	full := &jetstream.APIError{Code: 503, ErrorCode: 10077, Description: "maximum bytes exceeded"}
	var writes atomic.Int32
	w := New(intercepted{JetStream: js, publish: func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		if writes.Add(1) == 1 {
			return nil, full
		}
		return js.PublishMsg(ctx, msg, opts...)
	}}, Config{MailboxID: "mailbox"})
	c, m := copyFor("session", strings.Repeat("a", 64), 1)
	done, later := make(chan Result, 1), make(chan Result, 1)
	w.Send(c, m, func(r Result) { done <- r })
	next, message := copyFor("session", strings.Repeat("a", 64), 2)
	w.Send(next, message, func(r Result) { later <- r })
	if got := result(t, done); got.Answer.Outcome != Refused || !errors.Is(got.Err, full) {
		t.Fatalf("the refused copy: %+v, want its refusal", got)
	}
	other, message := copyFor("other", strings.Repeat("a", 64), 3)
	if got := send(t, w, other, message); got.Answer.Outcome != Stored {
		t.Fatalf("another session's copy: %+v", got)
	}
	if standing := held(t, reads); len(standing) != 1 || writes.Load() != 2 {
		t.Fatalf("the mailbox holds %q after %d writes, want the held session's next copy to wait", kinds(standing), writes.Load())
	}
	w.Known("session", 0, 0)
	if got := result(t, later); got.Answer.Outcome != Stored || got.Before != 0 {
		t.Fatalf("the next copy after Known: %+v", got)
	}
	closeWriter(t, w)
}

func TestKnownFromTheCallbackFreesAHeldSession(t *testing.T) {
	js, _ := clusterWriter(t)
	refusal := &jetstream.APIError{Code: 400, ErrorCode: 10052, Description: "no"}
	var writes atomic.Int32
	w := New(intercepted{JetStream: js, publish: func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		if writes.Add(1) == 1 {
			return nil, refusal
		}
		return js.PublishMsg(ctx, msg, opts...)
	}}, Config{MailboxID: "mailbox"})
	defer closeWriter(t, w)
	later := make(chan Result, 1)
	next, message := copyFor("session", strings.Repeat("a", 64), 2)
	c, m := copyFor("session", strings.Repeat("a", 64), 1)
	w.Send(c, m, func(Result) {
		w.Send(next, message, func(r Result) { later <- r })
		w.Known("session", 0, 0)
	})
	if got := result(t, later); got.Answer.Outcome != Stored {
		t.Fatalf("the copy after a Known from the callback: %+v", got)
	}
}

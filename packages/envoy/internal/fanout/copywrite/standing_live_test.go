//go:build natslive

package copywrite

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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

type owed func() (route.Copy, route.Message)

func store(t *testing.T, js jetstream.JetStream, session string, copies ...owed) []uint64 {
	t.Helper()
	w := New(js, Config{MailboxID: "mailbox"})
	defer closeWriter(t, w)
	stored := []uint64{0}
	for _, next := range copies {
		c, m := next()
		c.Session = session
		got := send(t, w, c, m)
		if got.Answer.Outcome != Stored {
			t.Errorf("the other owner's copy of %d: %+v", m.Seq, got)
		}
		stored = append(stored, got.Answer.Seq)
	}
	return stored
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
	message := func(seq, change uint64) owed {
		return func() (route.Copy, route.Message) {
			c, m := copyFor("session", strings.Repeat("a", 64), seq)
			c.Change = change
			return c, m
		}
	}
	gap := func(lastLost uint64) owed {
		return func() (route.Copy, route.Message) { return gapFor(t, 10, lastLost, 3) }
	}
	inOldLog := func(word owed) owed {
		return func() (route.Copy, route.Message) {
			c, m := word()
			m.LogID, m.Seq, c.Change = "old-log", 700, 4
			return c, m
		}
	}
	js, reads := clusterWriter(t)
	for i, tc := range []struct {
		name   string
		former []owed
		known  int
		want   int
		again  int
	}{
		{"nothing stands", nil, 0, 2, 0},
		{"the first stands, nothing known", []owed{first}, 0, 2, 0},
		{"both stand, nothing known", []owed{first, second}, 0, 2, 0},
		{"the first stands and is known", []owed{first}, 1, 2, 0},
		{"both stand, the first is known", []owed{first, second}, 1, 2, 0},
		{"both stand and are known", []owed{first, second}, 2, 2, 0},
		{"a gap stands above both", []owed{first, second, gap(0)}, 3, 3, 0},
		{"a gap with the entry's own number stands above the first", []owed{first, gap(10)}, 2, 3, 0},
		{"a later message stands above both", []owed{first, second, message(11, 1)}, 3, 3, 0},
		{"two later messages stand above both", []owed{first, second, message(11, 1), message(12, 1)}, 4, 4, 1},
		{"a later message and a later stay stand above both", []owed{first, second, message(11, 1), message(20, 4)}, 3, 4, 0},
		{"a later stay stands above both", []owed{first, second, message(20, 2)}, 3, 3, 0},
		{"an earlier message stands", []owed{message(9, 1)}, 1, 3, 0},
		{"both stand under the log before", []owed{inOldLog(first), inOldLog(second)}, 2, 2, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := fmt.Sprintf("session-%d", i)
			w := New(js, Config{MailboxID: "mailbox"})
			defer closeWriter(t, w)
			w.Known(session, store(t, js, session, tc.former...)[tc.known], 0)
			for i, change := range []uint64{1, 3} {
				for _, word := range []owed{first, second} {
					c, m := word()
					c.Session, c.Change = session, change
					if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Err != nil {
						t.Errorf("the word %s of stay %d: %+v", c.Body, c.Change, got)
					}
				}
				standing, again := held(t, reads, session), i*tc.again
				words := map[string]int{}
				for _, h := range standing {
					if h.Kind == native.SessionMailCopyKindProjectRemoved {
						words[h.MessageID]++
					}
				}
				a, _ := first()
				b, _ := second()
				if len(standing) != tc.want+2*again || words[a.MessageID] != 1+again || words[b.MessageID] != 1+again {
					t.Errorf("after stay %d the mailbox holds %q, want %d entries with each project's word once, and %d times more for the later stay", change, kinds(standing), tc.want+2*again, again)
				}
			}
		})
	}
}

func TestAWordIsNotWrittenBehindWhatAnotherOwnerWroteAfterIt(t *testing.T) {
	js, reads := clusterWriter(t)
	word := func() (route.Copy, route.Message) { return removalWord(t, "ACME", 1) }
	inStay3 := func(next owed) owed {
		return func() (route.Copy, route.Message) {
			c, m := next()
			c.Change = 3
			return c, m
		}
	}
	message := func() (route.Copy, route.Message) { return copyFor("session", strings.Repeat("a", 64), 9) }
	for name, next := range map[string]owed{
		"gap":  func() (route.Copy, route.Message) { return gapFor(t, 10, 0, 3) },
		"word": func() (route.Copy, route.Message) { return removalWord(t, "BETA", 2) },
	} {
		t.Run(name, func(t *testing.T) {
			stood := store(t, js, name, word, inStay3(message), inStay3(next))
			w := New(js, Config{MailboxID: "mailbox"})
			defer closeWriter(t, w)
			w.Known(name, stood[2], 0)
			c, m := inStay3(word)()
			c.Session = name
			got := send(t, w, c, m)
			if standing := held(t, reads, name); got.Err != nil || got.Answer != (Answer{Outcome: Stored, Seq: stood[1]}) || len(standing) != 3 {
				t.Fatalf("the word is answered with %+v and %v, and the mailbox holds %q; want entry %d, where it stood", got.Answer, got.Err, kinds(standing), stood[1])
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
	if standing := held(t, reads, "session"); len(standing) != 2 || standing[0].MessageID == standing[1].MessageID {
		t.Fatalf("the mailbox holds %q, want each project's word once", kinds(standing))
	}
}

func TestWhatStandsIsKeptWithoutAnAnswerToo(t *testing.T) {
	other := func(t *testing.T, js jetstream.JetStream) {
		copies := []owed{}
		for _, seq := range []uint64{10, 11} {
			copies = append(copies, func() (route.Copy, route.Message) { return copyFor("session", strings.Repeat("a", 64), seq) })
		}
		store(t, js, "session", copies...)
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
			if standing := held(t, reads, "session"); len(standing) != 2 || writes.Load() != 1 {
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
			copies := []owed{}
			for _, seq := range []uint64{10, 20} {
				copies = append(copies, func() (route.Copy, route.Message) {
					c, m := copyFor("session", strings.Repeat("a", 64), seq)
					c.Change = seq / 10
					return c, m
				})
			}
			store(t, js, "session", copies...)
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
			if standing := held(t, reads, "session"); len(standing) != 2 {
				t.Fatalf("the mailbox holds %q, want nothing of the earlier stay behind the later one", kinds(standing))
			}
		})
	}
}

func TestWhatEntriesOweStandsOnceForTheNextOwner(t *testing.T) {
	at := func(seq uint64, next owed) owed {
		return func() (route.Copy, route.Message) {
			c, m := next()
			m.Seq = seq
			return c, m
		}
	}
	gap := func() (route.Copy, route.Message) { return gapFor(t, 10, 0, 3) }
	first := func() (route.Copy, route.Message) { return removalWord(t, "ACME", 1) }
	second := func() (route.Copy, route.Message) { return removalWord(t, "BETA", 2) }
	message := func(seq uint64) owed {
		return func() (route.Copy, route.Message) { return copyFor("session", strings.Repeat("a", 64), seq) }
	}
	js, reads := clusterWriter(t)
	for i, tc := range []struct {
		name          string
		former, again []owed
		known         int
	}{
		{"a gap, known", []owed{gap}, []owed{gap}, 1},
		{"a gap and one of two words, the word known", []owed{gap, first}, []owed{gap, first, second}, 2},
		{"a gap and two words, all known", []owed{gap, first, second}, []owed{gap, first, second}, 3},
		{"a gap and two words, the gap known", []owed{gap, first, second}, []owed{gap, first, second}, 1},
		{"a gap in front of a message, the message known", []owed{gap, message(10)}, []owed{gap}, 2},
		{"a word, then a gap and a word of the next entry, all known", []owed{first, at(11, gap), at(11, second)}, []owed{first, at(11, gap), at(11, second)}, 3},
		{"a gap below an earlier entry's word that was written once more", []owed{at(12, gap), at(11, first), message(12)}, []owed{at(12, gap)}, 3},
		{"a word below an earlier entry's word that was written once more", []owed{at(12, second), at(11, first)}, []owed{at(12, second)}, 2},
		{"only an earlier message", []owed{message(9)}, []owed{gap, first, second}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := fmt.Sprintf("owes-%d", i)
			stood := store(t, js, session, tc.former...)
			w := New(js, Config{MailboxID: "mailbox"})
			defer closeWriter(t, w)
			w.Known(session, stood[tc.known], 0)
			for _, next := range tc.again {
				c, m := next()
				c.Session = session
				if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Err != nil {
					t.Errorf("%s at %d: %+v", c.Kind, m.Seq, got)
				}
			}
			standing := held(t, reads, session)
			times := map[string]int{}
			for _, h := range standing {
				times[h.Kind+" "+h.MessageID]++
			}
			for _, next := range tc.again {
				if c, _ := next(); times[c.Kind+" "+c.MessageID] != 1 {
					t.Fatalf("the mailbox holds %q, want what each entry owes once for both owners", kinds(standing))
				}
			}
		})
	}
}

type countedReads struct {
	nats.JetStreamContext
	byNumber atomic.Int32
}

func (r *countedReads) GetMsg(stream string, seq uint64, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	r.byNumber.Add(1)
	return r.JetStreamContext.GetMsg(stream, seq, opts...)
}

func TestAnOwnersOwnWordStartsNoReadToTheEnd(t *testing.T) {
	js, _ := clusterWriter(t)
	var mail []owed
	for seq := uint64(1); seq <= 20; seq++ {
		mail = append(mail, func() (route.Copy, route.Message) { return copyFor("session", strings.Repeat("a", 64), seq) })
	}
	for i, tc := range []struct {
		name  string
		lost  int32
		lands bool
	}{{"every answer comes", 0, true}, {"the second word's answer is lost", 2, true}, {"the second word's write is lost", 2, false}} {
		t.Run(tc.name, func(t *testing.T) {
			session := fmt.Sprintf("alone-%d", i)
			stood := store(t, js, session, mail...)
			var writes atomic.Int32
			w := New(intercepted{JetStream: js, publish: func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
				lost := writes.Add(1) == tc.lost
				if lost && !tc.lands {
					return nil, nats.ErrTimeout
				}
				ack, err := js.PublishMsg(ctx, msg, opts...)
				if lost {
					return nil, nats.ErrTimeout
				}
				return ack, err
			}}, Config{MailboxID: "mailbox"})
			defer closeWriter(t, w)
			reads := &countedReads{JetStreamContext: w.reads}
			w.reads = reads
			w.Known(session, stood[len(mail)], 0)
			for id, project := range []string{"ACME", "BETA", "CARGO"} {
				c, m := removalWord(t, project, uint64(id+1))
				c.Session, m.Seq = session, 100
				if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Answer.Seq != stood[len(mail)]+uint64(id)+1 {
					t.Errorf("the word for %s: %+v", project, got)
				}
			}
			if n := reads.byNumber.Load(); n != 1 {
				t.Fatalf("%d entries read by their numbers for three words of one owner, want the newest alone", n)
			}
		})
	}
}

func TestOnlyTheSessionsProcessWritesBehindAnotherLog(t *testing.T) {
	lost := errors.New("another process has the session")
	of := func(logID string, seq uint64) owed {
		return func() (route.Copy, route.Message) {
			c, m := copyFor("session", strings.Repeat("a", 64), seq)
			m.LogID = logID
			return c, m
		}
	}
	for _, stands := range []struct {
		name  string
		other []owed
	}{
		{"the copy does not stand", []owed{of("new-log", 11), of("new-log", 12)}},
		{"the copy stands below them", []owed{of("log", 11), of("new-log", 12)}},
	} {
		for name, owned := range map[string]error{"the session is still this process's": nil, "another process has the session": lost} {
			t.Run(stands.name+", "+name, func(t *testing.T) {
				js, reads := clusterWriter(t)
				store(t, js, "session", of("log", 10))
				var asked atomic.Int32
				w := New(js, Config{MailboxID: "mailbox", Owned: func(string) error { asked.Add(1); return owned }})
				defer closeWriter(t, w)
				w.Known("session", 1, 1)
				other := New(js, Config{MailboxID: "mailbox"})
				defer closeWriter(t, other)
				other.Known("session", 1, 1)
				for _, next := range stands.other {
					c, m := next()
					send(t, other, c, m)
				}
				before := len(held(t, reads, "session"))
				c, m := of("log", 11)()
				got := send(t, w, c, m)
				if asked.Load() != 1 {
					t.Errorf("asked %d times whose the session is, want once", asked.Load())
				}
				if owned != nil {
					if standing := held(t, reads, "session"); got.Answer.Outcome != Unknown || !errors.Is(got.Err, lost) || len(standing) != before {
						t.Fatalf("a process that lost the session: %+v; the mailbox holds %q, want nothing of the older log behind the other one", got, kinds(standing))
					}
					return
				}
				c, m = of("log", 12)()
				if next := send(t, w, c, m); got.Answer.Outcome != Stored || next.Answer.Outcome != Stored || next.Header.LogSeq != 12 || asked.Load() != 1 {
					t.Fatalf("the session's own process: %+v, then %+v after %d questions, want both stored after one", got, next, asked.Load())
				}
			})
		}
	}
}

func TestAnotherLogsEntryIsAskedAboutUntilTheSessionIsKnownAnew(t *testing.T) {
	js, reads := clusterWriter(t)
	store(t, js, "session", func() (route.Copy, route.Message) { return copyFor("session", strings.Repeat("a", 64), 10) })
	stand := func(known uint64, next owed) {
		other := New(js, Config{MailboxID: "mailbox"})
		defer closeWriter(t, other)
		other.Known("session", known, 1)
		c, m := next()
		if got := send(t, other, c, m); got.Answer.Outcome != Stored {
			t.Errorf("another process's %s: %+v", c.Kind, got)
		}
	}
	stand(1, func() (route.Copy, route.Message) {
		c, m := copyFor("session", strings.Repeat("a", 64), 11)
		m.LogID = "log-before"
		return c, m
	})
	var lost atomic.Bool
	var writes atomic.Int32
	w := New(intercepted{JetStream: js, publish: func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		if writes.Add(1) == 2 {
			lost.Store(true)
			stand(2, func() (route.Copy, route.Message) { return gapFor(t, 12, 0, 3) })
		}
		return js.PublishMsg(ctx, msg, opts...)
	}}, Config{MailboxID: "mailbox", Owned: func(string) error {
		if lost.Load() {
			return errors.New("another process has the session")
		}
		return nil
	}})
	defer closeWriter(t, w)
	w.Known("session", 1, 1)
	c, m := copyFor("session", strings.Repeat("a", 64), 11)
	got := send(t, w, c, m)
	if standing := held(t, reads, "session"); got.Answer.Outcome != Unknown || len(standing) != 3 || writes.Load() != 2 {
		t.Fatalf("the process that lost the session between its question and its write: %+v after %d writes; the mailbox holds %q, want nothing of it behind the next owner's gap", got, writes.Load(), kinds(standing))
	}
}

func TestAGapStandsOnceForTwoOwners(t *testing.T) {
	js, reads := clusterWriter(t)
	copies := []owed{
		func() (route.Copy, route.Message) { return copyFor("session", strings.Repeat("a", 64), 10) },
		func() (route.Copy, route.Message) { return gapFor(t, 11, 0, 3) },
		func() (route.Copy, route.Message) { return gapFor(t, 12, 12, 4) },
		func() (route.Copy, route.Message) { return copyFor("session", strings.Repeat("a", 64), 13) },
	}
	store(t, js, "session", copies...)
	store(t, js, "session", copies...)
	standing := held(t, reads, "session")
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
	sent := make(chan struct{})
	var writes atomic.Int32
	w := New(intercepted{JetStream: js, publish: func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		if writes.Add(1) == 1 {
			<-sent
			return nil, full
		}
		return js.PublishMsg(ctx, msg, opts...)
	}}, Config{MailboxID: "mailbox"})
	ended := make(chan Result, 3)
	for seq := uint64(1); seq <= 3; seq++ {
		c, m := copyFor("session", strings.Repeat("a", 64), seq)
		w.Send(c, m, func(r Result) { ended <- r })
	}
	close(sent)
	if got := result(t, ended); got.Answer.Outcome != Refused || !errors.Is(got.Err, full) {
		t.Fatalf("the refused copy: %+v, want its refusal", got)
	}
	for seq := 2; seq <= 3; seq++ {
		if got := result(t, ended); got.Answer.Outcome != Unknown || !errors.Is(got.Err, errHeld) || got.Copy.MessageID != fmt.Sprintf("%064x", seq) {
			t.Fatalf("result %d: %+v, want the copy that waited behind the refused one to end after it, unwritten", seq, got)
		}
	}
	c, m := copyFor("other", strings.Repeat("a", 64), 3)
	if got := send(t, w, c, m); got.Answer.Outcome != Stored {
		t.Fatalf("another session's copy: %+v", got)
	}
	c, m = copyFor("session", strings.Repeat("a", 64), 4)
	if got := send(t, w, c, m); got.Answer.Outcome != Unknown || !errors.Is(got.Err, errHeld) {
		t.Fatalf("a copy sent while the session is held: %+v, want it to end unwritten", got)
	}
	if standing := held(t, reads, "session"); len(standing) != 0 || writes.Load() != 2 {
		t.Fatalf("the mailbox holds %q after %d writes, want nothing written for the held session", kinds(standing), writes.Load())
	}
	if !w.Known("session", 0, 0) {
		t.Fatal("Known did not end the hold of an idle session")
	}
	for seq := uint64(1); seq <= 3; seq++ {
		c, m := copyFor("session", strings.Repeat("a", 64), seq)
		if got := send(t, w, c, m); got.Answer.Outcome != Stored {
			t.Fatalf("copy %d sent again after Known: %+v", seq, got)
		}
	}
	if standing := strings.Join(kinds(held(t, reads, "session")), ", "); standing != "message 1@1, message 2@1, message 3@1" {
		t.Fatalf("the mailbox holds %q, want each copy once and in order", standing)
	}
	closeWriter(t, w)
}

func untilIdle(w *Writer) {
	for busy := true; busy; time.Sleep(time.Millisecond) {
		w.mu.Lock()
		busy = w.sessions["session"].busy
		w.mu.Unlock()
	}
}

func TestACopyOfAHeldSessionNeedsNoQuietPlace(t *testing.T) {
	js, _ := clusterWriter(t)
	var refused, freed atomic.Bool
	taken, free := make(chan struct{}), make(chan struct{})
	take := sync.OnceFunc(func() { close(taken) })
	w := New(intercepted{JetStream: js, publish: func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		switch {
		case strings.HasPrefix(msg.Subject, mailbox("busy")):
			take()
			<-free
		case refused.CompareAndSwap(false, true):
			return nil, &jetstream.APIError{Code: 400, ErrorCode: 10052, Description: "no"}
		case !freed.Load():
			t.Error("a session that is no longer on hold wrote without a quiet place")
		}
		return js.PublishMsg(ctx, msg, opts...)
	}}, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	end := sync.OnceFunc(func() { freed.Store(true); close(free) })
	defer end()
	c, m := copyFor("session", strings.Repeat("a", 64), 1)
	if got := send(t, w, c, m); got.Answer.Outcome != Refused {
		t.Fatalf("the refused copy: %+v", got)
	}
	untilIdle(w)
	other, _ := copyFor("busy", strings.Repeat("b", 64), 1)
	busy, unwritten, next := make(chan Result, 1), make(chan Result, 1), make(chan Result, 1)
	w.Send(other, m, func(r Result) { busy <- r })
	<-taken
	w.Send(c, m, func(r Result) {
		w.Known("session", 0, 0)
		w.Send(c, m, func(r Result) { next <- r })
		unwritten <- r
	})
	select {
	case <-unwritten:
	case <-time.After(5 * time.Second):
		t.Fatal("a copy of a session on hold waits for a quiet place")
	}
	select {
	case got := <-next:
		t.Errorf("the session's next copy ended while the one quiet place was taken: %+v", got)
	case <-time.After(300 * time.Millisecond):
	}
	end()
	for what, got := range map[string]Result{"the copy that held the place": result(t, busy), "the copy that waited for it": result(t, next)} {
		if got.Answer.Outcome != Stored {
			t.Errorf("%s: %+v", what, got)
		}
	}
}

func TestACopyOfAHeldSessionEndsInTheSessionsTurn(t *testing.T) {
	js, _ := clusterWriter(t)
	var writes atomic.Int32
	w := New(intercepted{JetStream: js, publish: func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		if writes.Add(1) == 1 {
			return nil, &jetstream.APIError{Code: 400, ErrorCode: 10052, Description: "no"}
		}
		return js.PublishMsg(ctx, msg, opts...)
	}}, Config{MailboxID: "mailbox"})
	c, m := copyFor("session", strings.Repeat("a", 64), 1)
	if got := send(t, w, c, m); got.Answer.Outcome != Refused {
		t.Fatalf("the refused copy: %+v", got)
	}
	untilIdle(w)
	during, over := make(chan struct{}), make(chan struct{})
	end := sync.OnceFunc(func() { close(over) })
	defer end()
	next, closed := make(chan Result, 1), make(chan error, 1)
	go w.Send(c, m, func(Result) {
		w.Known("session", 0, 0)
		w.Send(c, m, func(r Result) { next <- r })
		close(during)
		<-over
	})
	<-during
	go func() { closed <- w.Close(t.Context()) }()
	select {
	case got := <-next:
		t.Fatalf("the session's next copy ended during that callback: %+v", got)
	case err := <-closed:
		t.Fatalf("Close returned during that callback: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	end()
	if got := result(t, next); got.Answer.Outcome != Stored {
		t.Errorf("the copy sent after Known: %+v", got)
	}
	if err := <-closed; err != nil {
		t.Error(err)
	}
}

func TestKnownTakesEffectOnceNoCopyOfTheSessionIsWithoutAResult(t *testing.T) {
	js, _ := clusterWriter(t)
	refusal := &jetstream.APIError{Code: 400, ErrorCode: 10052, Description: "no"}
	asked := make(chan struct{})
	var writes atomic.Int32
	w := New(intercepted{JetStream: js, publish: func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		if writes.Add(1) == 1 {
			<-asked
			return nil, refusal
		}
		return js.PublishMsg(ctx, msg, opts...)
	}}, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	mail := func(session string, seq uint64, done func(Result)) {
		c, m := copyFor(session, strings.Repeat("a", 64), seq)
		w.Send(c, m, done)
	}
	took := make(chan bool, 3)
	mail("session", 1, func(Result) { took <- w.Known("session", 0, 0) })
	mail("session", 2, func(Result) {
		took <- w.Known("session", 0, 0)
		mail("session", 3, func(Result) { took <- w.Known("session", 0, 0) })
	})
	mail("quiet", 1, func(Result) {})
	underWay, waiting := w.Known("session", 0, 0), w.Known("quiet", 0, 0)
	close(asked)
	if underWay || waiting {
		t.Errorf("Known answers %v for a session with a copy under way and %v for one behind the quiet brake, want false", underWay, waiting)
	}
	for _, want := range []struct {
		from  string
		takes bool
	}{{"the refused copy, with another behind it", false}, {"the last copy that ended", true}, {"the last copy, stored after that Known", true}} {
		select {
		case got := <-took:
			if got != want.takes {
				t.Fatalf("Known answers %v from the callback of %s, want %v", got, want.from, want.takes)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no callback of %s", want.from)
		}
	}
}

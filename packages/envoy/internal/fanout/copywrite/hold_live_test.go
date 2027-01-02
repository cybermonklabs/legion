//go:build natslive

package copywrite

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func mailboxCopies(t testing.TB, reads nats.JetStreamContext) uint64 {
	t.Helper()
	info, err := reads.StreamInfo(native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	return info.State.Msgs
}

func TestFullStoreEndsTheCopyAndHoldsItsSession(t *testing.T) {
	js, reads := clusterWriter(t, func(cfg *jetstream.StreamConfig) { cfg.Discard, cfg.MaxBytes = jetstream.DiscardNew, 4096 })
	contextID := strings.Repeat("a", 64)
	filler, err := js.Publish(context.Background(), native.SessionMailboxPrefix+"filler."+contextID, make([]byte, 3800))
	if err != nil {
		t.Fatal(err)
	}
	var publishes atomic.Int32
	transport := intercepted{JetStream: js}
	transport.publish = func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		if strings.Contains(msg.Subject, ".held.") && msg.Header.Get(native.HeaderLogSeq) == "1" {
			publishes.Add(1)
		}
		return js.PublishMsg(ctx, msg, opts...)
	}
	w := New(transport, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	first, later := make(chan Result, 1), make(chan Result, 2)
	c, m := copyFor("held", contextID, 1)
	next, nextMessage := copyFor("held", contextID, 2)
	w.Send(c, m, func(r Result) { first <- r })
	w.Send(next, nextMessage, func(r Result) { later <- r })
	if got := result(t, first); got.Answer.Outcome != Refused || got.Cause != StoreFull || got.Err == nil {
		t.Fatalf("copy to a full store did not end refused as full: %+v", got)
	}
	if got := result(t, later); got.Answer.Outcome != Unknown || got.Cause != SessionHeld || got.Copy.MessageID != next.MessageID {
		t.Fatalf("the copy behind the refused one: %+v, want it to end unwritten", got)
	}
	if got := publishes.Load(); got != 1 {
		t.Fatalf("copy to a full store was published %d times, want 1", got)
	}

	if err := reads.DeleteMsg(native.MailboxStream, filler.Sequence); err != nil {
		t.Fatal(err)
	}
	other, otherMessage := copyFor("passing", contextID, 2)
	if got := send(t, w, other, otherMessage); got.Answer.Outcome != Stored {
		t.Fatalf("another session's copy was not stored once there was room: %+v", got)
	}
	if got := send(t, w, next, nextMessage); got.Answer.Outcome != Unknown || got.Cause != SessionHeld {
		t.Fatalf("a later copy of the refused session, once there was room: %+v, want it to end unwritten", got)
	}
	if copies := mailboxCopies(t, reads); copies != 1 {
		t.Fatalf("held session wrote before Known: %d copies, want 1", copies)
	}

	if !w.Known("held", 0, 0) {
		t.Fatal("Known did not end the hold of an idle session")
	}
	w.Send(c, m, func(r Result) { later <- r })
	w.Send(next, nextMessage, func(r Result) { later <- r })
	one, two := result(t, later), result(t, later)
	if one.Answer.Outcome != Stored || one.Header.LogSeq != 1 || two.Answer.Outcome != Stored || two.Header.LogSeq != 2 || two.Before != one.Answer.Seq {
		t.Fatalf("order after the hold: %+v, %+v", one, two)
	}
	if copies := mailboxCopies(t, reads); copies != 3 {
		t.Fatalf("copies after the hold = %d, want 3", copies)
	}
}

func TestLateLandingOfAnEndedCopyIsNotRepeated(t *testing.T) {
	js, reads := clusterWriter(t)
	contextID := strings.Repeat("a", 64)
	lost := errors.New("another process has the session")
	for _, known := range []string{"before-landing", "at-landing"} {
		t.Run(known, func(t *testing.T) {
			published := make(chan *nats.Msg, 1)
			var answering atomic.Bool
			transport := intercepted{JetStream: js}
			transport.publish = func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
				if answering.Load() {
					return js.PublishMsg(ctx, msg, opts...)
				}
				published <- msg
				<-ctx.Done()
				return nil, ctx.Err()
			}
			w := New(transport, Config{MailboxID: "mailbox", QuietOpen: 1, RequestTimeout: 400 * time.Millisecond, Owned: func(string) error { return lost }})
			defer closeWriter(t, w)
			c, m := copyFor("lost-"+known, contextID, 1)
			if got := send(t, w, c, m); got.Answer.Outcome != Unknown || got.Cause != NoAnswer || !errors.Is(got.Err, lost) {
				t.Fatalf("unanswered copy did not end with its claim: %+v", got)
			}
			if known == "before-landing" {
				w.Known(c.Session, 0, 0)
			}
			answering.Store(true)
			landed, err := js.PublishMsg(context.Background(), <-published)
			if err != nil {
				t.Fatal(err)
			}
			if known == "at-landing" {
				w.Known(c.Session, landed.Sequence, time.Now().UnixNano())
			}
			before := mailboxCopies(t, reads)
			got := send(t, w, c, m)
			if after := mailboxCopies(t, reads); got.Answer.Outcome != Stored || got.Answer.Seq != landed.Sequence || after != before {
				t.Fatalf("late landing was repeated: %+v, copies %d -> %d", got, before, after)
			}
			c, m = copyFor(c.Session, contextID, 2)
			if got := send(t, w, c, m); got.Answer.Outcome != Stored || got.Before != landed.Sequence {
				t.Fatalf("copy after the late landing: %+v", got)
			}
		})
	}
}

func TestTakeBackEndsEachWaitingCopyOnce(t *testing.T) {
	js, reads := clusterWriter(t)
	contextID := strings.Repeat("a", 64)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	transport := intercepted{JetStream: js}
	transport.publish = func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		once.Do(func() {
			close(entered)
			<-release
		})
		return js.PublishMsg(ctx, msg, opts...)
	}
	w := New(transport, Config{MailboxID: "mailbox", QuietOpen: 1})
	var mu sync.Mutex
	ended := make(map[string][]Outcome)
	enqueue := func(session string, seq uint64) {
		c, m := copyFor(session, contextID, seq)
		w.Send(c, m, func(r Result) {
			mu.Lock()
			defer mu.Unlock()
			name := fmt.Sprintf("%s/%d", session, seq)
			ended[name] = append(ended[name], r.Answer.Outcome)
		})
	}
	enqueue("writing", 1)
	<-entered
	enqueue("writing", 2)
	enqueue("writing", 3)
	enqueue("braked", 1)
	c, m := copyFor("answered", contextID, 1)
	w.Send(c, m, func(Result) { w.TakeBack("answered") })
	enqueue("answered", 2)
	var callers sync.WaitGroup
	for range 4 {
		callers.Go(func() {
			w.TakeBack("writing")
			w.TakeBack("braked")
			w.TakeBack("unknown")
		})
	}
	callers.Wait()
	close(release)
	closeWriter(t, w)
	enqueue("closed", 1)
	mu.Lock()
	defer mu.Unlock()
	want := map[string]Outcome{"writing/1": Stored, "writing/2": NotSent, "writing/3": NotSent, "braked/1": NotSent, "answered/2": NotSent, "closed/1": NotSent}
	for name, outcome := range want {
		if got := ended[name]; len(got) != 1 || got[0] != outcome {
			t.Fatalf("%s ended with %v, want %d once", name, got, outcome)
		}
	}
	if copies := mailboxCopies(t, reads); copies != 2 {
		t.Fatalf("copies = %d, want the one being written and the one that took back what waited behind it", copies)
	}
}

func TestASessionWhoseCopiesAreTakenBackBeforeItsTurnGivesItsPlaceBack(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	js, _ := clusterWriter(t)
	w := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	contextID := strings.Repeat("a", 64)
	taken := make(chan Outcome, 2)
	c, m := copyFor("taken", contextID, 1)
	w.Send(c, m, func(r Result) { taken <- r.Answer.Outcome })
	w.TakeBack("taken")
	c, m = copyFor("next", contextID, 1)
	if got := send(t, w, c, m); got.Answer.Outcome != Stored {
		t.Fatalf("a quiet session's copy after another one's was taken back: %+v", got)
	}
	c, m = copyFor("taken", contextID, 2)
	if got := send(t, w, c, m); got.Answer.Outcome != Stored {
		t.Fatalf("the next copy of the session whose copy was taken back: %+v", got)
	}
	if len(taken) != 1 || <-taken != NotSent {
		t.Fatalf("the copy that was taken back did not end once, as not sent")
	}
}

func TestKnownInsideTheHeldCopysCallbackReleasesIt(t *testing.T) {
	js, _ := clusterWriter(t)
	w := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	w.Known("session", 9, 0)
	c, m := copyFor("session", strings.Repeat("a", 64), 1)
	held, resumed := make(chan Result, 1), make(chan Result, 1)
	w.Send(c, m, func(r Result) {
		if !w.Known("session", 0, 0) {
			t.Error("Known did not take effect inside the last copy's callback")
		}
		w.Send(c, m, func(r Result) { resumed <- r })
		held <- r
	})
	if got := result(t, held); got.Answer.Outcome != Unknown || got.Cause != LowerNumber {
		t.Fatalf("contradicted number did not hold the session: %+v", got)
	}
	if got := result(t, resumed); got.Answer.Outcome != Stored {
		t.Fatalf("Known inside the callback was lost: %+v", got)
	}
}

package nativeclient_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

type handOver struct {
	*mailEnd
	handled []string
	err     error
}

func (r *mailRig) handsOver() *handOver {
	h := &handOver{mailEnd: &mailEnd{r: r, forGood: true, began: time.Now(), over: make(chan time.Time, 1)}}
	go func() {
		h.handled, h.err = r.HandOver(context.Background())
		h.over <- time.Now()
	}()
	return h
}

func (h *handOver) returns(least, most time.Duration, handled ...string) {
	h.r.t.Helper()
	if d := h.lasts(); d < least || d > most {
		h.r.t.Errorf("the handover takes %s, want between %s and %s", d, least, most)
	}
	if h.err != nil || !slices.Equal(h.handled, handled) {
		h.r.t.Errorf("the handover says %q and %v, want %q", h.handled, h.err, handled)
	}
}

func TestSessionMail_SU7_AClearNamesWhatNoReceiptCovers(t *testing.T) {
	t.Parallel()
	playsMail(t, "one is open, and the next is handled", func(t *testing.T, r *mailRig) {
		r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
			if g.Text == "two" {
				return &nativeclient.Handled
			}
			return nil
		})
		r.signedIn(topicOne)
		for _, text := range []string{"one", "two", "three"} {
			r.svc.stores(text)
		}
		after(time.Second)
		h := r.handsOver()
		after(time.Minute)
		h.returns(0, time.Second, messageID(2))
		h.judge("end of sign-in-102", "goodbye")
	})
	playsMail(t, "the receipt has no answer", func(t *testing.T, r *mailRig) {
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseAnswer: q.Verb == native.SessionCallVerbReceipt}
		})
		r.signedIn(topicOne)
		r.svc.stores("one")
		after(time.Second)
		h := r.handsOver()
		after(time.Minute)
		h.returns(5*time.Second, 5*time.Second+100*time.Millisecond, messageID(1))
	})
}

func TestSessionMail_SU18_TheEndsGoOnAfterTheReturn(t *testing.T) {
	t.Parallel()
	playsMail(t, "no end is answered for ten seconds", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		began := time.Now()
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseAnswer: (q.list.End != "" || q.beat.End != "") && time.Since(began) < 10*time.Second}
		})
		h := r.handsOver()
		after(3 * time.Second)
		h.returns(2*time.Second, 2*time.Second+100*time.Millisecond)
		after(time.Minute)
		var ends, byes []time.Duration
		for _, q := range r.svc.state().requests {
			since := q.At.Sub(began)
			switch {
			case since <= 2*time.Second:
			case q.list.End != "":
				ends = append(ends, since)
			case q.beat.End != "":
				byes = append(byes, since)
			default:
				t.Errorf("%s goes out %s after the host's word", q.Verb, since)
			}
		}
		for what, went := range map[string][]time.Duration{"end of the list": ends, "goodbye": byes} {
			answered := slices.IndexFunc(went, func(since time.Duration) bool { return since >= 10*time.Second })
			if answered < 1 || answered != len(went)-1 || len(went) > 4 {
				t.Errorf("after the return the %s goes at %v, want it with pauses until the first after ten seconds, which is answered", what, went)
			}
		}
	})
}

func TestSessionMail_SU18_ASignInThatComesLateIsEndedToo(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name  string
		after time.Duration
		ends  bool
	}{{"within the thirty seconds", 20 * time.Second, true}, {"after them", 50 * time.Second, false}} {
		playsMail(t, run.name, func(t *testing.T, r *mailRig) {
			r.hasList(topicOne)
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				if q.list.Start {
					return &mailTreatment{answerDelay: run.after}
				}
				return nil
			})
			r.start()
			after(time.Second)
			h := r.handsOver()
			after(3 * time.Second)
			h.returns(time.Second, 2*time.Second+100*time.Millisecond)
			after(2 * time.Minute)
			gone := 0
			for _, q := range r.svc.sent(native.SessionCallVerbList) {
				if q.list.End == "sign-in-102" {
					gone++
				}
			}
			if (gone > 0) != run.ends {
				t.Errorf("the end of the late list goes %d times, want it %t", gone, run.ends)
			}
			r.svc.with(func() {
				if (r.svc.list == nil) != run.ends || len(r.svc.presence) != 0 {
					t.Errorf("the list stands %t, and the presences %v are left", r.svc.list != nil, r.svc.presence)
				}
				if r.svc.conn != nil {
					select {
					case <-r.svc.conn.over:
					default:
						t.Error("the connection still stands")
					}
				}
			})
		})
	}
}

func TestSessionMail_SU7_TheNextSessionShowsNothingOfItAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newSuccessorRig(t)
		r.svc.inherits(replacedA, "of A 1", "of A 2", "of A 3")
		before := make(chan []string, 1)
		r.host.disk.HandledBefore = before
		began := time.Now()
		r.start()
		after(3 * time.Minute)
		if n := len(r.svc.sent(native.SessionCallVerbList)); n != 0 {
			t.Fatalf("%d lists went out before the session before has said what it handled", n)
		}
		r.isStill(began, time.Now(), "what the session before this one has handled")
		before <- []string{inheritedID(2), inheritedID(9)}
		after(10 * time.Second)
		r.host.got("of A 1", "of A 3")
		places := r.svc.last(native.SessionCallVerbReceipt).receipt.Places
		if places[replacedA].Seq != 3 {
			t.Errorf("the last receipt names %+v, want 3 in the replaced session's mailbox", places)
		}
		h := r.handsOver()
		after(time.Minute)
		h.returns(0, time.Second, inheritedID(3), inheritedID(9))
	})
}

func TestSessionMail_SU16_AQuickSecondClearLosesNoID(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newSuccessorRig(t)
		before := make(chan []string, 1)
		r.host.disk.HandledBefore = before
		r.start()
		after(time.Second)
		h := r.handsOver()
		after(4 * time.Second)
		before <- []string{inheritedID(2)}
		after(time.Minute)
		h.returns(4*time.Second, 4*time.Second+100*time.Millisecond, inheritedID(2))
	})
}

func TestSessionMail_AHandOverAfterAStopStillNamesWhatIsHandled(t *testing.T) {
	t.Parallel()
	playsMail(t, "the receipt has no answer", func(t *testing.T, r *mailRig) {
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseAnswer: q.Verb == native.SessionCallVerbReceipt}
		})
		r.signedIn(topicOne)
		r.svc.stores("one")
		after(time.Second)
		r.Stop(context.Background())
		handled, err := r.HandOver(context.Background())
		if !errors.Is(err, nativeclient.ErrNoEnd) || !slices.Equal(handled, []string{messageID(1)}) {
			t.Errorf("after a stop the handover says %q and %v, want the message and ErrNoEnd", handled, err)
		}
	})
}

func TestSessionMail_ASecondHandOverShortensTheFirst(t *testing.T) {
	t.Parallel()
	for _, run := range []struct{ deadline, most time.Duration }{{time.Second, time.Second}, {20 * time.Second, 7 * time.Second}} {
		playsMail(t, fmt.Sprintf("no end is answered, and it has %s", run.deadline), func(t *testing.T, r *mailRig) {
			r.signedIn(topicOne)
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				return &mailTreatment{loseAnswer: q.list.End != "" || q.beat.End != ""}
			})
			r.handsOver()
			after(5 * time.Second)
			ctx, cancel := context.WithTimeout(context.Background(), run.deadline)
			defer cancel()
			began := time.Now()
			r.HandOver(ctx)
			if d := time.Since(began); d > run.most {
				t.Errorf("the second handover takes %s, want %s at most", d, run.most)
			}
			r.svc.with(func() {
				select {
				case <-r.svc.conn.over:
				default:
					t.Error("the connection still stands")
				}
			})
		})
	}
}

func TestSessionMail_AHandOverSaysThatTheIDsNeverCame(t *testing.T) {
	t.Parallel()
	for _, most := range []time.Duration{time.Hour, 3 * time.Second} {
		t.Run(most.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newSuccessorRig(t)
				r.host.disk.HandledBefore = make(chan []string, 1)
				r.start()
				after(time.Second)
				ctx, cancel := context.WithTimeout(context.Background(), most)
				defer cancel()
				r.HandOver(ctx)
				after(time.Minute)
				lines := slices.DeleteFunc(r.logs.lines("WARN"), func(l string) bool { return !strings.Contains(l, "has not said what it has handled") })
				if len(lines) != 1 {
					t.Errorf("the log says %q of the ids that never came, want one line", lines)
				}
			})
		})
	}
}

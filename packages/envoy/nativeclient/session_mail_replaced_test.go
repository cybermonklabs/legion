package nativeclient_test

import (
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

const replacedA, replacedB = "01a2a80a-e8ad-7241-9081-00000000000a", "01a2a80a-e8ad-7241-9081-00000000000b"

func replacedWord(status string) native.SessionReplaced {
	return native.SessionReplaced{Status: status}
}

func (r *mailRig) names(want ...[]string) {
	r.t.Helper()
	var named [][]string
	for _, q := range r.svc.sent(native.SessionCallVerbList) {
		named = append(named, q.list.Replaces)
	}
	if !slices.EqualFunc(named, want, func(a, b []string) bool { return (a == nil) == (b == nil) && slices.Equal(a, b) }) {
		r.t.Errorf("the lists name %q, want %q", named, want)
	}
}

func TestSessionMail_SU6_TheHostStoresWhatBecameOfEachReplacedSession(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newMailRig(t)
		r.host.disk.Replaced = []nativeclient.ReplacedSession{{Session: replacedB}, {Session: replacedA}}
		r.svc.replaced = map[string]native.SessionReplaced{
			replacedB: replacedWord(native.SessionReplacedStatusTaken),
			replacedA: {Status: native.SessionReplacedStatusHeld, By: otherSession},
		}
		r.signedIn(topicOne)
		r.names([]string{replacedB, replacedA})
		want := []nativeclient.ReplacedSession{
			{Session: replacedB, Answer: nativeclient.ReplacedTaken}, {Session: replacedA, Answer: nativeclient.ReplacedHeld, By: otherSession},
		}
		if disk, _ := r.host.stored(); !slices.Equal(disk.Replaced, want) {
			t.Errorf("the host has stored %+v, want %+v", disk.Replaced, want)
		}
		r.Close()
		r.start()
		after(5 * time.Minute)
		r.names([]string{replacedB, replacedA}, nil)
	})
}

func TestSessionMail_SU34_TheOwnMailWaitsAMinuteForAReplacedSessionWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name    string
		settles time.Duration
		comes   time.Duration
	}{{"no answer comes", 0, time.Minute}, {"the answer comes after 20 seconds", 20 * time.Second, 20 * time.Second}} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newMailRig(t)
				r.host.disk.Replaced = []nativeclient.ReplacedSession{{Session: replacedA}}
				r.svc.replaced = map[string]native.SessionReplaced{replacedA: {Status: native.SessionReplacedStatusTryAgain, RetryAfterMs: 1000}}
				r.svc.stores("one")
				r.signedIn(topicOne)
				stored := r.svc.nth(native.SessionCallVerbList, 1).At
				r.svc.stores("two")
				if run.settles != 0 {
					time.AfterFunc(run.settles, func() {
						r.svc.with(func() { r.svc.replaced[replacedA] = replacedWord(native.SessionReplacedStatusTaken) })
					})
				}
				after(run.comes - 4*time.Second)
				r.host.got()
				after(10 * time.Second)
				r.host.got("one", "two")
				if at := r.host.nth(1).At.Sub(stored); at < run.comes || at > run.comes+4*time.Second {
					t.Errorf("the own mail comes after %s, want %s", at, run.comes)
				}
				if lists := r.svc.sent(native.SessionCallVerbList); slices.ContainsFunc(lists[1:], func(q mailRequest) bool { return q.list.Start || len(q.list.Add) != 0 }) {
					t.Errorf("a name went again in %+v, want it in a list of its own", lists)
				}
			})
		})
	}
}

func TestSessionMail_LO9_ASessionThatReplacedNoneSaysSoOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newMailRig(t)
		r.signedIn(topicOne)
		r.svc.with(func() { r.svc.names = true })
		after(20 * time.Minute)
		r.names([]string{}, []string{})
	})
}

func inheritedTexts(n int) (texts []string) {
	for i := range n {
		texts = append(texts, fmt.Sprint("of A ", i+1))
	}
	return texts
}

func newSuccessorRig(t *testing.T) *mailRig {
	r := newMailRig(t)
	r.host.disk.Replaced = []nativeclient.ReplacedSession{{Session: replacedA}}
	r.svc.replaced = map[string]native.SessionReplaced{replacedA: replacedWord(native.SessionReplacedStatusTaken)}
	r.hasList(topicOne)
	return r
}

func TestSessionMail_SU1_TheUnreadMailOfAReplacedSessionComesFirst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newSuccessorRig(t)
		old := inheritedTexts(20)
		r.svc.inherits(replacedA, old...)
		r.svc.pageMost = 8
		r.start()
		after(50 * time.Millisecond)
		r.svc.stores("own one")
		after(20 * time.Second)
		r.svc.stores("own two")
		after(20 * time.Second)
		r.host.got(append(slices.Clone(old), "own one", "own two")...)
		r.svc.with(func() {
			if at, own := r.svc.inherited[replacedA].place.Seq, r.svc.place.Seq; at != 20 || own != 2 {
				t.Errorf("the service has the place %d in the replaced session's mailbox and %d in the own, want 20 and 2", at, own)
			}
		})
		if s, isRead := r.MailStatus().Mailboxes[replacedA]; isRead {
			t.Errorf("the status says %+v of a mailbox that is through", s)
		}
		if own := r.mailbox(); own.Answered != 2 {
			t.Errorf("the status says %+v of the own mailbox", own)
		}
	})
}

func TestSessionMail_SU1_MailThatComesLateStillComesFirst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newSuccessorRig(t)
		r.svc.inherits(replacedA)
		r.svc.inherited[replacedA].isLate = true
		r.svc.stores("own one")
		r.start()
		after(30 * time.Second)
		r.host.got()
		r.svc.inherits(replacedA, "of A 1")
		r.svc.with(func() { r.svc.inherited[replacedA].isLate = false })
		after(5 * time.Second)
		r.host.got("of A 1", "own one")
		if n := len(r.svc.sent(native.SessionCallVerbMail)); n > 40 {
			t.Errorf("%d reads went out in 35 seconds, and the service named a second each time", n)
		}
	})
}

func TestSessionMail_SU14_AHeartbeatNamesAMailboxThatTheHostNeverNamed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newMailRig(t)
		r.signedIn(topicOne)
		r.svc.stores("own one")
		after(time.Second)
		r.svc.inherits(replacedA, "of A 1", "of A 2")
		after(2 * time.Minute)
		r.svc.stores("own two")
		after(time.Second)
		r.host.got("own one", "of A 1", "of A 2", "own two")
		r.svc.with(func() { delete(r.svc.inherited, replacedA) })
		after(2 * time.Minute)
		if _, known := r.MailStatus().Mailboxes[replacedA]; known {
			t.Error("the service names the mailbox no more, and the library still reads it")
		}
		r.svc.stores("own three")
		after(time.Second)
		r.host.got("own one", "of A 1", "of A 2", "own two", "own three")
	})
}

func TestSessionMail_ThePreviousSessionIsNamedWhereTheHostForgetsIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newMailRig(t)
		r.config.PreviousSession = replacedA
		r.svc.replaced = map[string]native.SessionReplaced{replacedA: replacedWord(native.SessionReplacedStatusTaken)}
		r.svc.inherits(replacedA, "of A 1")
		r.hasList(topicOne)
		r.start()
		after(10 * time.Second)
		r.names([]string{replacedA})
		r.host.got("of A 1")
		if disk, _ := r.host.stored(); !slices.Equal(disk.Replaced, []nativeclient.ReplacedSession{{Session: replacedA, Answer: nativeclient.ReplacedTaken}}) {
			t.Errorf("the host has stored %+v, want the previous session with its answer", disk.Replaced)
		}
	})
}

func TestSessionMail_SU34_TheReplacedMailComesFirstOnceItsNameIsTaken(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newMailRig(t)
		r.host.disk.Replaced = []nativeclient.ReplacedSession{{Session: replacedA}}
		r.svc.replaced = map[string]native.SessionReplaced{replacedA: {Status: native.SessionReplacedStatusTryAgain, RetryAfterMs: 1000}}
		own := []string{"own 1", "own 2", "own 3"}
		for _, text := range own {
			r.svc.stores(text)
		}
		r.signedIn(topicOne)
		after(8 * time.Second)
		r.host.got()
		old := inheritedTexts(3)
		r.svc.inherits(replacedA, old...)
		r.svc.with(func() { r.svc.replaced[replacedA] = replacedWord(native.SessionReplacedStatusTaken) })
		after(time.Minute)
		r.host.got(slices.Concat(old, own)...)
	})
}

func TestSessionMail_LO2_ReadsWithoutAnAnswerAreToldBesideAnOpenMessage(t *testing.T) {
	t.Parallel()
	for _, isOpen := range []bool{true, false} {
		t.Run(fmt.Sprintf("the host holds the first message %t", isOpen), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newSuccessorRig(t)
				r.host.answersWith(func(*mailItem) *nativeclient.Answer {
					if isOpen {
						return nil
					}
					return &nativeclient.Handled
				})
				r.svc.inherits(replacedA, inheritedTexts(3)...)
				r.svc.pageMost = 1
				r.svc.treats(func(q mailRequest, n int) *mailTreatment {
					return &mailTreatment{loseRequest: q.Verb == native.SessionCallVerbMail && n > 1}
				})
				r.start()
				after(5 * time.Minute)
				r.host.got("of A 1")
				if still := r.host.hears(nativeclient.WordMailStill); len(still) != 1 {
					t.Errorf("in five minutes without an answer to a read the host hears %+v, want once that the mail stands still", still)
				}
			})
		})
	}
}

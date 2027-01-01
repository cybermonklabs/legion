package nativeclient_test

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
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

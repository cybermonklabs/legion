package nativeclient

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func (r *followRun) isMarked(want bool) {
	r.Helper()
	if got := r.f.mail().slept; got != want {
		r.Fatalf("a new gap says that the follows slept %t, want %t", got, want)
	}
}

func recoversList(t *testing.T) *followRun {
	t.Helper()
	r := sendsWhole(t, topicC)
	r.hears(storedList("l1", 12, topicC))
	r.brings("save l1:12 [c]")
	r.saves()
	r.isMarked(true)
	return r
}

func (r *followRun) losesTheListAgain() {
	r.Helper()
	r.beats("l1", 0)
	if due := r.f.next(r.now); due.list == nil || due.list.Start {
		r.Fatalf("for a heartbeat without a list %+v goes, want the query", due.list)
	}
	r.hears(noList())
}

func TestFollows_FO5_TheLibrarySavesTheMarkBeforeEitherWayOn(t *testing.T) {
	t.Parallel()
	for _, saved := range []followed{{}, savedList(10, topicC)} {
		start, next := "list start", "asks the host"
		if saved.at != nil {
			start, next = "list start, on l1:10", "list start, whole [c], on l1:10"
		}
		r := runsWith(t, saved)
		r.brings(start)
		r.isMarked(false)
		r.hears(noList())
		r.isMarked(true)
		r.brings("save marked")
		r.f.isPutOff(r.f.news[0].number, r.now)
		r.brings()
		r.now = r.now.Add(5 * time.Second)
		r.brings("save marked")
		r.saves()
		r.brings(next)
		saved.wasAsked = true
		r = runsWith(t, saved)
		r.isMarked(true)
		r.brings(start)
		r.hears(noList())
		r.brings(next)
	}
}

func TestFollows_FO5_ANewSessionHasNoMark(t *testing.T) {
	t.Parallel()
	r := &followRun{t, newFollows(followSearchLimits(), true, followed{}, nil), boxStart}
	r.f.connect(true, r.now)
	r.brings("list start, new")
	r.hears(noList())
	r.brings("asks the host")
	r.isMarked(false)
	r.f.hostList([]followChange{hostChange(topicC, false, 40)}, true, r.now)
	r.brings("list start, new, whole [c]")
	r.hears(storedList("l1", 5, topicC))
	r.brings("save l1:5 [c], followed c #40")
	r.saves()
	r.f.recordIsRead(true)
	r.brings()
}

func TestFollows_FO5_TheHostsListMakesNoMark(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(changedList("l1", 5))
	r.brings("asks the host")
	r.f.hostList([]followChange{hostChange(topicC, false, 40)}, true, r.now)
	r.isMarked(false)
	r.brings("save l1:5 [], on c changed_elsewhere")
	r.saves()
	r.f.recordIsRead(true)
	r.brings("list add a c, on l1:5")
	r.isMarked(false)
}

func TestFollows_FO5_OnlyTheSavedClosingWordEndsTheMark(t *testing.T) {
	t.Parallel()
	for _, isRestarted := range []bool{false, true} {
		r := recoversList(t)
		if isRestarted {
			saved := savedList(12, topicC)
			saved.wasAsked = true
			r = runsWith(t, saved)
			r.f.recordIsRead(true)
			r.brings("list start, on l1:12")
			r.hears(storedList("l1", 13, topicC))
			r.brings("save l1:13 [c]")
			r.saves()
		}
		r.brings()
		r.f.recordIsRead(true)
		r.brings("save over")
		r.f.recordIsRead(true)
		r.isMarked(true)
		r.f.isPutOff(r.f.news[0].number, r.now)
		r.f.recordIsRead(true)
		r.brings()
		r.now = r.now.Add(5 * time.Second)
		r.brings("save over")
		r.saves()
		r.isMarked(false)
		r.f.recordIsRead(true)
		r.brings()
	}
}

func TestFollows_FO5_TheClosingWordWaitsBehindTheListsBeforeIt(t *testing.T) {
	t.Parallel()
	r := recoversList(t)
	first := r.wishes(topicA, false)
	r.brings("list add a, on l1:12")
	r.hears(storedList("l1", 13, topicC, topicA))
	r.brings("save l1:13 [c a], " + first)
	second := r.wishes(topicB, false)
	r.brings("list add b, on l1:13")
	r.hears(storedList("l1", 14, topicC, topicA, topicB))
	r.f.recordIsRead(true)
	r.saves()
	r.brings("save l1:14 [c a b], " + second)
	r.saves()
	r.brings("save over")
}

func TestFollows_FO5_ANewRecoveryIsClosedByNoOlderWord(t *testing.T) {
	t.Parallel()
	const whole = "list start, whole [c], on l1:12"
	for name, run := range map[string]func(r *followRun){
		"the word has not gone out": func(r *followRun) {
			r.beats("l1", 12, func(h *followBeat) { h.takenOff = map[string][]string{closedWord: {topicA}} })
			r.brings("save l1:12 [c], off a private_project")
			r.f.recordIsRead(true)
			r.losesTheListAgain()
			r.saves()
			r.brings(whole)
		},
		"the word has failed": func(r *followRun) {
			r.f.recordIsRead(true)
			r.brings("save over")
			r.f.isPutOff(r.f.news[0].number, r.now)
			r.losesTheListAgain()
			r.brings(whole)
		},
		"the word is out and is saved": func(r *followRun) {
			r.f.recordIsRead(true)
			r.brings("save over")
			r.losesTheListAgain()
			r.brings()
			r.saves()
			r.isMarked(true)
			r.brings("save marked")
			r.brings()
			r.saves()
			r.brings(whole)
		},
		"the word is out and fails": func(r *followRun) {
			r.f.recordIsRead(true)
			r.brings("save over")
			r.losesTheListAgain()
			r.brings()
			r.f.isPutOff(r.f.news[0].number, r.now)
			r.brings(whole)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := recoversList(t)
			run(r)
			r.isMarked(true)
			r.hears(storedList("l1", 13, topicC))
			r.brings("save l1:13 [c]")
			r.saves()
			r.isMarked(true)
			r.f.recordIsRead(true)
			r.brings("save over")
			r.saves()
			r.isMarked(false)
		})
	}
}

func TestFollows_FO30_AnAnswersGapEndsItsOwnRecoveryAlone(t *testing.T) {
	t.Parallel()
	r := sendsWhole(t, topicC)
	r.hears(withGap(storedList("l1", 12, topicC)))
	r.isMarked(true)
	r.brings("save l1:12 [c], gap, slept, over")
	r.f.recordIsRead(true)
	r.brings()
	r.losesTheListAgain()
	r.brings()
	r.saves()
	r.isMarked(true)
	r.brings("save marked")
	r.saves()
	r.brings("list start, whole [c], on l1:12")
	r.hears(withGap(storedList("l1", 13, topicC)))
	r.brings("save l1:13 [c], gap, slept, over")
	r.saves()
	r.isMarked(false)
	r.f.recordIsRead(true)
	r.brings()
}

func TestFollows_LO11_ALowerListWithoutASignInKeepsTheFirstList(t *testing.T) {
	t.Parallel()
	first := func(r *followRun, seq uint64) {
		t.Helper()
		if m := r.f.mail(); !m.reads || m.first != (listNumber{"l1", seq}) {
			t.Fatalf("the mailbox gets %+v, want reads and the first list %d", m, seq)
		}
	}
	r := signedInWith(t, topicC)
	r.beats("l1", 9)
	r.brings("list on l1:11")
	r.hears(changedList("l1", 9, topicC))
	r.brings("asks the host")
	r.f.hostList(nil, false, r.now)
	r.brings("save l1:9 [c]")
	r.saves()
	first(r, 11)
	r.wishes(topicA, false)
	r.brings("list add a, on l1:9")
	r.hears(storedList("l1", 10, topicC, topicA))
	first(r, 11)
}

func TestFollows_FO6_ALaterSaveHoldsUpNoSignIn(t *testing.T) {
	t.Parallel()
	r := runsWith(t, followed{wasAsked: true}, markedChange())
	r.brings("list start")
	r.hears(changedList("l1", 12))
	r.brings("save l1:12 [], on c changed_elsewhere")
	r.saves()
	r.brings("list start, on l1:12")
	r.hears(changedList("l1", 13, topicB))
	r.brings("save l1:13 [b], on b changed_elsewhere", "list start, on l1:13")
}

func TestFollows_FO6_ASlowAnswerAndItsRepeatTellOnce(t *testing.T) {
	t.Parallel()
	r := runsWith(t, followed{wasAsked: true}, markedChange())
	r.brings("list start")
	slow, answer := r.f.call.number, changedList("l1", 12)
	r.now = r.now.Add(5 * time.Second)
	r.brings("list start")
	repeat := r.f.call.number
	r.hearsOf(slow, answer)
	r.brings("save l1:12 [], on c changed_elsewhere")
	r.hearsOf(repeat, answer)
	r.brings()
	r.saves()
	r.brings("list start, on l1:12")
}

func markedChange() followChange {
	c := hostChange(topicC, false, 40)
	c.wasFollowed = true
	return c
}

func TestFollows_HB5_AFollowInLaterWaitsADayAtMost(t *testing.T) {
	t.Parallel()
	for _, wait := range []time.Duration{23 * time.Hour, 24 * time.Hour, 30 * 24 * time.Hour} {
		r := signedInWith(t, topicC)
		r.f.limits.spread = func(d time.Duration) time.Duration { return d + d/4 }
		r.wishes(topicA, false)
		r.brings("list add a, on l1:11")
		a := storedList("l1", 12, topicC)
		a.Later = &native.SessionTopicsLater{Topics: []string{topicA}, RetryAfterMs: uint64(wait / time.Millisecond)}
		r.hears(a)
		r.brings("save l1:12 [c]")
		r.saves()
		r.now = r.now.Add(24*time.Hour - time.Millisecond)
		r.brings("a waits for 23h59m59.999s")
		r.now = r.now.Add(time.Millisecond)
		r.brings("list add a, on l1:12")
	}
}

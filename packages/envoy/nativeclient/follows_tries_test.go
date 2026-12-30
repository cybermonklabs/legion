package nativeclient

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func (r *followRun) hearsOf(number uint64, a native.SessionListResult) {
	r.Helper()
	r.f.answered(number, &native.SessionCallAnswer[native.SessionListResult]{RequestID: callID(number), Result: &a}, r.now)
}

func (r *followRun) isRefusedOf(number uint64, code string, wait time.Duration) {
	r.Helper()
	r.f.answered(number, &native.SessionCallAnswer[native.SessionListResult]{Refusal: &native.SessionCallRefusal{Code: code, RetryAfterMs: uint64(wait.Milliseconds())}}, r.now)
}

func (r *followRun) countsLiveFrom(logID string, seq uint64) {
	r.Helper()
	if m := r.f.mail(); !m.reads || m.first != (listNumber{logID, seq}) {
		r.Fatalf("the mailbox gets %+v, want reads and live copies from %s:%d on", m, logID, seq)
	}
}

func asksTwice(t *testing.T) (r *followRun, first, second uint64, a, b string) {
	t.Helper()
	r = signedInWith(t, topicC)
	a = r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	first = r.f.call.number
	r.now = r.now.Add(4 * time.Second)
	b = r.wishes(topicB, false)
	r.brings()
	r.now = r.now.Add(time.Second)
	r.brings("list add a b, on l1:11")
	return r, first, r.f.call.number, a, b
}

func TestFollows_Tries_TheFirstAnswerEndsTheCallForAll(t *testing.T) {
	t.Parallel()
	t.Run("the earlier try is answered first", func(t *testing.T) {
		t.Parallel()
		r, first, second, a, b := asksTwice(t)
		r.hearsOf(first, storedList("l1", 12, topicC, topicA))
		r.brings("save l1:12 [c a], "+a, "list add b, on l1:12")
		r.saves()
		third := r.f.call.number
		r.hearsOf(second, changedList("l1", 9, topicD))
		r.brings()
		r.hearsOf(third, storedList("l1", 13, topicC, topicA, topicB))
		r.brings("save l1:13 [c a b], " + b)
	})
	t.Run("the later try is answered first", func(t *testing.T) {
		t.Parallel()
		r, first, second, a, b := asksTwice(t)
		r.hearsOf(second, storedList("l1", 12, topicC, topicA, topicB))
		r.brings("save l1:12 [c a b], " + a + ", " + b)
		r.saves()
		r.hearsOf(first, changedList("l1", 9, topicD))
		r.brings()
		r.now = r.now.Add(time.Minute)
		r.brings()
	})
	t.Run("one try has two answers", func(t *testing.T) {
		t.Parallel()
		r, first, second, a, b := asksTwice(t)
		r.isRefusedOf(first, native.SessionCallRefusalUnavailable, time.Second)
		r.hearsOf(first, changedList("l1", 9, topicD))
		r.brings()
		r.hearsOf(second, storedList("l1", 12, topicC, topicA, topicB))
		r.now = r.now.Add(time.Second)
		r.brings("save l1:12 [c a b], " + a + ", " + b)
	})
}

func TestFollows_Tries_OtherAnswersEndTheirOwnTryAlone(t *testing.T) {
	t.Parallel()
	for name, fails := range map[string]func(r *followRun, number uint64){
		"unavailable": func(r *followRun, number uint64) {
			r.isRefusedOf(number, native.SessionCallRefusalUnavailable, time.Second)
		},
		"bad_request": func(r *followRun, number uint64) { r.isRefusedOf(number, native.SessionCallRefusalBadRequest, 0) },
		"unreadable":  func(r *followRun, number uint64) { r.f.answered(number, nil, r.now) },
	} {
		for _, isLater := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the later try %t", name, isLater), func(t *testing.T) {
				t.Parallel()
				r, first, second, a, b := asksTwice(t)
				if isLater {
					fails(r, second)
					r.hearsOf(first, storedList("l1", 12, topicC, topicA))
				} else {
					fails(r, first)
					r.hearsOf(second, storedList("l1", 12, topicC, topicA, topicB))
				}
				switch {
				case !isLater:
					r.brings("save l1:12 [c a b], " + a + ", " + b)
				case name == "unavailable":
					r.brings("save l1:12 [c a], " + a)
				default:
					r.brings("save l1:12 [c a], "+a, "list add b, on l1:12")
				}
			})
		}
	}
}

func TestFollows_Tries_ANamedWaitOutlivesTheAnswerToAnotherTry(t *testing.T) {
	t.Parallel()
	for _, isLater := range []bool{false, true} {
		t.Run(fmt.Sprintf("the later try is told to wait %t", isLater), func(t *testing.T) {
			t.Parallel()
			r, first, second, a, b := asksTwice(t)
			waits, other := first, second
			if isLater {
				waits, other = second, first
			}
			r.isRefusedOf(waits, native.SessionCallRefusalUnavailable, time.Minute)
			answer, says := storedList("l1", 12, topicC, topicA, topicB), "save l1:12 [c a b], "+a+", "+b
			if isLater {
				answer, says = storedList("l1", 12, topicC, topicA), "save l1:12 [c a], "+a
			}
			r.hearsOf(other, answer)
			r.brings(says)
			r.saves()
			r.wishes(topicD, false)
			r.now = r.now.Add(59 * time.Second)
			r.brings()
			r.now = r.now.Add(time.Second)
			r.brings("list add " + map[bool]string{true: "b d", false: "d"}[isLater] + ", on l1:12")
		})
	}
}

func TestFollows_Tries_TheHostsListWaitsForANamedWait(t *testing.T) {
	t.Parallel()
	r := runsWith(t, followed{})
	r.brings("list start")
	first := r.f.call.number
	r.now = r.now.Add(5 * time.Second)
	r.brings("list start")
	r.isRefusedOf(r.f.call.number, native.SessionCallRefusalUnavailable, time.Minute)
	r.hearsOf(first, noList())
	r.brings("save marked")
	r.saves()
	r.brings("asks the host")
	r.f.hostList([]followChange{hostChange(topicC, false, 40)}, true, r.now)
	r.brings()
	r.now = r.now.Add(time.Minute)
	r.brings("list start, whole [c]")
}

func TestFollows_Tries_AMailboxWithoutAListWaitsForANamedWait(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.isRefusedOf(r.f.call.number, native.SessionCallRefusalUnavailable, time.Minute)
	r.f.mailHasNoList(r.now)
	r.now = r.now.Add(59 * time.Second)
	r.brings()
	r.now = r.now.Add(time.Second)
	r.brings("list on l1:11")
}

func TestFollows_Tries_ALongerWaitStands(t *testing.T) {
	t.Parallel()
	r, first, second, a, b := asksTwice(t)
	r.isRefusedOf(first, native.SessionCallRefusalUnavailable, time.Minute)
	r.isRefusedOf(second, native.SessionCallRefusalUnavailable, time.Second)
	r.now = r.now.Add(59 * time.Second)
	r.brings()
	r.now = r.now.Add(time.Second)
	r.brings("list add a b, on l1:11")
	r.hears(storedList("l1", 12, topicC, topicA, topicB))
	r.brings("save l1:12 [c a b], " + a + ", " + b)
}

func TestFollows_Tries_AHeartbeatAfterARefusalShortensNoPause(t *testing.T) {
	t.Parallel()
	t.Run("the later try has no answer", func(t *testing.T) {
		t.Parallel()
		r, first, _, _, _ := asksTwice(t)
		r.now = r.now.Add(time.Second)
		r.isRefusedOf(first, native.SessionCallRefusalBadRequest, 0)
		r.brings("refused: bad_request")
		r.f.freed(r.now)
		r.beats("l1", 11)
		r.now = r.now.Add(4 * time.Second)
		r.brings()
		r.now = r.now.Add(5 * time.Second)
		r.brings("list add a b, on l1:11")
	})
	t.Run("a named wait stands", func(t *testing.T) {
		t.Parallel()
		r, first, second, _, _ := asksTwice(t)
		r.isRefusedOf(first, native.SessionCallRefusalUnavailable, time.Minute)
		r.isRefusedOf(second, native.SessionCallRefusalBadRequest, 0)
		r.brings("refused: bad_request")
		r.f.freed(r.now)
		r.beats("l1", 11)
		r.now = r.now.Add(59 * time.Second)
		r.brings()
		r.now = r.now.Add(time.Second)
		r.brings("list add a b, on l1:11")
	})
}

func TestFollows_Tries_ACallThatIsTooLongIsAnswered(t *testing.T) {
	t.Parallel()
	r, first, second, _, _ := asksTwice(t)
	r.isRefusedOf(second, native.SessionCallRefusalListTooLarge, 0)
	r.brings("list add a, on l1:11")
	r.hearsOf(first, storedList("l1", 12, topicC, topicA))
	r.brings()
}

func TestFollows_Tries_AConnectionThatIsGoneTakesItsTriesAlong(t *testing.T) {
	t.Parallel()
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("under other rights %t", changed), func(t *testing.T) {
			t.Parallel()
			r, first, second, _, _ := asksTwice(t)
			r.f.disconnect()
			r.f.connect(changed, r.now)
			r.brings("list " + map[bool]string{false: "add a b, ", true: ""}[changed] + "on l1:11")
			for _, number := range []uint64{first, second} {
				r.hearsOf(number, storedList("l1", 12, topicC, topicA, topicB))
				r.brings()
			}
		})
	}
}

func TestFollows_Tries_AnAnswerFromBeforeAnotherLogCountsForNothing(t *testing.T) {
	t.Parallel()
	r, first, second, _, _ := asksTwice(t)
	r.f.otherLog("l2")
	r.hearsOf(first, storedList("l1", 12, topicC, topicA))
	r.brings()
	r.hearsOf(second, storedList("l1", 13, topicC, topicA, topicB))
	r.brings("list start")
}

func TestFollows_LO2_AChangedListOfAnotherLogOwesASignIn(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	a := r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(changedList("l2", 5, topicC))
	if m := r.f.mail(); m.reads {
		t.Fatalf("the mailbox gets %+v from a list that this session has not stored", m)
	}
	var signIn *native.SessionListRequest
	for range 5 {
		due := r.f.next(r.now)
		if due.news != nil {
			r.saves()
		}
		if signIn = due.list; signIn != nil {
			break
		}
	}
	if signIn == nil || !signIn.Start || signIn.Base == nil || signIn.Base.LogID != "l2" || len(signIn.Add) > 0 {
		t.Fatalf("after the changed list %+v goes, want a sign-in on l2:5", signIn)
	}
	r.hears(storedList("l2", 6, topicC))
	r.countsLiveFrom("l2", 6)
	if d := r.f.next(r.now); d.list == nil || d.list.Start || len(d.list.Add) == 0 {
		t.Fatalf("after the sign-in %+v goes, want %s", d.list, a)
	}
}

func TestFollows_LO2_AnOwnStoredListOfAnotherLogIsTheFirstOne(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	a := r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(storedList("l2", 5, topicC, topicA))
	r.countsLiveFrom("l2", 5)
	r.brings("save l2:5 [c a], " + a)
	r.saves()
	r.now = r.now.Add(time.Minute)
	r.brings()
}

func TestFollows_Tries_AShortWaitOfTheEarlierTryCutsNoPauseOfTheLaterOne(t *testing.T) {
	t.Parallel()
	r, first, _, _, _ := asksTwice(t)
	r.isRefusedOf(first, native.SessionCallRefusalUnavailable, time.Second)
	r.now = r.now.Add(10*time.Second - time.Millisecond)
	r.brings()
	r.now = r.now.Add(time.Millisecond)
	r.brings("list add a b, on l1:11")
}

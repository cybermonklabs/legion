package nativeclient

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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
	r.now = r.now.Add(9 * time.Second)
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
	r := runsWith(t, followRecord{})
	r.brings("list start")
	first := r.f.call.number
	r.now = r.now.Add(10 * time.Second)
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
		r.now = r.now.Add(15 * time.Second)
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
	r.brings("list start")
	r.hearsOf(second, storedList("l1", 13, topicC, topicA, topicB))
	r.brings()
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
		due := r.f.next(r.now, false)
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
	if d := r.f.next(r.now, false); d.list == nil || d.list.Start || len(d.list.Add) == 0 {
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

func TestFollows_FO14_AMalformedOlderTryEndsNoCall(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		answers func(r *followRun, first, second uint64)
		goes    time.Duration
	}{
		"the newer one is told to wait first": {func(r *followRun, first, second uint64) {
			r.isRefusedOf(second, native.SessionCallRefusalUnavailable, 20*time.Second)
			r.isRefusedOf(first, native.SessionCallRefusalBadRequest, 0)
		}, 20 * time.Second},
		"the newer one is told to wait behind it": {func(r *followRun, first, second uint64) {
			r.isRefusedOf(first, native.SessionCallRefusalBadRequest, 0)
			r.isRefusedOf(second, native.SessionCallRefusalUnavailable, 20*time.Second)
		}, 20 * time.Second},
		"the newer one has no answer": {func(r *followRun, first, _ uint64) {
			r.isRefusedOf(first, native.SessionCallRefusalBadRequest, 0)
		}, 20 * time.Second},
		"both are malformed": {func(r *followRun, first, second uint64) {
			r.isRefusedOf(first, native.SessionCallRefusalBadRequest, 0)
			r.isRefusedOf(second, native.SessionCallRefusalBadRequest, 0)
		}, time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, first, second, _, _ := asksTwice(t)
			run.answers(r, first, second)
			if due := r.f.next(r.now, false); due.refused != native.SessionCallRefusalBadRequest {
				t.Fatalf("the host hears %q, want that the call is malformed", due.refused)
			}
			if after := r.waits(); after != run.goes {
				t.Fatalf("the list goes after %s, want %s", after, run.goes)
			}
		})
	}
}

func TestFollows_FO18_AMalformedTryIsTheAnswerToTheEndAndIsHeardOf(t *testing.T) {
	t.Parallel()
	for _, isOlder := range []bool{false, true} {
		for _, beat := range []time.Duration{time.Second / 2, time.Second, time.Minute} {
			t.Run(fmt.Sprintf("the older try %t, a heartbeat after %s", isOlder, beat), func(t *testing.T) {
				t.Parallel()
				r := signedInWith(t, topicC)
				r.f.end(r.now.Add(10*time.Second), time.Second)
				r.f.next(r.now, false)
				malformed := r.f.call.number
				r.now = r.now.Add(time.Second)
				r.f.next(r.now, false)
				if !isOlder {
					malformed = r.f.call.number
				}
				r.isRefusedOf(malformed, native.SessionCallRefusalBadRequest, 0)
				if due := r.f.next(r.now, false); due.refused != native.SessionCallRefusalBadRequest {
					t.Fatalf("the host hears %q, want that the end is malformed", due.refused)
				}
				r.now = r.now.Add(beat)
				if due := r.f.next(r.now, false); due.list != nil {
					t.Fatalf("%+v goes, want nothing: a try of the end is answered", due.list)
				}
				r.f.freed(r.now)
				if due := r.f.next(r.now, false); due.list == nil || due.list.End == "" {
					t.Fatalf("%+v goes with the heartbeat, want the end once more", due.list)
				}
			})
		}
	}
}

func TestFollows_FO21_AMalformedTryHasBroughtNothing(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicD)
	r.wishes(topicC, false)
	r.brings("list add c, on l1:11")
	r.isRefused(native.SessionCallRefusalBadRequest, 0)
	r.brings("refused: bad_request")
	r.wishes(topicC, true)
	r.f.freed(r.now)
	r.brings("list remove c, on l1:11")
	r.hears(changedList("l1", 12, topicD, topicC))
	r.brings("save l1:12 [d c], on c changed_elsewhere", "list remove c, on l1:12")
}

func TestFollows_FO14_TheWaitOfTheNewestCallHoldsTheSignInThatIsOwed(t *testing.T) {
	t.Parallel()
	for owed, beats := range map[string]func(r *followRun){
		"the service wants the names": func(r *followRun) { r.beats("l1", 11, wantsNames) },
		"the log is another one":      func(r *followRun) { r.beats("l2", 5) },
	} {
		t.Run(owed, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.wishes(topicA, false)
			r.brings("list add a, on l1:11")
			beats(r)
			r.now = r.now.Add(3 * time.Second)
			r.brings()
			r.isRefusedOf(r.f.call.number, native.SessionCallRefusalUnavailable, 30*time.Second)
			if after := r.waits(); after != 30*time.Second {
				t.Fatalf("the sign-in goes after %s, want 30s", after)
			}
		})
	}
}

func TestFollows_Tries_AShortWaitOfTheEarlierTryCutsNoPauseOfTheLaterOne(t *testing.T) {
	t.Parallel()
	r, first, _, _, _ := asksTwice(t)
	r.isRefusedOf(first, native.SessionCallRefusalUnavailable, time.Second)
	r.now = r.now.Add(20*time.Second - time.Millisecond)
	r.brings()
	r.now = r.now.Add(time.Millisecond)
	r.brings("list add a b, on l1:11")
}

func asksWhileASignInIsOut(t *testing.T) (r *followRun, late uint64) {
	t.Helper()
	r = signedInWith(t, topicC)
	r.beats("l1", 9)
	r.brings("list on l1:11")
	query := r.f.call.number
	r.beats("l1", 9, wantsNames)
	r.now = r.now.Add(10 * time.Second)
	r.brings("list start, on l1:11")
	signIn := r.f.call.number
	r.hearsOf(query, changedList("l1", 9, topicC))
	r.brings()
	r.now = r.now.Add(20 * time.Second)
	r.brings("list start, on l1:11")
	late = r.f.call.number
	r.hearsOf(signIn, changedList("l1", 9, topicC))
	r.brings("asks the host")
	return r, late
}

func givesASignInUp(t *testing.T) (r *followRun, given uint64) {
	t.Helper()
	r = signedInWith(t, topicC)
	r.beats("l1", 11, wantsNames)
	r.brings("list start, on l1:11")
	given = r.f.call.number
	r.f.otherLog("l2")
	return r, given
}

func TestFollows_LO12_NoTryPassesTheQuestionToTheHost(t *testing.T) {
	t.Parallel()
	t.Run("the host needs a minute", func(t *testing.T) {
		t.Parallel()
		r, _ := asksWhileASignInIsOut(t)
		for _, pause := range []time.Duration{10 * time.Second, 20 * time.Second, 30 * time.Second} {
			r.now = r.now.Add(pause)
			r.brings()
			if at := r.f.wake(r.now); !at.IsZero() {
				t.Fatalf("the library wakes after %s, and only the host can go on", at.Sub(r.now))
			}
		}
		r.f.hostList(nil, true, r.now)
		r.brings("save l1:9 [c]", "list start, on l1:9")
	})
	t.Run("the host answers at once", func(t *testing.T) {
		t.Parallel()
		r, _ := asksWhileASignInIsOut(t)
		r.f.hostList(nil, true, r.now)
		r.brings("save l1:9 [c]", "list start, on l1:9")
	})
	t.Run("the sign-in that is out is stored late", func(t *testing.T) {
		t.Parallel()
		r, late := asksWhileASignInIsOut(t)
		r.hearsOf(late, storedList("l1", 15, topicC))
		r.brings()
		if r.f.mail().reads {
			t.Error("mail is read, and the host has not answered yet")
		}
		r.f.hostList(nil, true, r.now)
		r.brings("save l1:9 [c]", "list start, on l1:9")
		r.saves()
		r.isOvertaken(changedList("l1", 15, topicC), 5*time.Second)
		r.brings("save l1:15 [c]", "list start, on l1:15")
	})
	t.Run("a save holds the next list", func(t *testing.T) {
		t.Parallel()
		r, _ := asksWhileASignInIsOut(t)
		c := hostChangeMarked(topicB, 40)
		r.f.hostList([]followChange{c}, true, r.now)
		r.brings("save l1:9 [c], on b changed_elsewhere")
		r.now = r.now.Add(time.Minute)
		r.brings()
		r.saves()
		r.brings("list start, on l1:9")
	})
}

func TestFollows_FO18_TheEndWaitsForASignInThatWasGivenUp(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		passes func(r *followRun, signIn uint64)
		end    string
	}{
		"it is stored": {func(r *followRun, signIn uint64) { r.hearsOf(signIn, storedList("l1", 15, topicC)) }, "list end l1:15"},
		"its connection breaks": {func(r *followRun, _ uint64) {
			r.f.disconnect()
			r.f.connect(false, r.now)
		}, "list end l1:11"},
		"its rights are gone": {func(r *followRun, _ uint64) {
			r.f.disconnect()
			r.f.renewed("other rights", r.now)
			r.f.connect(true, r.now)
		}, "list end l1:11"},
		"no answer comes": {func(r *followRun, _ uint64) { r.now = r.now.Add(20 * time.Second) }, "list end l1:11"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, signIn := givesASignInUp(t)
			r.f.end(r.now.Add(20*time.Second), endPauseMost)
			r.brings()
			run.passes(r, signIn)
			r.brings(run.end)
		})
	}
	t.Run("an older call is answered first", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.beats("l1", 12)
		r.brings("list on l1:11")
		query := r.f.call.number
		r.beats("l1", 12, wantsNames)
		r.now = r.now.Add(10 * time.Second)
		r.brings("list start, on l1:11")
		signIn := r.f.call.number
		r.f.otherLog("l2")
		r.f.end(r.now.Add(20*time.Second), endPauseMost)
		r.hearsOf(query, changedList("l1", 12, topicC))
		r.brings()
		r.hearsOf(signIn, storedList("l1", 15, topicC))
		r.brings("list end l1:15")
	})
}

func TestFollows_FO17_ANewerFollowWaitsForTheTimeInLaterToo(t *testing.T) {
	t.Parallel()
	for _, newest := range []bool{false, true} {
		r := signedInWith(t, topicC)
		first := r.wishes(topicA, false)
		r.brings("list add a, on l1:11")
		r.now = r.now.Add(time.Second)
		second := r.wishes(topicA, newest)
		r.hears(inLater(storedList("l1", 12, topicC), topicA))
		if newest {
			r.brings("save l1:12 [c]", "list remove a, on l1:12")
			continue
		}
		r.brings("save l1:12 [c]")
		r.saves()
		r.now = r.now.Add(30*time.Second - time.Millisecond)
		r.brings()
		r.now = r.now.Add(time.Millisecond)
		r.brings("list add a, on l1:12")
		r.hears(storedList("l1", 13, topicC, topicA))
		r.brings("save l1:13 [c a], " + first + ", " + second)
	}
}

func TestFollows_FO17_AShortTimeInLaterCountsAsASecond(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	a := inLater(storedList("l1", 12, topicC), topicA)
	a.Later.RetryAfterMs = 10
	r.hears(a)
	r.brings("save l1:12 [c]")
	r.saves()
	r.now = r.now.Add(time.Second - time.Millisecond)
	r.brings()
	r.now = r.now.Add(time.Millisecond)
	r.brings("list add a, on l1:12")
}

func TestFollows_FO7_EndsThatAreTooLongTogetherGoInSeveralCalls(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	var ends []string
	for n := range 5 {
		ends = append(ends, r.wishes(fmt.Sprintf("notifications.e%d", n), true))
	}
	followed := r.wishes(topicA, false)
	tooLong := func() { r.isRefused(native.SessionCallRefusalListTooLarge, 0) }
	r.brings("list add a, remove e0 e1 e2 e3 e4, on l1:11")
	tooLong()
	r.brings("list remove e0 e1 e2 e3 e4, on l1:11")
	tooLong()
	r.brings("list remove e0 e1, on l1:11")
	r.hears(storedList("l1", 12, topicC))
	r.brings("save l1:12 [c], "+strings.Join(ends[:2], ", "), "list remove e2 e3, on l1:12")
	r.saves()
	r.hears(storedList("l1", 13, topicC))
	r.brings("save l1:13 [c], "+strings.Join(ends[2:4], ", "), "list remove e4, on l1:13")
	r.saves()
	r.hears(storedList("l1", 14, topicC))
	r.brings("save l1:14 [c], "+ends[4], "list add a, on l1:14")
	r.saves()
	r.hears(storedList("l1", 15, topicC, topicA))
	r.brings("save l1:15 [c a], " + followed)
	r.saves()
	for n := range 3 {
		r.wishes(fmt.Sprintf("notifications.f%d", n), true)
	}
	r.brings("list remove f0 f1 f2, on l1:15")
}

func TestFollows_FO7_OnlyAFollowThatIsTooLongAloneIsDropped(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	first := r.wishes(topicA, false)
	second := r.wishes(topicB, false)
	third := r.wishes(topicD, false)
	ended := r.wishes(topicC, true)
	tooLong := func() { r.isRefused(native.SessionCallRefusalListTooLarge, 0) }
	r.brings("list add a b d, remove c, on l1:11")
	tooLong()
	r.brings("list remove c, on l1:11")
	r.hears(storedList("l1", 12))
	r.brings("save l1:12 [], "+ended, "list add a, on l1:12")
	r.saves()
	r.hears(storedList("l1", 13, topicA))
	r.brings("save l1:13 [a], "+first, "list add b, on l1:13")
	r.saves()
	tooLong()
	r.brings("save "+strings.Replace(second, "followed", native.SessionCallRefusalListTooLarge, 1), "list add d, on l1:13")
	r.saves()
	r.hears(storedList("l1", 14, topicA, topicD))
	r.brings("save l1:14 [a d], " + third)
}

func TestFollows_FO7_WhatIsNamedAsSavedMakesNoFollowTooLong(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicA, topicB, topicC)
	r.beats("l1", 11, namesGone(topicA, topicB, topicC))
	r.f.next(r.now, false)
	followed := r.wishes(topicD, false)
	r.saves()
	tooLong := func() { r.isRefused(native.SessionCallRefusalListTooLarge, 0) }
	r.brings("list add d, saved a b c, on l1:11")
	tooLong()
	r.brings("list saved a b c, on l1:11")
	tooLong()
	r.brings("list saved a, on l1:11")
	r.hears(withoutTopic(storedList("l1", 12), topicB, topicC))
	r.brings("save l1:12 []", "list saved b, on l1:12")
	r.saves()
	r.hears(withoutTopic(storedList("l1", 13), topicC))
	r.brings("save l1:13 []", "list saved c, on l1:13")
	r.saves()
	r.hears(storedList("l1", 14))
	r.brings("save l1:14 []", "list add d, on l1:14")
	r.saves()
	r.hears(storedList("l1", 15, topicD))
	r.brings("save l1:15 [d], " + followed)
}

func TestFollows_FO14_ARefusalUnderANewerWishWaitsForItsAnswer(t *testing.T) {
	t.Parallel()
	r := signedInWith(t)
	first := r.wishes(topicC, false)
	r.brings("list add c, on l1:11")
	second := r.wishes(topicC, false)
	refused := func(seq uint64) native.SessionListResult {
		a := storedList("l1", seq)
		a.Refused = []native.SessionTopicRefusal{{Topic: topicC, Reason: closedWord}}
		return a
	}
	r.hears(refused(12))
	r.brings("save l1:12 []", "list add c, on l1:12")
	r.saves()
	r.hears(refused(13))
	r.brings("save l1:13 [], " + strings.ReplaceAll(first+", "+second, "followed", closedWord))
}

func TestFollows_FO18_TheAnswerToASignInThatWasGivenUpEndsNoWaitForTheNewerOne(t *testing.T) {
	t.Parallel()
	r, given := givesASignInUp(t)
	r.now = r.now.Add(10 * time.Second)
	r.brings("list start")
	newer := r.f.call.number
	r.f.end(r.now.Add(20*time.Second), endPauseMost)
	r.hearsOf(given, storedList("l1", 15, topicC))
	r.brings()
	r.hearsOf(newer, storedList("l1", 16, topicC))
	r.brings("list end l1:16")
}

func TestFollows_FO18_TheAnswerToTheNewerSignInEndsTheWaitForTheOneThatWasGivenUp(t *testing.T) {
	t.Parallel()
	r, _ := givesASignInUp(t)
	r.now = r.now.Add(10 * time.Second)
	r.brings("list start")
	newer := r.f.call.number
	r.f.end(r.now.Add(20*time.Second), endPauseMost)
	r.brings()
	r.hearsOf(newer, storedList("l1", 16, topicC))
	r.brings("list end l1:16")
}

func TestFollows_LO2_AnotherLogsSignInTakesThePlaceOfAQuerysRepeat(t *testing.T) {
	t.Parallel()
	for name, hears := range map[string]func(r *followRun){
		"a heartbeat": func(r *followRun) { r.beats("l2", 3) },
		"a live copy": func(r *followRun) { r.f.otherLog("l2") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.beats("l1", 9)
			r.brings("list on l1:11")
			hears(r)
			r.now = r.now.Add(10*time.Second - time.Millisecond)
			r.brings()
			r.now = r.now.Add(time.Millisecond)
			r.brings("list start")
		})
	}
}

func TestFollows_FO18_ASignInBesideACallThatIsTooLongStays(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, true)
	r.wishes(topicB, true)
	r.brings("list remove a b, on l1:11")
	ends := r.f.call.number
	r.beats("l1", 11, wantsNames)
	r.now = r.now.Add(10 * time.Second)
	r.brings("list start, on l1:11")
	signIn := r.f.call.number
	r.isRefusedOf(ends, native.SessionCallRefusalListTooLarge, 0)
	r.brings()
	r.f.end(r.now.Add(20*time.Second), endPauseMost)
	r.brings()
	r.hearsOf(signIn, storedList("l1", 12, topicC))
	r.brings("list end l1:12")
}

func TestFollows_FO17_AWholeListBeginsTheTimeOfATopicInLaterAnew(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	number := r.follows(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(inLater(storedList("l1", 12, topicC), topicA))
	r.brings("save l1:12 [c]")
	r.saves()
	r.now = r.now.Add(time.Second)
	r.beats("l2", 0)
	r.brings("list start")
	r.hears(noList())
	r.brings("save marked")
	r.saves()
	r.brings("asks the host")
	r.f.hostList([]followChange{hostChange(topicC, false, 40), {topic: topicA, number: number, since: r.now}}, true, r.now)
	r.brings("list start, whole [c a]")
	r.hears(inLater(storedList("l2", 6, topicC), topicA))
	r.brings("save l2:6 [c], followed c #40")
	r.saves()
	r.now = r.now.Add(30*time.Second - time.Millisecond)
	r.brings()
	r.now = r.now.Add(time.Millisecond)
	r.brings("list add a, on l2:6")
}

func TestFollows_FO24_ALowerListUnderTheOwnRightsSettlesTheNewToken(t *testing.T) {
	t.Parallel()
	r := holdsAForeignList(t)
	r.beats("l1", 0)
	r.brings("asks for a token")
	r.f.renewed("ours", r.now)
	r.brings("list on l1:14")
	a := changedList("l1", 9, topicC)
	a.ContextID = "ours"
	r.hears(a)
	r.brings("asks the host")
	r.f.hostList(nil, false, r.now)
	r.brings("save l1:9 [c]")
	r.saves()
	r.brings()
}

type listAnswers func(seq uint64, q *native.SessionListRequest) native.SessionListResult

func (r *followRun) contends(lists int, answer listAnswers) (goes []string) {
	r.Helper()
	return r.contendsWith([]string{topicC}, lists, answer)
}

func (r *followRun) contendsWith(host []string, lists int, answer listAnswers) (goes []string) {
	r.Helper()
	seq, last := uint64(20), r.now
	for range 40 * lists {
		due := r.f.next(r.now, false)
		if due.asksHost {
			var changes []followChange
			for i, topic := range host {
				changes = append(changes, hostChange(topic, false, 40+uint64(len(host))*seq+uint64(i)))
			}
			r.f.hostList(changes, true, r.now)
		}
		if due.token {
			r.f.renewed(r.f.context, r.now)
		}
		if due.news != nil {
			r.f.isSaved(due.news.number, r.now)
		}
		if due.list == nil {
			if due.asksHost || due.token || due.news != nil {
				continue
			}
			at := r.f.wake(r.now)
			if at.IsZero() {
				return append(goes, "nothing")
			}
			r.now = at
			continue
		}
		goes = append(goes, r.now.Sub(last).String())
		if len(goes) == lists {
			return goes
		}
		seq, last = seq+1, r.now
		if a := answer(seq, due.list); a.Status == "" {
			r.isRefused(native.SessionCallRefusalListTooLarge, 0)
		} else {
			r.hears(a)
		}
	}
	r.Fatalf("%v go, and then no more", goes)
	return nil
}

func contested(logID, context string, topics ...string) listAnswers {
	return func(seq uint64, _ *native.SessionListRequest) native.SessionListResult {
		a := changedList(logID, seq, topics...)
		a.ContextID = context
		return a
	}
}

func TestFollows_FO24_AListThatOthersAlwaysOvertakeGoesWithGrowingPauses(t *testing.T) {
	t.Parallel()
	signedIn := func(also func(r *followRun)) func(t *testing.T) *followRun {
		return func(t *testing.T) *followRun {
			r := signedInWith(t, topicC, topicB)
			also(r)
			return r
		}
	}
	underNewRights := func(r *followRun) {
		r.f.disconnect()
		r.f.renewed("narrow", r.now)
		r.f.connect(true, r.now)
	}
	for name, run := range map[string]struct {
		begins func(t *testing.T) *followRun
		answer listAnswers
	}{
		"a follow of the agent":    {signedIn(func(r *followRun) { r.wishes(topicA, false) }), contested("l1", "", topicC)},
		"an end of the agent":      {signedIn(func(r *followRun) { r.wishes(topicB, true) }), contested("l1", "", topicC, topicB)},
		"new rights":               {signedIn(underNewRights), contested("l1", "narrow", topicC)},
		"new rights against wider": {signedIn(underNewRights), contested("l1", "full", topicC)},
		"new rights and a follow":  {signedIn(func(r *followRun) { underNewRights(r); r.wishes(topicA, false) }), contested("l1", "full", topicC)},
		"the names are wanted":     {signedIn(func(r *followRun) { r.beats("l1", 11, wantsNames) }), contested("l1", "", topicC)},
		"another log":              {signedIn(func(r *followRun) { r.f.otherLog("l2") }), contested("l2", "", topicC)},
		"the start of a program":   {func(t *testing.T) *followRun { return runsWith(t, savedList(10, topicC)) }, contested("l1", "", topicC)},
		"a whole list":             {func(t *testing.T) *followRun { return sendsWholeAgain(t, topicC) }, contested("l1", "", topicC)},
		"a removal to name as saved": {
			signedIn(func(r *followRun) { r.beats("l1", 11, namesGone(topicB)) }),
			func(seq uint64, _ *native.SessionListRequest) native.SessionListResult {
				return withoutTopic(changedList("l1", seq, topicC), topicB)
			},
		},
		"lower and lower lists": {
			signedIn(func(r *followRun) { r.wishes(topicA, false) }),
			func(seq uint64, _ *native.SessionListRequest) native.SessionListResult {
				return changedList("l1", 31-seq, topicC)
			},
		},
		"another log each time": {
			signedIn(func(r *followRun) { r.wishes(topicA, false) }),
			func(seq uint64, _ *native.SessionListRequest) native.SessionListResult {
				return changedList(fmt.Sprint("l", seq), seq, topicC)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := run.begins(t).contends(7, run.answer); !slices.Equal(got, []string{"0s", "0s", "5s", "10s", "20s", "30s", "30s"}) {
				t.Fatalf("the lists go after %v", got)
			}
		})
	}
}

func sendsWholeAgain(t *testing.T, topics ...string) *followRun {
	r := sendsWhole(t, topics...)
	r.f.disconnect()
	r.f.connect(false, r.now)
	return r
}

func TestFollows_FO24_ASignInBetweenTwoTriesBeginsNoPauseAnew(t *testing.T) {
	t.Parallel()
	t.Run("the rights are stored before each try", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.f.renewed("ours", r.now)
		r.wishes(topicA, false)
		got := r.contends(9, func(seq uint64, q *native.SessionListRequest) native.SessionListResult {
			if len(q.Add) == 0 {
				return storedList("l1", seq, topicC)
			}
			return contested("l1", "theirs", topicC)(seq, q)
		})
		if want := []string{"0s", "0s", "0s", "0s", "5s", "0s", "10s", "0s", "20s"}; !slices.Equal(got, want) {
			t.Fatalf("the rights and the follow go after %v, want %v", got, want)
		}
	})
	t.Run("the rights are stored before each word that a removal is saved", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC, topicB)
		r.f.renewed("ours", r.now)
		r.beats("l1", 11, namesGone(topicB))
		got := r.contends(9, func(seq uint64, q *native.SessionListRequest) native.SessionListResult {
			if len(q.Saved) == 0 {
				return withoutTopic(storedList("l1", seq, topicC), topicB)
			}
			return withoutTopic(contested("l1", "theirs", topicC)(seq, q), topicB)
		})
		if want := []string{"0s", "0s", "0s", "0s", "5s", "0s", "10s", "0s", "20s"}; !slices.Equal(got, want) {
			t.Fatalf("the rights and the word go after %v, want %v", got, want)
		}
	})
	for name, comes := range map[string]func(r *followRun){
		"the names are wanted": func(r *followRun) { r.beats("l1", 23, wantsNames) },
		"another log":          func(r *followRun) { r.f.otherLog("l2") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.wishes(topicA, false)
			r.contends(3, contested("l1", "", topicC))
			r.hears(changedList("l1", 23, topicC))
			r.f.next(r.now, false)
			r.saves()
			comes(r)
			if got := r.contends(4, contested(map[bool]string{true: "l2", false: "l1"}[r.f.log == ""], "", topicC)); !slices.Equal(got, []string{"10s", "20s", "30s", "30s"}) {
				t.Fatalf("the sign-in goes after %v", got)
			}
		})
	}
}

func TestFollows_FO24_ThePausesEndWithTheirList(t *testing.T) {
	t.Parallel()
	isAnew := func(t *testing.T, r *followRun) {
		t.Helper()
		if got := r.contends(3, contested("l1", "", topicC)); !slices.Equal(got, []string{"0s", "0s", "5s"}) {
			t.Fatalf("the next list goes after %v", got)
		}
	}
	for name, ends := range map[string]func(r *followRun){
		"it is stored":                     func(r *followRun) { r.hears(storedList("l1", 40, topicC, topicA)) },
		"its topic waits for a later time": func(r *followRun) { r.hears(inLater(storedList("l1", 40, topicC), topicA)) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.f.wishes(topicA, false, true, r.now)
			r.contends(4, contested("l1", "", topicC))
			ends(r)
			r.f.next(r.now, false)
			r.saves()
			r.f.next(r.now, false)
			r.wishes(topicD, false)
			isAnew(t, r)
		})
	}
	t.Run("another program has named the removal, and nothing is left to send", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC, topicB)
		r.beats("l1", 11, namesGone(topicB))
		r.contends(4, func(seq uint64, _ *native.SessionListRequest) native.SessionListResult {
			return withoutTopic(changedList("l1", seq, topicC), topicB)
		})
		r.hears(changedList("l1", 24, topicC))
		r.brings("save l1:24 [c]")
		r.saves()
		r.brings()
		r.wishes(topicA, false)
		isAnew(t, r)
	})
	t.Run("a query is no list of the agent", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		for seq := uint64(12); seq < 16; seq++ {
			r.beats("l1", seq)
			r.f.next(r.now, false)
			r.hears(changedList("l1", seq, topicC))
			r.f.next(r.now, false)
			r.saves()
			r.f.next(r.now, false)
		}
		r.wishes(topicA, false)
		isAnew(t, r)
	})
	t.Run("a follow that came while a query was out", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.beats("l1", 12)
		r.f.next(r.now, false)
		r.wishes(topicA, false)
		r.hears(changedList("l1", 12, topicC))
		isAnew(t, r)
	})
	t.Run("a removal that is being told leaves a newer follow its pauses", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.wishes(topicA, false)
		r.contends(4, contested("l1", "", topicC))
		r.hears(changedList("l1", 24, topicC))
		r.f.next(r.now, false)
		r.beats("l1", 24, namesGone(topicA))
		r.saves()
		r.f.next(r.now, false)
		r.saves()
		if got := r.contends(3, contested("l1", "", topicC)); !slices.Equal(got, []string{"20s", "30s", "30s"}) {
			t.Fatalf("the lists go after %v", got)
		}
	})
	t.Run("a query beside a follow that waits", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.f.wishes(topicA, false, false, r.now)
		r.f.pending(topicA).at = r.now.Add(time.Minute)
		for seq := uint64(12); seq < 16; seq++ {
			r.beats("l1", seq)
			r.f.next(r.now, false)
			r.hears(changedList("l1", seq, topicC))
			r.f.next(r.now, false)
			r.saves()
		}
		r.wishes(topicD, false)
		isAnew(t, r)
	})
	t.Run("a new connection leaves it as it is", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.wishes(topicA, false)
		r.contends(4, contested("l1", "", topicC))
		r.hears(changedList("l1", 24, topicC))
		r.f.disconnect()
		r.f.connect(false, r.now)
		if got := r.contends(3, contested("l1", "", topicC)); !slices.Equal(got, []string{"20s", "30s", "30s"}) {
			t.Fatalf("on the new connection the lists go after %v", got)
		}
	})
}

func TestFollows_FO18_AWordOnASaveThatComesLateChangesNothing(t *testing.T) {
	t.Parallel()
	isLost := func(t *testing.T) *followRun {
		r := signedInWith(t, topicC)
		r.beats("l1", 0)
		r.f.next(r.now, false)
		r.hears(noList())
		return r
	}
	isGone := func(t *testing.T) *followRun {
		r := signedInWith(t, topicC)
		r.f.fresh = true
		r.beats("l1", 0)
		r.f.next(r.now, false)
		r.hears(noList())
		r.f.next(r.now, false)
		r.f.hostList(nil, false, r.now)
		return r
	}
	isOver := func(t *testing.T) *followRun {
		r := sendsWhole(t, topicC)
		r.hears(storedList("l1", 12, topicC))
		r.f.next(r.now, false)
		r.saves()
		r.f.recordIsRead(true)
		return r
	}
	for name, begins := range map[string]func(t *testing.T) *followRun{
		"a list": func(t *testing.T) *followRun {
			r := signedInWith(t, topicC)
			r.wishes(topicA, false)
			r.f.next(r.now, false)
			r.hears(storedList("l1", 12, topicC, topicA))
			return r
		},
		"a removal": func(t *testing.T) *followRun {
			r := signedInWith(t, topicC)
			r.beats("l1", 11, namesGone(topicC))
			return r
		},
		"the mark":              isLost,
		"the follows are gone":  isGone,
		"the end of a recovery": isOver,
	} {
		for event, comes := range map[string]func(r *followRun){
			"the session ends":       func(r *followRun) { r.f.end(r.now.Add(10*time.Second), endPauseMost) },
			"the mail is read again": func(r *followRun) { r.f.recordIsRead(false) },
			"a new connection": func(r *followRun) {
				r.f.disconnect()
				r.f.connect(true, r.now)
			},
			"the list is lost again": func(r *followRun) {
				r.beats("l1", 0)
				if r.f.next(r.now, false); r.f.call.number != 0 {
					r.hears(noList())
				}
			},
		} {
			for _, isPutOff := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, and %s, put off %t", name, event, isPutOff), func(t *testing.T) {
					t.Parallel()
					r := begins(t)
					news := r.f.next(r.now, false).news
					if news == nil {
						t.Fatal("the host gets nothing to save")
					}
					comes(r)
					isKept := r.f.given && r.f.news[0] == news
					if isKept == r.f.state().isTheEnd() {
						t.Fatalf("the save is kept: %t", isKept)
					}
					waits := len(r.f.news)
					word := r.f.isSaved
					if isPutOff {
						word = r.f.isPutOff
					}
					for range 2 {
						word(news.number, r.now)
						r.f.isSaved(news.number+100, r.now)
						r.f.isPutOff(news.number+100, r.now)
						r.f.hostList(nil, false, r.now)
						r.f.next(r.now, false)
					}
					if isKept && !isPutOff && len(r.f.news) > 0 && r.f.news[0] == news || !isKept && len(r.f.news) != waits {
						t.Fatalf("after the word %d saves wait, and before it %d", len(r.f.news), waits)
					}
				})
			}
		}
	}
}

func TestFollows_FO18_WhatTheHostAnswersAfterTheEndIsIgnored(t *testing.T) {
	t.Parallel()
	topicsOf := func(changes []followChange, known bool) func(r *followRun) {
		return func(r *followRun) { r.f.hostList(changes, known, r.now) }
	}
	asks := func(t *testing.T, fresh bool, a native.SessionListResult) *followRun {
		r := signedInWith(t, topicC)
		r.f.fresh = fresh
		r.beats("l1", 0)
		r.f.next(r.now, false)
		r.hears(a)
		r.brings("asks the host")
		return r
	}
	for question, begins := range map[string]func(t *testing.T) *followRun{
		"no list":      func(t *testing.T) *followRun { return asks(t, true, noList()) },
		"a lower list": func(t *testing.T) *followRun { return asks(t, false, changedList("l1", 9)) },
		"a token": func(t *testing.T) *followRun {
			r := signedInWith(t, topicC)
			r.f.renewed("ours", r.now)
			r.brings("list on l1:11")
			r.hears(contested("l1", "theirs", topicC)(12, nil))
			r.brings("asks for a token", "save l1:12 [c]")
			return r
		},
	} {
		for answer, comes := range map[string]func(r *followRun){
			"its topics":  topicsOf([]followChange{hostChange(topicC, false, 40), hostChange(topicA, false, 41)}, true),
			"not known":   topicsOf(nil, false),
			"a new token": func(r *followRun) { r.f.renewed("others", r.now) },
		} {
			for _, isOut := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %s, the end is out %t", question, answer, isOut), func(t *testing.T) {
					t.Parallel()
					r := begins(t)
					end := "list end " + r.f.listID
					r.f.end(r.now.Add(20*time.Second), endPauseMost)
					if isOut {
						r.brings(end)
						comes(r)
					} else {
						comes(r)
						r.brings(end)
					}
					r.brings()
					r.hears(storedList("l1", 13))
					r.now = r.now.Add(5 * time.Minute)
					r.brings()
					if len(r.f.changes) != 0 || r.f.context == "others" {
						t.Fatalf("after the end the library keeps %d changes and the rights %q", len(r.f.changes), r.f.context)
					}
				})
			}
		}
	}
}

func TestFollows_FO18_TheLibraryWakesForTheBoundOfTheEnd(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 11, wantsNames)
	r.brings("list start, on l1:11")
	bound := r.now.Add(20 * time.Second)
	r.f.end(bound, endPauseMost)
	r.brings()
	if at := r.f.wake(r.now); at != bound {
		t.Fatalf("with a sign-in out the library wakes after %s, want at the bound of the end, after 20s", at.Sub(r.now))
	}
	r.now = bound
	r.brings("list end l1:11")
}

func TestFollows_FO12_ATryThatWasRefusedExplainsNothing(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		refuses func(r *followRun)
		says    string
	}{
		"the call was too large": {func(r *followRun) { r.isRefused(native.SessionCallRefusalListTooLarge, 0) }, "save l1:12 [b], off c changed_elsewhere"},
		"no list was there":      {func(r *followRun) { r.hears(noList()); r.f.next(r.now, false); r.saves() }, "save l1:12 [b], off c changed_elsewhere"},
	} {
		t.Run("an end, and "+name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC, topicB)
			r.wishes(topicC, true)
			r.wishes(topicA, false)
			r.f.next(r.now, false)
			run.refuses(r)
			r.follows(topicC, false)
			r.f.next(r.now, false)
			r.hears(changedList("l1", 12, topicB))
			if due := r.f.next(r.now, false); due.news == nil || saveText(due.news) != run.says {
				t.Fatalf("%+v comes, want %q", due.news, run.says)
			}
		})
	}
	t.Run("a follow, and another program follows the topic", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t)
		r.wishes(topicC, false)
		r.wishes(topicB, false)
		r.brings("list add c b, on l1:11")
		r.wishes(topicC, true)
		r.isRefused(native.SessionCallRefusalListTooLarge, 0)
		r.brings("list remove c, on l1:11")
		r.hears(changedList("l1", 12, topicC))
		r.brings("save l1:12 [c], on c changed_elsewhere", "list remove c, on l1:12")
	})
}

func TestFollows_FO24_AListThatIsThroughLeavesNoPause(t *testing.T) {
	t.Parallel()
	t.Run("a query goes at once", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC, topicB)
		r.beats("l1", 11, namesGone(topicB))
		r.contends(4, func(seq uint64, _ *native.SessionListRequest) native.SessionListResult {
			return withoutTopic(changedList("l1", seq, topicC), topicB)
		})
		r.hears(changedList("l1", 24, topicC))
		r.beats("l1", 25)
		r.brings("save l1:24 [c]", "list on l1:24")
	})
	t.Run("the next change comes in the same moment", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.wishes(topicA, false)
		r.contends(4, contested("l1", "", topicC))
		r.hears(storedList("l1", 40, topicC, topicA))
		r.wishes(topicD, false)
		if got := r.contends(3, contested("l1", "", topicC, topicA)); !slices.Equal(got, []string{"0s", "0s", "5s"}) {
			t.Fatalf("the next list goes after %v", got)
		}
	})
}

func TestFollows_FO18_AnotherCallsRefusalEndsNoWaitForTheSignIn(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, true)
	r.wishes(topicB, true)
	r.brings("list remove a b, on l1:11")
	ends := r.f.call.number
	r.f.mailHasNoList(r.now)
	r.beats("l1", 11, wantsNames)
	r.now = r.now.Add(10 * time.Second)
	r.brings("list start, on l1:11")
	signIn := r.f.call.number
	r.f.end(r.now.Add(20*time.Second), endPauseMost)
	r.isRefusedOf(ends, native.SessionCallRefusalListTooLarge, 0)
	r.brings()
	r.hearsOf(signIn, storedList("l1", 12, topicC))
	r.brings("list end l1:12")
}

func TestFollows_FO24_AStoredChangeEndsThePausesOfANewerOne(t *testing.T) {
	t.Parallel()
	for name, a := range map[string]native.SessionListResult{
		"it is stored":                  storedList("l1", 40, topicC, topicA),
		"it is stored for a later time": inLater(storedList("l1", 40, topicC), topicA),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.wishes(topicA, false)
			r.contends(4, contested("l1", "", topicC))
			r.wishes(topicD, false)
			r.hears(a)
			if got := r.contends(3, contested("l1", "", a.List.Topics...)); !slices.Equal(got, []string{"0s", "0s", "5s"}) {
				t.Fatalf("the change that came while the other was out goes after %v", got)
			}
		})
	}
}

func TestFollows_FO24_AStoredWordOnARemovalEndsThePausesOfALaterChange(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC, topicB)
	r.beats("l1", 11, namesGone(topicB))
	r.contends(4, func(seq uint64, _ *native.SessionListRequest) native.SessionListResult {
		return withoutTopic(changedList("l1", seq, topicC), topicB)
	})
	r.wishes(topicD, false)
	r.hears(withoutTopic(storedList("l1", 40, topicC), topicB))
	if got := r.contends(3, contested("l1", "", topicC)); !slices.Equal(got, []string{"0s", "0s", "5s"}) {
		t.Fatalf("the change that came while the word was out goes after %v", got)
	}
}

func TestFollows_FO24_AChangeThatIsLeftBehindKeepsItsPauses(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.wishes(topicB, false)
	r.f.next(r.now, false)
	r.hears(changedList("l1", 12, topicC))
	r.f.next(r.now, false)
	r.saves()
	r.contends(3, contested("l1", "", topicC))
	r.isRefused(native.SessionCallRefusalListTooLarge, 0)
	due := r.f.next(r.now, false)
	if due.list == nil || !slices.Equal(due.list.Add, []string{topicA}) {
		t.Fatalf("after a call that is too large %+v goes, want A alone", due.list)
	}
	r.hears(storedList("l1", 30, topicC, topicA))
	if got := r.contends(3, contested("l1", "", topicC, topicA)); !slices.Equal(got, []string{"0s", "20s", "30s"}) {
		t.Fatalf("the follow that is left goes after %v", got)
	}
}

func TestFollows_FO24_AStoredSignInLeavesNoPauseToALaterChange(t *testing.T) {
	t.Parallel()
	r := runsWith(t, savedList(10, topicC))
	r.contends(4, contested("l1", "", topicC))
	r.wishes(topicA, false)
	r.hears(storedList("l1", 40, topicC))
	if got := r.contends(3, contested("l1", "", topicC)); !slices.Equal(got, []string{"0s", "0s", "5s"}) {
		t.Fatalf("the follow that has not gone out before goes after %v", got)
	}
}

func TestFollows_FO24_AListUnderTheOwnRightsLeavesNoneToState(t *testing.T) {
	t.Parallel()
	for _, seq := range []uint64{9, 15} {
		t.Run(fmt.Sprint("the list is l1:", seq), func(t *testing.T) {
			t.Parallel()
			r := holdsAForeignList(t)
			r.beats("l1", 0)
			r.brings("asks for a token")
			r.f.renewed("ours", r.now)
			r.brings("list on l1:14")
			r.wishes(topicA, false)
			a := changedList("l1", seq, topicC)
			a.ContextID = "ours"
			r.hears(a)
			if seq == 9 {
				r.brings("asks the host")
				r.f.hostList(nil, false, r.now)
			}
			r.brings(fmt.Sprintf("save l1:%d [c]", seq), fmt.Sprintf("list add a, on l1:%d", seq))
		})
	}
}

func TestFollows_FO24_ASecondChangedOfAnotherLogWaitsForItsPause(t *testing.T) {
	t.Parallel()
	for _, isOvertaken := range []bool{false, true} {
		t.Run(fmt.Sprint("another changed came before ", isOvertaken), func(t *testing.T) {
			t.Parallel()
			saved := savedList(10, topicC)
			saved.wasAsked = true
			r := runsWith(t, saved)
			r.brings("list start, on l1:10")
			if isOvertaken {
				r.hears(changedList("l1", 11, topicC))
				r.brings("save l1:11 [c]", "list start, on l1:11")
				r.saves()
			}
			r.hears(changedList("l2", 2))
			r.brings("asks the host")
			r.f.hostList([]followChange{hostChange(topicC, false, 40)}, true, r.now)
			r.brings("save l2:2 [], on c changed_elsewhere")
			r.saves()
			if isOvertaken {
				r.now = r.now.Add(5*time.Second - time.Nanosecond)
				r.brings()
				r.now = r.now.Add(time.Nanosecond)
			}
			r.brings("list start, on l2:2")
		})
	}
}

func TestFollows_FO24_APassiveListWithoutAnAnswerGoesWithGrowingPauses(t *testing.T) {
	t.Parallel()
	for name, a := range map[string]*native.SessionCallAnswer[native.SessionListResult]{
		"the answer cannot be read":      nil,
		"a changed comes without a list": {Result: &native.SessionListResult{Status: native.SessionListStatusChanged}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := holdsAForeignList(t)
			r.beats("l1", 0)
			r.brings("asks for a token")
			r.f.renewed("ours", r.now)
			for _, pause := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second, 30 * time.Second} {
				r.brings("list on l1:14")
				r.f.answered(r.f.call.number, a, r.now)
				r.now = r.now.Add(pause - time.Nanosecond)
				r.brings()
				r.now = r.now.Add(time.Nanosecond)
			}
		})
	}
}

func TestFollows_FO24_NoTokenCutsThePausesOfARightsList(t *testing.T) {
	t.Parallel()
	for _, isNew := range []bool{false, true} {
		t.Run(fmt.Sprint("the token brings new rights ", isNew), func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.beats("l1", 12)
			r.brings("list on l1:11")
			var goes []string
			context, last := "ours", r.now
			for seq := uint64(12); len(goes) < 6; {
				switch due := r.f.next(r.now, false); {
				case due.token:
					if isNew {
						context += "+"
					}
					r.f.renewed(context, r.now)
				case due.news != nil && due.list == nil:
					r.saves()
				case r.f.call.number != 0:
					if seq > 12 {
						goes, last = append(goes, r.now.Sub(last).String()), r.now
					}
					a := changedList("l1", seq, topicC)
					a.ContextID = fmt.Sprint("theirs ", seq)
					r.hears(a)
					seq++
				default:
					r.now = r.f.wake(r.now)
				}
			}
			if want := []string{"0s", "5s", "10s", "20s", "30s", "30s"}; !slices.Equal(goes, want) {
				t.Fatalf("against other rights each time the lists go after %v, want %v", goes, want)
			}
		})
	}
}

func TestFollows_FO3_AThirdProgramStoresBeforeEachTry(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	followed := r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	for i, pause := range []time.Duration{0, 5 * time.Second, 10 * time.Second} {
		seq := uint64(12 + i)
		r.hears(changedList("l1", seq, topicC))
		r.f.next(r.now, false)
		r.saves()
		if pause > 0 {
			r.now = r.now.Add(pause - time.Nanosecond)
			r.brings()
			r.now = r.now.Add(time.Nanosecond)
			r.brings(fmt.Sprintf("list add a, on l1:%d", seq))
		}
	}
	r.hears(storedList("l1", 15, topicC, topicA))
	r.brings("save l1:15 [c a], " + followed)
}

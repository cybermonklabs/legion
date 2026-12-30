package nativeclient

import (
	"fmt"
	"slices"
	"strings"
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
	for _, saved := range []followRecord{{}, savedList(10, topicC)} {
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

func TestFollows_FO12_NoOtherSaveHoldsTheQuestionToTheHost(t *testing.T) {
	t.Parallel()
	t.Run("a removal is being told", func(t *testing.T) {
		t.Parallel()
		r := runsWith(t, savedList(10, topicC, topicB))
		r.brings("list start, on l1:10")
		r.beats("l1", 10, namesGone(topicC))
		r.brings("save l1:10 [b], " + cGone)
		r.hears(changedList("l1", 9, topicB))
		r.brings("asks the host")
		r.f.hostList([]followChange{hostChange(topicB, false, 40)}, true, r.now)
		r.brings("list start, on l1:9")
		r.saves()
		r.brings("save l1:9 [b]")
	})
	t.Run("a newer list is being saved", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicB)
		followed := r.wishes(topicC, false)
		r.brings("list add c, on l1:11")
		r.hears(storedList("l1", 12, topicB, topicC))
		r.brings("save l1:12 [b c], " + followed)
		r.wishes(topicA, false)
		r.brings("list add a, on l1:12")
		r.hears(changedList("l1", 9, topicB))
		r.brings("asks the host")
		r.f.hostList([]followChange{hostChange(topicB, false, 40), hostChange(topicC, false, 41)}, true, r.now)
		r.brings()
		r.saves()
		r.brings("save l1:9 [b], on c changed_elsewhere")
		r.saves()
		r.brings("list add a b c, on l1:9")
	})
}

func TestFollows_FO4_ARemovalMeanwhileTakesTheWordNotAway(t *testing.T) {
	t.Parallel()
	r := runsWith(t, savedList(10, topicC, topicB))
	r.brings("list start, on l1:10")
	r.hears(noListIn(7))
	r.brings("save marked")
	r.saves()
	r.brings("asks the host")
	r.beats("l1", 10, namesGone(topicC))
	r.f.hostList(nil, false, r.now)
	r.brings("save l1:10 [b], " + cGone)
	r.saves()
	r.brings("save gone")
	r.saves()
	r.brings("list start, whole [], since the move 7, on l1:10")
}

func TestFollows_FO5_AnotherNoListKeepsTheRecovery(t *testing.T) {
	t.Parallel()
	const whole = "list start, whole [c], on l1:10"
	again := func(r *followRun, cameBy uint64) {
		a := noList()
		a.CameBy = cameBy
		r.hears(a)
	}
	t.Run("the payload stays", func(t *testing.T) {
		t.Parallel()
		r := sendsWhole(t, topicC)
		again(r, 0)
		r.brings(whole)
		for _, pause := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second, 30 * time.Second} {
			again(r, 0)
			r.now = r.now.Add(pause - time.Millisecond)
			r.brings()
			r.now = r.now.Add(time.Millisecond)
			r.brings(whole)
		}
		r.hears(storedList("l1", 20, topicC))
		r.brings("save l1:20 [c]")
		r.saves()
		r.losesTheListAgain()
		r.brings("list start, whole [c], on l1:20")
		again(r, 0)
		r.brings("list start, whole [c], on l1:20")
	})
	t.Run("another stay asks the host once", func(t *testing.T) {
		t.Parallel()
		r := sendsWhole(t, topicC)
		again(r, 7)
		r.brings("asks the host")
		r.f.hostList([]followChange{hostChange(topicA, false, 40)}, true, r.now)
		r.brings("list start, whole [a], since the move 7, on l1:10")
		again(r, 7)
		r.brings("list start, whole [a], since the move 7, on l1:10")
		again(r, 8)
		r.brings("asks the host")
	})
	t.Run("topics that nobody knows are asked for once", func(t *testing.T) {
		t.Parallel()
		r := sendsWhole(t, topicC)
		again(r, 7)
		r.brings("asks the host")
		r.f.hostList(nil, false, r.now)
		r.brings("save gone")
		r.saves()
		r.brings("list start, whole [], since the move 7, on l1:10")
		again(r, 7)
		r.brings("list start, whole [], since the move 7, on l1:10")
		again(r, 8)
		r.brings("asks the host")
	})
	t.Run("a wait of the service stands", func(t *testing.T) {
		t.Parallel()
		r := sendsWhole(t, topicC)
		older := r.f.call.number
		r.now = r.now.Add(5 * time.Second)
		r.brings(whole)
		r.isRefusedOf(older, native.SessionCallRefusalUnavailable, time.Minute)
		again(r, 0)
		r.now = r.now.Add(time.Minute - time.Millisecond)
		r.brings()
		r.now = r.now.Add(time.Millisecond)
		r.brings(whole)
	})
}

func TestFollows_FO22_AWholeListNamesTheLastEntry(t *testing.T) {
	t.Parallel()
	noListAfter := func(write string) native.SessionListResult {
		a := noList()
		a.LastWrite = write
		return a
	}
	whole := func(r *followRun, lastWrite string) uint64 {
		r.Helper()
		due := r.f.next(r.now)
		if due.list == nil || !due.list.Whole || due.list.LastWrite != lastWrite || due.news != nil || due.asksHost {
			r.Fatalf("%+v goes, want the whole list after the entry %q alone", due.list, lastWrite)
		}
		return r.f.call.number
	}
	for _, first := range []string{callID(70), ""} {
		t.Run("after the entry "+first, func(t *testing.T) {
			t.Parallel()
			r := runsWith(t, savedList(10, topicC))
			r.brings("list start, on l1:10")
			r.hears(noListAfter(first))
			r.brings("save marked")
			r.saves()
			older := whole(r, first)
			r.now = r.now.Add(5 * time.Second)
			whole(r, first)
			r.hearsOf(older, noListAfter(callID(71)))
			newer := r.f.call.number
			whole(r, callID(71))
			r.hearsOf(newer, noListAfter(callID(99)))
			r.now = r.now.Add(5 * time.Second)
			whole(r, callID(71))
			r.hears(noListAfter(""))
			r.now = r.now.Add(5 * time.Second)
			whole(r, "")
			r.hears(storedList("l1", 20, topicC))
			r.brings("save l1:20 [c]")
			r.saves()
			r.wishes(topicA, false)
			if due := r.f.next(r.now); due.list == nil || due.list.LastWrite != "" {
				t.Fatalf("%+v goes, want a change without the last entry", due.list)
			}
		})
	}
	t.Run("a restart hears it anew", func(t *testing.T) {
		t.Parallel()
		r := sendsWhole(t, topicC)
		again := savedList(10, topicC)
		again.wasAsked = true
		r = runsWith(t, again)
		r.brings("list start, on l1:10")
		r.hears(noListAfter(callID(72)))
		whole(r, callID(72))
	})
}

func TestFollows_FO5_TheQuestionToTheHostStands(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		asks func(t *testing.T) *followRun
		seq  uint64
	}{
		"a marked start without a saved list": {func(t *testing.T) *followRun {
			r := runsWith(t, followRecord{wasAsked: true})
			r.brings("list start")
			r.hears(changedList("l1", 20))
			return r
		}, 20},
		"a lower list, without the mark": {func(t *testing.T) *followRun {
			r := signedInWith(t, topicC)
			r.wishes(topicB, false)
			r.brings("list add b, on l1:11")
			r.hears(changedList("l1", 9))
			return r
		}, 9},
	} {
		for what, disturbs := range map[string]func(r *followRun){
			"heartbeats": func(r *followRun) {
				for _, seq := range []uint64{0, 20, 9, 21} {
					r.beats("l1", seq, func(h *followBeat) { h.names = true })
				}
			},
			"a new connection": func(r *followRun) {
				r.f.disconnect()
				r.f.connect(false, r.now)
			},
			"new rights": func(r *followRun) {
				r.f.disconnect()
				r.f.renewed("other rights", r.now)
				r.f.connect(true, r.now)
			},
		} {
			t.Run(name+"/"+what, func(t *testing.T) {
				t.Parallel()
				r := run.asks(t)
				r.brings("asks the host")
				for range 2 {
					disturbs(r)
					r.brings()
					r.now = r.now.Add(20 * time.Second)
					r.brings()
				}
				c := hostChange(topicC, false, 40)
				c.wasFollowed = true
				r.f.hostList([]followChange{c}, true, r.now)
				r.brings("save " + listText("l1", run.seq) + ", on c changed_elsewhere")
				disturbs(r)
				r.brings()
				r.saves()
				due := r.f.next(r.now)
				if due.list == nil || due.list.Whole || due.list.Base.ListSeq != run.seq {
					t.Fatalf("after the save goes %+v, want a list on the adopted base", due.list)
				}
				if slices.Contains(due.list.Add, topicC) {
					return
				}
				r.hears(storedList("l1", 22))
				r.f.next(r.now)
				if p := r.f.pending(topicC); p == nil || p.id != "host 40" {
					t.Fatalf("the change that is left is %+v, want the host's own follow of c", p)
				}
			})
		}
	}
}

func TestFollows_FO5_ANewSessionHasNoMark(t *testing.T) {
	t.Parallel()
	r := &followRun{t, newFollows(me, followSearchLimits(), true, followRecord{}, nil), boxStart}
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

func TestFollows_LO10_AnOldLogsCopyKeepsTheFirstList(t *testing.T) {
	t.Parallel()
	r := runsWith(t, followRecord{})
	r.brings("list start")
	r.hears(storedList("l2", 6, topicC))
	r.brings("save l2:6 [c]")
	r.saves()
	r.f.otherLog("l1")
	r.brings("list start")
	r.hears(storedList("l2", 7, topicC))
	if m := r.f.mail(); !m.reads || m.first != (listNumber{"l2", 6}) {
		t.Fatalf("the mailbox gets %+v, want reads and the first list l2:6", m)
	}
}

func TestFollows_LO11_ALowerWholeListKeepsTheFirstList(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.losesTheListAgain()
	r.brings("save marked")
	r.saves()
	r.brings("list start, whole [c], on l1:11")
	r.hears(storedList("l1", 8, topicC))
	if m := r.f.mail(); !m.reads || m.first != (listNumber{"l1", 11}) {
		t.Fatalf("the mailbox gets %+v, want reads and the first list 11", m)
	}
	r.f.disconnect()
	r.f.renewed("other rights", r.now)
	r.f.connect(true, r.now)
	r.f.next(r.now)
	r.hears(storedList("l1", 9, topicC))
	if m := r.f.mail(); !m.reads || m.first != (listNumber{"l1", 9}) {
		t.Fatalf("under other rights the mailbox gets %+v, want reads and the first list 9", m)
	}
}

func TestFollows_FO6_ALaterSaveHoldsUpNoSignIn(t *testing.T) {
	t.Parallel()
	r := runsWith(t, followRecord{wasAsked: true}, markedChange())
	r.brings("list start")
	r.hears(changedList("l1", 12))
	r.hostGivesTheMarkedFollow()
	r.brings("save l1:12 [], on c changed_elsewhere")
	r.saves()
	r.brings("list start, on l1:12")
	r.hears(changedList("l1", 13, topicB))
	r.brings("save l1:13 [b], on b changed_elsewhere", "list start, on l1:13")
}

func TestFollows_FO6_ASlowAnswerAndItsRepeatTellOnce(t *testing.T) {
	t.Parallel()
	r := runsWith(t, followRecord{wasAsked: true}, markedChange())
	r.brings("list start")
	slow, answer := r.f.call.number, changedList("l1", 12)
	r.now = r.now.Add(5 * time.Second)
	r.brings("list start")
	repeat := r.f.call.number
	r.hearsOf(slow, answer)
	r.hostGivesTheMarkedFollow()
	r.brings("save l1:12 [], on c changed_elsewhere")
	r.hearsOf(repeat, answer)
	r.brings()
	r.saves()
	r.brings("list start, on l1:12")
}

func (r *followRun) hostGivesTheMarkedFollow() {
	r.Helper()
	r.brings("asks the host")
	r.f.hostList([]followChange{markedChange()}, true, r.now)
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

func TestFollows_FO5_ASecondLossAnswersNoFollowOfTheFirstWholeList(t *testing.T) {
	t.Parallel()
	r := runsWith(t, followRecord{})
	r.brings("list start")
	r.hears(noList())
	r.brings("save marked")
	r.saves()
	r.brings("asks the host")
	r.f.hostList([]followChange{hostChange(topicA, false, 40)}, true, r.now)
	r.brings("list start, whole [a]")
	r.hears(changedList("l1", 12))
	r.brings("save l1:12 []", "list start, on l1:12")
	r.saves()
	r.hears(noList())
	r.brings("list start, whole [], on l1:12")
	r.hears(storedList("l1", 13))
	r.brings("save l1:13 []", "list add a, on l1:13")
	r.saves()
	r.hears(storedList("l1", 14, topicA))
	r.brings("save l1:14 [a], followed a #40")
}

func TestFollows_FO6_AMarkedStartAsksTheHostAlsoWhileItsListWaits(t *testing.T) {
	t.Parallel()
	for _, fails := range []bool{false, true} {
		t.Run(fmt.Sprintf("the save fails %t", fails), func(t *testing.T) {
			t.Parallel()
			saved := savedList(10, topicC)
			saved.wasAsked = true
			r := runsWith(t, saved)
			r.brings("list start, on l1:10")
			r.hears(changedList("l1", 11, topicC))
			r.brings("save l1:11 [c]", "list start, on l1:11")
			if fails {
				r.f.isPutOff(r.f.news[0].number, r.now)
			} else {
				r.saves()
			}
			r.hears(changedList("l2", 15))
			r.brings("asks the host")
			r.f.hostList([]followChange{hostChange(topicC, false, 40)}, true, r.now)
			if fails {
				r.now = r.now.Add(5 * time.Second)
				r.brings("save l1:11 [c]")
				r.saves()
			}
			r.brings("save l2:15 [], on c changed_elsewhere")
			r.saves()
			r.brings("list start, on l2:15")
		})
	}
}

func TestFollows_FO4_AHeartbeatsRemovalBringsNoTopicBackAfterGone(t *testing.T) {
	t.Parallel()
	for _, stay := range []uint64{0, 7} {
		t.Run(fmt.Sprint("in the stay ", stay), func(t *testing.T) {
			t.Parallel()
			r := followsNone(t, stay, topicC, topicB)
			r.f.next(r.now)
			r.beats("l2", 5, namesGone(topicC))
			r.brings("save l1:11 [], " + cGone)
			r.saves()
			r.hears(changedIn(stay, 6, topicB))
			r.brings("save l2:6 [b], on b changed_elsewhere", "list start, on l2:6")
		})
	}
}

func TestFollows_FO5_WhatAWaitingSaveAnswersIsNoChangeAnyMore(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		ends   bool
		answer native.SessionListResult
		whole  string
		says   func(wish string) string
	}{
		"a follow that is stored": {false, storedList("l1", 12, topicC, topicA), "[c a]", func(wish string) string { return "save l1:12 [c a], " + wish }},
		"a follow that is refused": {false, func() native.SessionListResult {
			a := storedList("l1", 12, topicC)
			a.Refused = []native.SessionTopicRefusal{{Topic: topicA, Reason: "list_full"}}
			return a
		}(), "[c]", func(wish string) string {
			return "save l1:12 [c], " + strings.Replace(wish, "followed", "list_full", 1)
		}},
		"an end that is stored": {true, storedList("l1", 12, topicC), "[c]", func(wish string) string { return "save l1:12 [c], " + wish }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.f.listWasAsked = true
			wish := r.wishes(topicA, run.ends)
			given := *r.f.pending(topicA)
			r.f.next(r.now)
			r.hears(run.answer)
			r.brings(run.says(wish))
			r.beats("l1", 0)
			r.brings("list on l1:12")
			r.hears(noListIn(7))
			r.brings("asks the host")
			r.f.hostList([]followChange{hostChange(topicC, false, 40), given}, true, r.now)
			r.brings("list start, whole " + run.whole + ", since the move 7, on l1:12")
			if c := r.f.pending(topicA); c != nil {
				t.Errorf("%+v waits, and a save that is out answers it", *c)
			}
		})
	}
}

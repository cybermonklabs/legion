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
	if due := r.f.next(r.now, false); due.list == nil || due.list.Start {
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
	r := signedInWith(t, topicB, topicC)
	r.beats("l1", 12)
	r.brings("list on l1:11")
	r.hears(changedList("l1", 12, topicB))
	r.brings("save l1:12 [b], off c changed_elsewhere")
	r.wishes(topicA, false)
	r.brings("list add a, on l1:12")
	r.hears(changedList("l1", 9, topicB))
	r.brings("asks the host")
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
		due := r.f.next(r.now, false)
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
			if due := r.f.next(r.now, false); due.list == nil || due.list.LastWrite != "" {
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
				r.f.connect(false, false, r.now)
			},
			"new rights": func(r *followRun) {
				r.f.disconnect()
				r.f.renewed("other rights", r.now)
				r.f.connect(true, false, r.now)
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
				due := r.f.next(r.now, false)
				if due.list == nil || due.list.Whole || due.list.Base.ListSeq != run.seq {
					t.Fatalf("after the save goes %+v, want a list on the adopted base", due.list)
				}
				if slices.Contains(due.list.Add, topicC) {
					return
				}
				r.hears(storedList("l1", 22))
				r.f.next(r.now, false)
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
	r.f.connect(true, false, r.now)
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
	r.f.connect(true, false, r.now)
	r.f.next(r.now, false)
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
	r.isOvertaken(changedList("l1", 13, topicB), 5*time.Second)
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
			r.now = r.now.Add(5 * time.Second)
			if fails {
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
			r.f.next(r.now, false)
			r.beats("l2", 5, namesGone(topicC))
			r.brings("save l1:11 [], " + cGone)
			r.saves()
			r.hears(changedIn(stay, 6, topicB))
			r.brings("save l2:6 [b], on b changed_elsewhere", "list start, on l2:6")
		})
	}
}

func TestFollows_LO11_TheHostIsAskedOnceNoSaveStrikesItsChanges(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		ends, isWhole bool
		refused       string
		had, has      []string
		given         []followChange
		goes          [][]string
	}{
		"a follow, and a lower list": {false, false, "", []string{topicC}, []string{topicC, topicA}, []followChange{hostChange(topicC, false, 40), hostChange(topicA, false, 41)}, [][]string{{"save l1:9 [c], on a changed_elsewhere"}, {"list add c a, on l1:9"}}},
		"an end, and a lower list":   {true, false, "", []string{topicC, topicA}, []string{topicC}, []followChange{hostChange(topicC, false, 40)}, [][]string{{"save l1:9 [c a], on a changed_elsewhere", "list add c, on l1:9"}}},
		"a follow, and no list":      {false, true, "", []string{topicC}, []string{topicC, topicA}, []followChange{hostChange(topicC, false, 40), hostChange(topicA, false, 41)}, [][]string{{"save l1:13 [c], on a changed_elsewhere"}, {"list start, on l1:13"}}},
		"a refusal, and no list":     {false, true, "list_full", []string{topicC}, []string{topicC}, []followChange{hostChange(topicC, false, 40)}, [][]string{{"save l1:13 [c]", "list start, on l1:13"}}},
		"an end, and no list":        {true, true, "", []string{topicC, topicA}, []string{topicC}, []followChange{hostChange(topicC, false, 40)}, [][]string{{"save l1:13 [c a]", "list start, on l1:13"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, run.had...)
			r.f.listWasAsked = run.isWhole
			slow := "save l1:12 [" + shortTopics(run.has...) + "], " + r.wishes(topicA, run.ends)
			r.f.next(r.now, false)
			stored := storedList("l1", 12, run.has...)
			if run.refused != "" {
				stored.Refused = []native.SessionTopicRefusal{{Topic: topicA, Reason: run.refused}}
				slow = strings.Replace(slow, "followed", run.refused, 1)
			}
			r.hears(stored)
			r.brings(slow)
			lower := changedList("l1", 9, run.had...)
			if run.isWhole {
				r.beats("l1", 0)
				lower = noListIn(7)
			} else {
				r.beats("l1", 9)
			}
			r.brings("list on l1:12")
			r.hears(lower)
			r.brings()
			for range 3 {
				r.f.isPutOff(r.f.news[0].number, r.now)
				r.brings()
				r.now = r.now.Add(putOffPause)
				r.brings(slow)
			}
			r.saves()
			r.brings("asks the host")
			for i := range run.given {
				run.given[i].wasFollowed = true
			}
			r.f.hostList(run.given, true, r.now)
			if run.isWhole {
				r.brings("list start, whole [" + shortTopics(run.has...) + "], since the move 7, on l1:12")
				other := changedIn(7, 13, run.had...)
				other.List.LogID = "l1"
				r.hears(other)
			}
			for i, step := range run.goes {
				if i > 0 {
					r.saves()
				}
				r.brings(step...)
			}
			if c := r.f.pending(topicA); (c != nil) != (len(run.given) == 2) {
				t.Errorf("the change %+v waits, want it to wait only if the host has given it", c)
			}
		})
	}
	t.Run("a save that strikes a change stands behind another one", func(t *testing.T) {
		t.Parallel()
		r := behindASlowSave(t, topicC)
		wish := r.wishes(topicB, false)
		r.f.next(r.now, false)
		r.hears(storedList("l1", 12, topicC, topicB))
		r.beats("l1", 9)
		r.f.next(r.now, false)
		r.hears(changedList("l1", 9, topicC))
		r.brings()
		r.saves()
		r.brings("save l1:12 [c b], " + wish)
		r.saves()
		r.brings("asks the host")
	})
	for name, slow := range map[string]func(t *testing.T) *followRun{
		"a save that strikes nothing": func(t *testing.T) *followRun { return behindASlowSave(t, topicC) },
		"a refusal of a topic that is no change": func(t *testing.T) *followRun {
			r := sendsWhole(t, topicC, topicA)
			a := storedList("l1", 11, topicC)
			a.Refused = []native.SessionTopicRefusal{{Topic: topicA, Reason: "list_full"}}
			r.hears(a)
			r.brings("save l1:11 [c], list_full a #0")
			return r
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := slow(t)
			r.beats("l1", 9)
			r.brings("list on l1:11")
			r.hears(changedList("l1", 9, topicC))
			r.brings("asks the host")
		})
	}
}

func TestFollows_LO11_AFollowAndAnEndOutliveAStopAfterEachStep(t *testing.T) {
	t.Parallel()
	signedIn := []string{"the list is answered", "the list is answered"}
	marked := slices.Concat(signedIn, []string{"the service has no list any more", "a heartbeat goes out", "the heartbeat is answered", "the list is answered", "the host saves", "the list is answered", "the host saves"})
	isLower := []string{"a heartbeat goes out", "the heartbeat is answered", "the list is answered", "the host gives its list", "the host saves", "the host gives its list", "the host saves"}
	isWhole := func(others ...string) []string {
		return slices.Concat([]string{"the list is lost in a move", "a heartbeat goes out", "the heartbeat is answered", "the list is answered", "the host gives its list", "the host saves", "the host gives its list", "another program begins a list"}, others,
			[]string{"the list is answered", "the host saves", "the list is answered", "the host saves"})
	}
	for name, run := range map[string]struct {
		topic  string
		ends   bool
		events []string
	}{
		"a follow, and a lower list": {topicA, false, slices.Concat(signedIn, []string{"the agent follows A", "the list is answered", "the log loses a million lists", "another program stores its list", "another program ends A"}, isLower, []string{"the list is answered", "the host saves"})},
		"an end, and a lower list":   {topicC, true, slices.Concat(signedIn, []string{"the agent ends C", "the list is answered", "the log loses a million lists", "another program stores its list", "another program follows C"}, isLower)},
		"a follow, and no list":      {topicA, false, slices.Concat(marked, []string{"the agent follows A", "the list is answered"}, isWhole())},
		"an end, and no list":        {topicC, true, slices.Concat(marked, []string{"the agent ends C", "the list is answered"}, isWhole("another program follows C"))},
	} {
		wish := slices.IndexFunc(run.events, func(e string) bool { return strings.HasPrefix(e, "the agent") })
		for stop := wish + 1; stop <= len(run.events); stop++ {
			for _, isStopped := range []bool{false, true} {
				w := newFollowWorld()
				for _, e := range run.events[:stop] {
					if !w.happens(e) && e != "the host gives its list" && e != "the host saves" {
						t.Fatalf("%s: %q cannot happen after %q", name, e, w.calls)
					}
				}
				if isStopped {
					w.happens("the program starts again")
				}
				w.settles()
				isHeard := slices.Contains(w.heard, "taken on "+shortTopics(run.topic)+": "+changedElsewhere)
				isMoved := w.cameBy != 0
				host, service := slices.Contains(w.disk.saved.topics, run.topic), slices.Contains(w.topics, run.topic)
				if w.wrong != "" || host != service || !run.ends && !host || run.ends && host && !isHeard && !isMoved {
					t.Errorf("%s, after %q, stopped %t: %q; the host has %v, the service %v; the host heard %q", name, run.events[stop-1], isStopped, w.wrong, w.disk.saved.topics, w.topics, w.heard)
				}
			}
		}
	}
}

func TestFollows_LO11_TheHostIsAskedOnceNoRemovalEndsItsFollow(t *testing.T) {
	t.Parallel()
	for _, isWished := range []bool{false, true} {
		t.Run(fmt.Sprintf("the agent follows it once more %t", isWished), func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.beats("l1", 11, namesGone(topicC))
			r.brings("save l1:11 [], " + cGone)
			r.beats("l1", 5000000)
			r.brings("list on l1:11")
			r.hears(changedList("l1", 5000000, topicC))
			if isWished {
				r.follows(topicC, true)
			}
			r.brings()
			r.beats("l1", 9)
			r.brings("list on l1:5000000")
			r.hears(changedList("l1", 9))
			r.brings()
			r.saves()
			r.brings("save l1:5000000 [c], on c changed_elsewhere")
			r.saves()
			r.brings("asks the host")
			given := hostChange(topicC, false, 40)
			given.wasFollowed = true
			r.f.hostList([]followChange{given}, true, r.now)
			r.brings("save l1:9 [], on c changed_elsewhere")
			r.saves()
			r.brings("list add c, on l1:9")
		})
	}
}

func TestFollows_LO11_TheHostIsAskedOnceNoSaveBringsItATopic(t *testing.T) {
	t.Parallel()
	for _, isWhole := range []bool{false, true} {
		t.Run(fmt.Sprintf("no list %t", isWhole), func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.f.listWasAsked = isWhole
			r.beats("l1", 12)
			r.brings("list on l1:11")
			r.hears(changedList("l1", 12, topicC, topicB))
			r.brings("save l1:12 [c b], on b changed_elsewhere")
			lower := changedList("l1", 9, topicC)
			if isWhole {
				r.beats("l1", 0)
				lower = noListIn(7)
			} else {
				r.beats("l1", 9)
			}
			r.brings("list on l1:12")
			r.hears(lower)
			r.brings()
			r.saves()
			r.brings("asks the host")
		})
	}
}

package nativeclient

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const cGone = "off c private_project"

func namesGone(topics ...string) func(*followBeat) {
	return func(h *followBeat) { h.takenOff = map[string][]string{closedWord: topics} }
}

func withoutTopic(a native.SessionListResult, topics ...string) native.SessionListResult {
	a.List.TakenOff = map[string][]string{closedWord: topics}
	return a
}

func (r *followRun) follows(topic string, wasFollowed bool) (number uint64) {
	return r.f.wishes(topic, false, wasFollowed, r.now)
}

func (r *followRun) hasNoFollowOf(topic string) {
	r.Helper()
	if c := r.f.pending(topic); c != nil {
		r.Fatalf("the change %+v still waits", *c)
	}
}

func TestFollows_FO12_AHeartbeatOfAnotherLogBringsTheReasonToo(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]native.SessionListResult{"changed": changedList("l2", 6, topicC), "stored": storedList("l2", 6, topicC)} {
		t.Run("another program has confirmed the removal, and the sign-in is "+name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC, topicB)
			r.beats("l2", 5, namesGone(topicB))
			r.brings("save l1:11 [c], off b "+closedWord, "list start")
			r.saves()
			r.hears(answer)
			due := r.f.next(r.now, false)
			if text := saveText(due.news); text != "save l2:6 [c]" {
				t.Fatalf("%q comes, want the list alone: the host has heard why b is gone", text)
			}
		})
	}
}

func TestFollows_FO12_AHeartbeatBeforeTheFirstListBringsTheReasonToo(t *testing.T) {
	t.Parallel()
	r := runsWith(t, savedList(10, topicC, topicB))
	r.f.next(r.now, false)
	r.beats("l1", 11, namesGone(topicB))
	r.brings("save l1:10 [c], off b " + closedWord)
	r.saves()
	r.hears(changedList("l1", 12, topicC))
	due := r.f.next(r.now, false)
	if text := saveText(due.news); text != "save l1:12 [c]" {
		t.Fatalf("%q comes, want the list alone: the host has heard why b is gone", text)
	}
}

func TestFollows_FO12_AHeartbeatBringsNoSaveWhereNoListHasAPlace(t *testing.T) {
	t.Parallel()
	for name, saved := range map[string]followRecord{"no list is saved": {}, "the saved list has no place": {followed: followed{topics: []string{topicC, topicB}}}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := runsWith(t, saved)
			r.f.next(r.now, false)
			r.beats("l1", 11, namesGone(topicB))
			r.brings()
		})
	}
}

func TestFollows_FO12_ARemovalEndsEachMarkedFollow(t *testing.T) {
	t.Parallel()
	for name, tells := range map[string]func(r *followRun){
		"a heartbeat": func(r *followRun) {
			r.beats("l1", 11, namesGone(topicC))
		},
		"an answer to the program's own change": func(r *followRun) {
			r.hears(withoutTopic(changedList("l1", 12), topicC))
		},
		"a stored list": func(r *followRun) {
			r.hears(withoutTopic(storedList("l1", 12, topicA), topicC))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.follows(topicA, false)
			r.brings("list add a, on l1:11")
			marked := r.follows(topicC, true)
			tells(r)
			n := r.f.next(r.now, false).news
			if n == nil || n.takenOff[topicC] != closedWord || n.takenOn[topicC] != "" || !slices.ContainsFunc(n.answered, func(a followAnswer) bool {
				return a.topic == topicC && !a.ends && a.refused == nil && a.number == marked
			}) {
				t.Fatalf("the host is to save %+v, want the removal of c, which ends the change %d", n, marked)
			}
			again := r.follows(topicC, true)
			r.saves()
			r.hasNoFollowOf(topicC)
			for range 4 {
				if r.f.call.number == 0 {
					if due := r.f.next(r.now, false); due.list != nil && slices.Contains(due.list.Add, topicC) {
						t.Fatalf("the change %d or %d goes out after the removal: %+v", marked, again, due.list)
					}
				}
				r.now = r.now.Add(30 * time.Second)
			}
		})
	}
}

func TestFollows_FO12_ARemovalLeavesANewWishAndAnEnd(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		wishes     func(r *followRun)
		held, goes string
	}{
		"a new follow":                    {func(r *followRun) { r.follows(topicC, false) }, "list add b, on l1:12", "list add c b, on l1:12"},
		"an end":                          {func(r *followRun) { r.wishes(topicC, true) }, "list add b, remove c, on l1:12", "list add b, remove c, on l1:12"},
		"an end after a marked follow":    {func(r *followRun) { r.follows(topicC, true); r.wishes(topicC, true) }, "list add b, remove c, on l1:12", "list add b, remove c, on l1:12"},
		"a marked follow after an end":    {func(r *followRun) { r.wishes(topicC, true); r.follows(topicC, true) }, "list add b, on l1:12", "list add b, remove c, on l1:12"},
		"a new follow after a marked one": {func(r *followRun) { r.follows(topicC, true); r.follows(topicC, false) }, "list add b, on l1:12", "list add c b, on l1:12"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.follows(topicA, false)
			r.brings("list add a, on l1:11")
			run.wishes(r)
			r.beats("l1", 11, namesGone(topicC))
			if n := r.f.next(r.now, false).news; n == nil || n.takenOff[topicC] != closedWord {
				t.Fatalf("the host is to save %+v, want the removal of c", n)
			}
			r.hears(withoutTopic(storedList("l1", 12, topicA), topicC))
			r.follows(topicB, false)
			r.brings(run.held)
			r.isRefused(native.SessionCallRefusalUnavailable, 1000)
			r.now = r.now.Add(2 * time.Second)
			r.saves()
			var w followWorld
			due := r.f.next(r.now, false)
			if due.list == nil {
				t.Fatal("no list goes after the save")
			}
			w.notes(*due.list)
			if got := "list " + w.calls[0]; got != run.goes {
				t.Fatalf("after the save goes %q, want %q", got, run.goes)
			}
		})
	}
}

func TestFollows_FO12_AnOpenCallDecidesOnTheTopicThatItAdds(t *testing.T) {
	t.Parallel()
	for _, isMarked := range []bool{false, true} {
		for name, run := range map[string]func(r *followRun, number uint64){
			"changed, with the removal": func(r *followRun, number uint64) {
				r.hears(withoutTopic(changedList("l1", 12), topicC))
				if isMarked {
					r.brings("save l1:12 [], " + cGone + ", removed c #" + fmt.Sprint(number))
					r.saves()
					r.brings("list saved c, on l1:12")
					return
				}
				r.brings("save l1:12 [], " + cGone)
				r.saves()
				r.brings("list add c, on l1:12")
			},
			"stored, and then removed": func(r *followRun, number uint64) {
				r.hears(storedList("l1", 12, topicC))
				r.brings(fmt.Sprintf("save l1:12 [c], followed c #%d", number))
				r.saves()
				r.beats("l1", 13, namesGone(topicC))
				r.brings("save l1:12 [], "+cGone, "list on l1:12")
			},
			"stored, and it has to wait": func(r *followRun, number uint64) {
				a := storedList("l1", 12)
				a.Later = &native.SessionTopicsLater{Topics: []string{topicC}, RetryAfterMs: 30000}
				r.hears(a)
				r.brings("save l1:12 []")
				r.saves()
				r.brings()
				r.now = r.now.Add(time.Minute)
				r.brings("list add c, on l1:12")
			},
			"none, and the connection breaks": func(r *followRun, number uint64) {
				r.f.disconnect()
				r.f.connect(false, r.now)
				r.beats("l1", 11, namesGone(topicC))
				if isMarked {
					r.brings("save l1:11 [], " + cGone + ", removed c #" + fmt.Sprint(number))
					r.saves()
					r.brings("list saved c, on l1:11")
					return
				}
				r.brings("save l1:11 [], " + cGone)
				r.saves()
				r.brings("list add c, on l1:11")
			},
		} {
			t.Run(fmt.Sprintf("%s, marked %t", name, isMarked), func(t *testing.T) {
				t.Parallel()
				r := signedInWith(t, topicC)
				number := r.follows(topicC, isMarked)
				r.brings("list add c, on l1:11")
				r.beats("l1", 11, namesGone(topicC))
				r.brings()
				run(r, number)
			})
		}
	}
}

func TestFollows_FO12_ARemovalIsToldOnce(t *testing.T) {
	t.Parallel()
	told := func(t *testing.T) *followRun {
		r := signedInWith(t, topicC)
		r.beats("l1", 12, namesGone(topicC))
		r.brings("save l1:11 [], "+cGone, "list on l1:11")
		return r
	}
	t.Run("an older list comes after it", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		a := r.follows(topicA, false)
		r.brings("list add a, on l1:11")
		r.beats("l1", 13, namesGone(topicC))
		r.brings("save l1:11 [], " + cGone)
		r.saves()
		r.hears(storedList("l1", 12, topicC, topicA))
		r.brings(fmt.Sprintf("save l1:12 [a], followed a #%d", a), "list saved c, on l1:12")
		r.saves()
		r.hears(withoutTopic(changedList("l1", 13, topicA), topicC))
		r.brings("save l1:13 [a]", "list saved c, on l1:13")
	})
	t.Run("an older list comes while it is written", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		a := r.follows(topicA, false)
		r.brings("list add a, on l1:11")
		r.beats("l1", 13, namesGone(topicC))
		r.brings("save l1:11 [], " + cGone)
		r.hears(storedList("l1", 12, topicC, topicA))
		r.brings("list on l1:12")
		r.saves()
		r.brings(fmt.Sprintf("save l1:12 [a], followed a #%d", a))
		r.saves()
		r.brings()
		r.hears(withoutTopic(changedList("l1", 13, topicA), topicC))
		r.brings("save l1:13 [a]", "list saved c, on l1:13")
	})
	t.Run("an older list comes before the host has it", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		a := r.follows(topicA, false)
		r.brings("list add a, on l1:11")
		r.beats("l1", 13, namesGone(topicC))
		r.hears(storedList("l1", 12, topicC, topicA))
		r.brings(fmt.Sprintf("save l1:12 [a], %s, followed a #%d", cGone, a), "list on l1:12")
	})
	t.Run("another program follows it again while it is written", func(t *testing.T) {
		t.Parallel()
		r := told(t)
		r.hears(changedList("l1", 13, topicC))
		r.saves()
		r.brings("save l1:13 [c], on c changed_elsewhere")
	})
	t.Run("another program follows it again while an answer's word is written", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.follows(topicA, false)
		r.brings("list add a, on l1:11")
		r.hears(withoutTopic(changedList("l1", 12), topicC))
		r.brings("save l1:12 [], "+cGone, "list add a, on l1:12")
		r.isOvertaken(changedList("l1", 13, topicC), 5*time.Second)
		r.saves()
		r.brings("save l1:13 [c], on c changed_elsewhere", "list add a, on l1:13")
	})
	t.Run("another program follows it again before the host has it", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		a := r.follows(topicA, false)
		r.brings("list add a, on l1:11")
		r.hears(storedList("l1", 12, topicC, topicA))
		r.brings(fmt.Sprintf("save l1:12 [c a], followed a #%d", a))
		r.beats("l1", 13, namesGone(topicC))
		r.brings("list on l1:12")
		r.hears(changedList("l1", 14, topicC, topicA))
		r.saves()
		r.brings("save l1:12 [a], " + cGone)
		r.saves()
		r.brings("save l1:14 [c a], on c changed_elsewhere")
	})
	t.Run("the topic is followed anew and removed again", func(t *testing.T) {
		t.Parallel()
		r := told(t)
		r.hears(withoutTopic(changedList("l1", 12), topicC))
		r.saves()
		r.brings("save l1:12 []", "list saved c, on l1:12")
		r.saves()
		r.hears(storedList("l1", 13))
		r.brings("save l1:13 []")
		r.saves()
		c := r.follows(topicC, false)
		r.brings("list add c, on l1:13")
		r.hears(storedList("l1", 14, topicC))
		r.brings(fmt.Sprintf("save l1:14 [c], followed c #%d", c))
		r.saves()
		r.beats("l1", 15, namesGone(topicC))
		r.brings("save l1:14 [], "+cGone, "list on l1:14")
	})
	t.Run("a heartbeat no longer names it, and then one does", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.beats("l1", 11, namesGone(topicC))
		r.brings("save l1:11 [], " + cGone)
		early := followBeat{list: listNumber{"l1", 11}, write: callID(11), answers: r.f.answers, saves: r.f.saves, sent: r.now}
		r.saves()
		r.f.beats(early, r.now)
		r.beats("l1", 11, namesGone(topicC))
		r.brings("list saved c, on l1:11")
		r.isRefused(native.SessionCallRefusalUnavailable, 1000)
		r.beats("l1", 11)
		r.beats("l1", 11, namesGone(topicC))
		r.brings("save l1:11 [], " + cGone)
	})
	t.Run("a heartbeat is older than the newest answer", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		c := r.follows(topicC, false)
		r.brings("list add c, on l1:11")
		old := followBeat{list: listNumber{"l1", 11}, write: callID(11), answers: r.f.answers, saves: r.f.saves, sent: r.now, takenOff: map[string][]string{closedWord: {topicC}}}
		r.hears(storedList("l1", 12, topicC))
		r.f.beats(old, r.now)
		r.brings(fmt.Sprintf("save l1:12 [c], followed c #%d", c))
		r.saves()
		r.brings()
	})
}

func TestFollows_FO12_TheSavedListLosesTheTopicForARestart(t *testing.T) {
	t.Parallel()
	for _, older := range []string{"never comes", "comes after the save", "comes while the save waits"} {
		t.Run("an older list "+older, func(t *testing.T) {
			t.Parallel()
			r := runsWith(t, savedList(10, topicC, topicB))
			r.brings("list start, on l1:10")
			first := storedList("l1", 11, topicC, topicB)
			first.List.LeavesOut = []native.SessionTopicGap{{Topic: topicC, What: []string{"ci"}}, {Topic: topicB, What: []string{"ci"}}}
			r.hears(first)
			r.f.next(r.now, false)
			r.saves()
			if older != "never comes" {
				r.follows(topicA, false)
				r.brings("list add a, on l1:11")
			}
			r.beats("l1", 13, namesGone(topicC))
			n := r.f.next(r.now, false).news
			a := storedList("l1", 12, topicC, topicB, topicA)
			a.List.LeavesOut = first.List.LeavesOut
			if older == "comes while the save waits" {
				r.hears(a)
			}
			r.saves()
			if older == "comes after the save" {
				r.hears(a)
			}
			if older != "never comes" {
				n = r.f.next(r.now, false).news
				r.saves()
			}
			if slices.Contains(n.list.topics, topicC) || !slices.Contains(n.list.topics, topicB) || n.list.leaves[topicC] != nil || n.list.leaves[topicB] == nil {
				t.Fatalf("the saved list is %+v, want it without c alone", *n.list)
			}
			again := runsWith(t, followRecord{followed: *n.list})
			again.f.next(again.now, false)
			again.hears(changedList("l1", 14, topicC, topicB, topicA))
			if n := again.f.next(again.now, false).news; n == nil || n.takenOn[topicC] != changedElsewhere || n.takenOn[topicB] != "" || len(n.takenOff) != 0 {
				t.Fatalf("after the start the host is to save %+v, want that another program follows c", n)
			}
		})
	}
}

func TestFollows_FO12_AnotherProgramEndsTheTopicWhileTheNoticeIsSaved(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.follows(topicA, false)
	r.brings("list add a, on l1:11")
	r.beats("l1", 11, namesGone(topicC))
	r.brings("save l1:11 [], " + cGone)
	r.hears(changedList("l1", 13))
	r.brings("list add a, on l1:13")
	r.saves()
	r.brings("save l1:13 []")
}

func TestFollows_FO12_AWholeListAfterTheNoticeLacksTheTopic(t *testing.T) {
	t.Parallel()
	for _, wishes := range []bool{false, true} {
		t.Run(fmt.Sprintf("the agent follows it again %t", wishes), func(t *testing.T) {
			t.Parallel()
			r := sendsWhole(t, topicC, topicB)
			r.hears(noList())
			r.brings("list start, whole [c b], on l1:10")
			r.hears(noList())
			if wishes {
				r.follows(topicC, false)
			}
			r.beats("l1", 10, namesGone(topicC))
			r.brings("save l1:10 [b], " + cGone)
			r.saves()
			r.now = r.now.Add(5 * time.Second)
			r.brings("list start, whole [b], on l1:10")
			r.hears(storedList("l1", 14, topicB))
			due := r.f.next(r.now, false)
			if due.list != nil && slices.Contains(due.list.Add, topicC) != wishes || due.list == nil && wishes {
				t.Fatalf("after the whole list goes %+v, want the follow of c %t", due.list, wishes)
			}
		})
	}
}

func TestFollows_FO12_AWholeListOfTheHostKeepsItsNewFollow(t *testing.T) {
	t.Parallel()
	for _, isMarked := range []bool{false, true} {
		t.Run(fmt.Sprintf("marked %t", isMarked), func(t *testing.T) {
			t.Parallel()
			r := sendsWhole(t, topicC)
			a := noList()
			a.CameBy = 7
			r.hears(a)
			r.brings("asks the host")
			c := hostChange(topicC, false, 40)
			c.wasFollowed = isMarked
			r.f.hostList([]followChange{hostChange(topicB, false, 41), c}, true, r.now)
			r.brings("list start, whole [b c], since the move 7, on l1:10")
			for range 2 {
				r.hears(a)
				r.f.next(r.now, false)
			}
			r.isRefused(native.SessionCallRefusalUnavailable, 30000)
			r.f.tries = nil
			r.beats("l1", 10, namesGone(topicC))
			n := r.f.next(r.now, false).news
			if n == nil || n.takenOff[topicC] != closedWord {
				t.Fatalf("the host is to save %+v, want the removal of c", n)
			}
			r.saves()
			r.now = r.now.Add(time.Minute)
			r.brings(map[bool]string{false: "list start, whole [b c], since the move 7, on l1:10", true: "list start, whole [b], since the move 7, on l1:10"}[isMarked])
		})
	}
}

func TestFollows_FO12_AStoredFollowEndsItsRemoval(t *testing.T) {
	t.Parallel()
	for _, answer := range []struct {
		log string
		seq uint64
	}{{"l2", 5}, {"l1", 8}} {
		t.Run(fmt.Sprintf("stored as %s:%d", answer.log, answer.seq), func(t *testing.T) {
			t.Parallel()
			r := runsWith(t, savedList(10, topicC, topicB))
			r.brings("list start, on l1:10")
			lost := noList()
			lost.CameBy = 7
			r.hears(lost)
			r.brings("save marked")
			r.saves()
			r.brings("asks the host")
			r.beats("l1", 10, namesGone(topicC, topicB))
			r.brings("save l1:10 [], off b private_project, " + cGone)
			r.f.hostList([]followChange{hostChange(topicC, false, 40)}, true, r.now)
			r.brings("list start, whole [c], since the move 7, on l1:10")
			r.saves()
			r.hears(withoutTopic(storedList(answer.log, answer.seq, topicC), topicB))
			at := fmt.Sprintf("%s:%d", answer.log, answer.seq)
			r.brings("save "+listText(answer.log, answer.seq, topicC)+", followed c #40", "list saved b, on "+at)
			r.saves()
			r.hears(storedList(answer.log, answer.seq+1, topicC))
			r.f.next(r.now, false)
			r.saves()
			r.beats(answer.log, 0)
			if due := r.f.next(r.now, false); due.list == nil || due.list.Start {
				t.Fatalf("for a heartbeat without a list %+v goes, want the query", due.list)
			}
			r.hears(noList())
			r.brings(fmt.Sprintf("list start, whole [c], on %s:%d", answer.log, answer.seq+1))
		})
	}
}

func TestFollows_FO12_AListOfAnotherLogIsNoNewerOne(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.follows(topicA, false)
	r.brings("list add a, on l1:11")
	r.beats("l1", 11, namesGone(topicC))
	r.brings("save l1:11 [], " + cGone)
	r.saves()
	r.hears(changedList("l2", 5, topicC))
	r.brings("save l2:5 []", "list start, on l2:5")
	r.saves()
	r.hears(storedList("l2", 6, topicC))
	r.brings("save l2:6 [c], on c changed_elsewhere", "list add a, on l2:6")
}

func TestFollows_FO17_AFollowThatANoticeEndsIsNone(t *testing.T) {
	t.Parallel()
	for _, isMarked := range []bool{false, true} {
		t.Run(fmt.Sprintf("marked %t", isMarked), func(t *testing.T) {
			t.Parallel()
			r := runsWith(t, savedList(10, topicC, topicB))
			r.brings("list start, on l1:10")
			r.hears(noListIn(7))
			r.brings("save marked")
			r.saves()
			r.brings("asks the host")
			r.beats("l1", 10, namesGone(topicC))
			r.brings("save l1:10 [b], " + cGone)
			c := hostChange(topicC, false, 40)
			c.wasFollowed = isMarked
			r.f.hostList([]followChange{c, hostChange(topicB, false, 41)}, true, r.now)
			r.brings("list start, whole [c b], since the move 7, on l1:10")
			a := storedList("l1", 12, topicB)
			a.Later = &native.SessionTopicsLater{Topics: []string{topicC}, RetryAfterMs: 30000}
			r.hears(a)
			r.brings()
			r.saves()
			r.brings("save l1:12 [b], followed b #41")
			r.saves()
			r.now = r.now.Add(30 * time.Second)
			if isMarked {
				r.brings()
				return
			}
			r.brings("list add c, on l1:12")
			r.hears(storedList("l1", 13, topicB, topicC))
			if n := r.f.next(r.now, false).news; n == nil || len(n.answered) != 1 || n.answered[0].topic != topicC || n.answered[0].number != 40 {
				t.Fatalf("the answer to the follow of c is saved as %+v, want the host's", n)
			}
			r.saves()
			if r.f.pending(topicC) != nil {
				t.Fatalf("after its answer %+v still waits", *r.f.pending(topicC))
			}
		})
	}
}

func TestFollows_FO12_AWishThatAWaitingSaveEndsExplainsNothing(t *testing.T) {
	t.Parallel()
	t.Run("the notice ends a marked follow, and another program follows the topic again", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.follows(topicA, false)
		r.brings("list add a, on l1:11")
		r.beats("l1", 11, namesGone(topicC))
		r.brings("save l1:11 [], " + cGone)
		r.follows(topicC, true)
		r.hears(changedList("l1", 13, topicC))
		r.brings("list add a, on l1:13")
		r.saves()
		r.brings("save l1:13 [c], on c changed_elsewhere")
	})
	t.Run("the follow is answered, and another program ends the topic", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicB)
		followed := r.wishes(topicC, false)
		r.brings("list add c, on l1:11")
		r.hears(storedList("l1", 12, topicB, topicC))
		r.brings("save l1:12 [b c], " + followed)
		r.follows(topicA, false)
		r.brings("list add a, on l1:12")
		r.hears(changedList("l1", 13, topicB))
		r.brings("list add a, on l1:13")
		r.saves()
		r.brings("save l1:13 [b], off c changed_elsewhere")
	})
	t.Run("the end is answered, and another program follows the topic", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicB, topicC)
		ended := r.wishes(topicC, true)
		r.brings("list remove c, on l1:11")
		r.hears(storedList("l1", 12, topicB))
		r.brings("save l1:12 [b], " + ended)
		r.follows(topicA, false)
		r.brings("list add a, on l1:12")
		r.hears(changedList("l1", 13, topicB, topicC))
		r.brings("list add a, on l1:13")
		r.saves()
		r.brings("save l1:13 [b c], on c changed_elsewhere")
	})
}

func TestFollows_FO14_AnOlderWishThatStillWaitsExplainsToo(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		had, has []string
		ends     bool
		goes     string
	}{
		"a follow, then an end": {nil, []string{topicC}, false, "list remove c, on l1:13"},
		"an end, then a follow": {[]string{topicC}, nil, true, "list add c, on l1:13"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, run.had...)
			r.wishes(topicC, run.ends)
			r.f.next(r.now, false)
			r.f.disconnect()
			r.wishes(topicC, !run.ends)
			r.f.connect(false, r.now)
			r.f.next(r.now, false)
			r.hears(changedList("l1", 13, run.has...))
			r.brings("save "+listText("l1", 13, run.has...), run.goes)
		})
	}
}

func TestFollows_FO12_ARemovalIsNoRestoredFollow(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		beats bool
		list  native.SessionListResult
	}{
		"the answer names it":     {false, withoutTopic(changedList("l1", 9), topicC)},
		"a heartbeat has told it": {true, changedList("l1", 9)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC, topicB)
			r.follows(topicA, false)
			r.brings("list add a, on l1:11")
			r.hears(run.list)
			r.brings("asks the host")
			if run.beats {
				r.beats("l1", 9, namesGone(topicC))
				if n := r.f.next(r.now, false).news; n == nil || n.takenOff[topicC] != closedWord || len(n.answered) != 0 {
					t.Fatalf("the host is to save %+v, want the removal of c alone", n)
				}
			}
			r.f.hostList([]followChange{hostChangeMarked(topicC, 40), hostChangeMarked(topicB, 41)}, true, r.now)
			if run.beats {
				r.saves()
				r.hasNoFollowOf(topicC)
			}
			n := r.f.next(r.now, false).news
			if n == nil || n.takenOn[topicC] != "" || n.takenOn[topicB] != changedElsewhere || n.takenOff[topicB] != "" || !run.beats && n.takenOff[topicC] != closedWord || run.beats && n.takenOff[topicC] != "" {
				t.Fatalf("the host is to save %+v, want b as restored, and c as removed once", n)
			}
			r.saves()
			due := r.f.next(r.now, false)
			if due.list == nil || slices.Contains(due.list.Add, topicC) || !slices.Contains(due.list.Add, topicB) {
				t.Fatalf("after the save goes %+v, want b without c", due.list)
			}
		})
	}
}

func hostChangeMarked(topic string, number uint64) followChange {
	c := hostChange(topic, false, number)
	c.wasFollowed = true
	return c
}

func TestFollows_FO12_BetweenTwoTriesTheCallIsOpen(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string]func(r *followRun, number uint64){
		"the answer can't be read": func(r *followRun, number uint64) { r.f.answered(number, nil, r.now) },
		"malformed": func(r *followRun, number uint64) {
			r.isRefusedOf(number, native.SessionCallRefusalBadRequest, 0)
			r.brings("refused: bad_request")
		},
		"try again": func(r *followRun, number uint64) {
			r.isRefusedOf(number, native.SessionCallRefusalUnavailable, 5*time.Second)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			marked := r.follows(topicC, true)
			r.brings("list add c, on l1:11")
			ends(r, r.f.call.number)
			r.beats("l1", 11, namesGone(topicC))
			r.brings()
			r.now = r.now.Add(5 * time.Second)
			r.f.freed(r.now)
			r.brings("list add c, on l1:11")
			r.hears(storedList("l1", 12, topicC))
			r.brings(fmt.Sprintf("save l1:12 [c], followed c #%d", marked))
		})
	}
	t.Run("a call that is given up", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.follows(topicC, true)
		r.brings("list add c, on l1:11")
		r.isRefused(native.SessionCallRefusalUnavailable, 60000)
		r.f.disconnect()
		r.f.connect(false, r.now)
		r.beats("l1", 11, namesGone(topicC))
		if n := r.f.next(r.now, false).news; n == nil || n.takenOff[topicC] != closedWord {
			t.Fatalf("the host is to save %+v, want that c is gone", n)
		}
	})
	t.Run("a sign-in in its place", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.follows(topicC, true)
		r.brings("list add c, on l1:11")
		r.f.answered(r.f.call.number, nil, r.now)
		r.beats("l1", 11, func(h *followBeat) { h.names = true })
		r.now = r.now.Add(5 * time.Second)
		r.brings("list start, on l1:11")
		r.beats("l1", 11, namesGone(topicC))
		if n := r.f.next(r.now, false).news; n == nil || n.takenOff[topicC] != closedWord {
			t.Fatalf("the host is to save %+v, want that c is gone", n)
		}
	})
}

func TestFollows_FO12_ATopicOfTheWholeListThatWasToldAsGoneIsToldAsBack(t *testing.T) {
	t.Parallel()
	r := runsWith(t, savedList(10, topicC, topicB))
	r.brings("list start, on l1:10")
	r.hears(noList())
	r.beats("l1", 10, namesGone(topicC))
	r.brings("save marked")
	r.saves()
	r.brings("save l1:10 [b], "+cGone, "list start, whole [c b], on l1:10")
	r.saves()
	r.hears(storedList("l1", 12, topicC, topicB))
	r.brings("save l1:12 [c b], on c changed_elsewhere")
}

func TestFollows_FO12_AnOpenCallKeepsARemovalThatWasTold(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 11, namesGone(topicC))
	r.brings("save l1:11 [], " + cGone)
	r.saves()
	r.follows(topicC, false)
	r.brings("list add c, on l1:11")
	r.beats("l1", 11, namesGone(topicC))
	r.hears(withoutTopic(changedList("l1", 12), topicC))
	r.brings("save l1:12 []", "list add c, on l1:12")
}

func TestFollows_FO12_ATopicThatCameBackIsRefusedOnceMore(t *testing.T) {
	t.Parallel()
	refuses := func(seq uint64) native.SessionListResult {
		a := storedList("l1", seq)
		a.Refused = []native.SessionTopicRefusal{{Topic: topicC, Reason: native.SessionTopicReasonPrivateProject}}
		return a
	}
	const refused = "private_project c #0"
	r := sendsWhole(t, topicC)
	r.hears(refuses(11))
	r.brings("save l1:11 [], " + refused)
	r.beats("l1", 12)
	r.brings("list on l1:11")
	r.hears(changedList("l1", 12, topicC))
	r.beats("l1", 0)
	r.brings("list on l1:12")
	r.hears(noList())
	r.saves()
	r.brings("save l1:12 [c], on c changed_elsewhere", "list start, whole [c], on l1:12")
	r.saves()
	r.hears(refuses(13))
	r.brings("save l1:13 [], " + refused)
}

func ownSubagent(child string) string {
	return "notifications.agent.subagent~" + base64.RawURLEncoding.EncodeToString([]byte(me)) + "~" + child
}

func TestFollows_FO21_TheOwnNamesAreToldInNeitherDirection(t *testing.T) {
	t.Parallel()
	for _, own := range []string{ownSubagent("child"), "notifications.agent." + me, "notifications.agent.ACME." + me} {
		t.Run(own, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t)
			followed := r.wishes(own, false)
			r.brings("list add " + shortTopics(own) + ", on l1:11")
			r.hears(storedList("l1", 12))
			r.brings("save l1:12 [], " + followed)
			r.saves()
			r.wishes(topicD, false)
			r.brings("list add d, on l1:12")
			r.hears(changedList("l1", 13, own, topicB))
			r.brings("save l1:13 ["+shortTopics(own)+" b], on b changed_elsewhere", "list add d, on l1:13")
			r.saves()
			r.isOvertaken(changedList("l1", 14), 5*time.Second)
			r.brings("save l1:14 [], off b changed_elsewhere", "list add d, on l1:14")
			r.saves()
			r.follows(own, true)
			r.isOvertaken(changedList("l1", 9), 10*time.Second)
			r.brings("asks the host")
			r.f.hostList(nil, true, r.now)
			r.brings("save l1:9 []", "list add d "+shortTopics(own)+", on l1:9")
		})
	}
	for _, other := range []string{"notifications.agent.ses_b", "notifications.agent.ACME.ses_b", strings.Replace(ownSubagent("child"), "~", "~A", 1)} {
		t.Run(other, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, other)
			r.wishes(topicD, false)
			r.brings("list add d, on l1:11")
			r.hears(changedList("l1", 12))
			r.brings("save l1:12 [], off "+shortTopics(other)+" changed_elsewhere", "list add d, on l1:12")
		})
	}
}

func TestFollows_FO8_ATopicFromAMoveIsToldOnce(t *testing.T) {
	t.Parallel()
	r := runsWith(t, savedList(10))
	r.brings("list start, on l1:10")
	added := func(a native.SessionListResult) native.SessionListResult {
		a.Added = []string{topicC}
		return a
	}
	r.hears(added(storedList("l1", 11, topicC)))
	r.brings("save l1:11 [c], on c move")
	followed := r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(added(storedList("l1", 12, topicC, topicA)))
	r.saves()
	r.brings("save l1:12 [c a], "+followed, "list saved c, on l1:12")
}

func TestFollows_FO12_OnlyAListNewerThanTheNewestThatNamedTheRemovalEndsIt(t *testing.T) {
	t.Parallel()
	for _, seq := range []uint64{14, 16} {
		t.Run(fmt.Sprint("the late list is ", seq), func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			followed := r.wishes(topicA, false)
			r.brings("list add a, on l1:11")
			r.beats("l1", 12, namesGone(topicC))
			r.brings("save l1:11 [], " + cGone)
			r.saves()
			r.beats("l1", 15, namesGone(topicC))
			r.brings()
			r.hears(storedList("l1", seq, topicC, topicA))
			if seq < 15 {
				r.brings("save l1:14 [a], "+followed, "list saved c, on l1:14")
				return
			}
			r.brings("save l1:16 [c a], on c changed_elsewhere, "+followed, "list on l1:16")
		})
	}
}

func TestFollows_FO21_ATopicThatWasAwayBehindASlowSaveIsToldAsBack(t *testing.T) {
	t.Parallel()
	behind := func(t *testing.T, topics ...string) *followRun {
		r := signedInWith(t, topics...)
		slow := r.wishes(topicA, false)
		r.brings("list add a, on l1:11")
		r.hears(storedList("l1", 12, append(slices.Clone(topics), topicA)...))
		r.brings("save " + listText("l1", 12, append(slices.Clone(topics), topicA)...) + ", " + slow)
		r.wishes(topicD, false)
		r.brings("list add d, on l1:12")
		return r
	}
	t.Run("another program ends it and follows it again", func(t *testing.T) {
		t.Parallel()
		r := behind(t, topicC)
		r.hears(changedList("l1", 13, topicA))
		r.brings("list add d, on l1:13")
		r.isOvertaken(changedList("l1", 14, topicA, topicC), 5*time.Second)
		r.saves()
		r.brings("save l1:14 [a c], on c changed_elsewhere", "list add d, on l1:14")
	})
	t.Run("the agent ends it and follows it again", func(t *testing.T) {
		t.Parallel()
		r := behind(t, topicC)
		r.hears(changedList("l1", 13, topicC, topicA))
		ended := r.wishes(topicC, true)
		r.brings("list add d, remove c, on l1:13")
		r.hears(storedList("l1", 14, topicA, topicD))
		followed := r.wishes(topicC, false)
		r.brings("list add c, on l1:14")
		r.hears(storedList("l1", 15, topicA, topicD, topicC))
		r.saves()
		n := r.f.next(r.now, false).news
		if n == nil || len(n.takenOn)+len(n.takenOff) != 0 || !strings.HasSuffix(saveText(n), ended+", "+followed) {
			t.Fatalf("the host is to save %+v, want the two answers alone", n)
		}
	})
	t.Run("only a list in between had it", func(t *testing.T) {
		t.Parallel()
		r := behind(t, topicC)
		r.hears(changedList("l1", 13, topicC, topicA, topicB))
		r.brings("list add d, on l1:13")
		r.isOvertaken(changedList("l1", 14, topicC, topicA), 5*time.Second)
		r.saves()
		r.brings("save l1:14 [c a]", "list add d, on l1:14")
	})
	t.Run("the service takes it off, and another program follows it again", func(t *testing.T) {
		t.Parallel()
		r := behind(t, topicC)
		r.hears(withoutTopic(changedList("l1", 13, topicA), topicC))
		r.brings("list add d, on l1:13")
		r.isOvertaken(changedList("l1", 14, topicA, topicC), 5*time.Second)
		r.saves()
		r.brings("save l1:13 [a], "+cGone, "list add d, on l1:14")
		r.saves()
		r.brings("save l1:14 [a c], on c changed_elsewhere")
	})
}

func TestFollows_ASavedWishAndANewOneShareNoNumber(t *testing.T) {
	t.Parallel()
	c := hostChange(topicA, false, 2)
	r := runsWith(t, savedList(10), c)
	r.brings("list start, on l1:10")
	r.hears(storedList("l1", 11))
	r.brings("save l1:11 []", "list add a, on l1:11")
	r.saves()
	ended := r.wishes(topicA, true)
	r.hears(storedList("l1", 12, topicA))
	r.brings("save l1:12 [a]", "list remove a, on l1:12")
	r.saves()
	r.hears(storedList("l1", 13))
	r.brings("save l1:13 [], followed a #2, " + ended)
}

func TestFollows_FO12_AHeartbeatWithoutAListEndsNoRemoval(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	followed := r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.beats("l1", 11, namesGone(topicC))
	r.brings("save l1:11 [], " + cGone)
	r.saves()
	r.beats("l1", 0)
	r.hears(withoutTopic(storedList("l1", 12, topicA), topicC))
	r.brings("save l1:12 [a], "+followed, "list saved c, on l1:12")
}

func TestFollows_FO12_AnOldEndLeavesANewerRemovalTold(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	ended := r.wishes(topicC, true)
	r.brings("list remove c, on l1:11")
	r.beats("l1", 14, namesGone(topicC))
	r.brings("save l1:11 [], " + cGone)
	r.saves()
	r.hears(storedList("l1", 12))
	r.brings("save l1:12 [], "+ended, "list saved c, on l1:12")
	r.saves()
	r.beats("l1", 14, namesGone(topicC))
	r.brings()
}

func TestFollows_FO12_ARemovalIsNewerThanAListThatStillWaitsForTheHost(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 9)
	r.brings("list on l1:11")
	r.hears(changedList("l1", 9, topicC))
	r.brings("asks the host")
	r.beats("l1", 5, namesGone(topicC))
	r.brings("save l1:11 [], " + cGone)
	r.saves()
	r.f.hostList(nil, true, r.now)
	r.brings("save l1:9 []", "list saved c, on l1:9")
	r.saves()
	r.hears(withoutTopic(changedList("l1", 5), topicC))
	r.brings("asks the host")
	r.f.hostList(nil, true, r.now)
	r.now = r.now.Add(5 * time.Second)
	r.brings("save l1:5 []", "list saved c, on l1:5")
	r.saves()
	r.hears(changedList("l1", 6, topicC))
	r.brings("save l1:6 [c], on c changed_elsewhere")
}

func TestFollows_FO12_AfterAWaitingListARealReturnIsTold(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 9)
	r.brings("list on l1:11")
	r.hears(changedList("l1", 9, topicC))
	r.brings("asks the host")
	r.beats("l1", 5, namesGone(topicC))
	r.brings("save l1:11 [], " + cGone)
	r.f.hostList(nil, true, r.now)
	r.saves()
	r.brings("save l1:9 []", "list saved c, on l1:9")
	r.saves()
	r.hears(changedList("l1", 6, topicC))
	r.brings("asks the host")
	r.f.hostList(nil, true, r.now)
	r.brings("save l1:6 [c], on c changed_elsewhere")
	r.saves()
	r.beats("l1", 7, namesGone(topicC))
	r.f.next(r.now, false)
	if len(r.f.news) != 1 || saveText(r.f.news[0]) != "save l1:6 [], "+cGone {
		t.Fatalf("%d saves wait, want the second removal", len(r.f.news))
	}
}

func TestFollows_MV2_OneRefusalIsToldOnceAlsoIfItsSaveIsThrough(t *testing.T) {
	t.Parallel()
	notTaken := func(seq uint64) native.SessionListResult {
		a := storedList("l1", seq, topicC)
		a.PathChangeSaved = "8.l1"
		a.Refused = []native.SessionTopicRefusal{{Topic: topicB, Reason: native.SessionTopicReasonNotTakenOver}}
		return a
	}
	r := runsWith(t, savedList(10, topicC))
	r.brings("list start, on l1:10")
	r.hears(notTaken(11))
	r.brings("save l1:11 [c], not_taken_over b #0")
	r.beats("l1", 11, wantsNames)
	r.brings("list start, on l1:11")
	r.saves()
	r.hears(notTaken(12))
	r.brings("save l1:12 [c]")
}

func TestFollows_FO21_ARefusalAfterAReturnIsANewOne(t *testing.T) {
	t.Parallel()
	refuses := func(seq uint64) native.SessionListResult {
		a := storedList("l1", seq)
		a.Refused = []native.SessionTopicRefusal{{Topic: topicC, Reason: closedWord}}
		return a
	}
	r := sendsWhole(t, topicC)
	r.hears(refuses(11))
	r.brings("save l1:11 [], " + closedWord + " c #0")
	r.beats("l1", 12)
	r.brings("list on l1:11")
	r.hears(changedList("l1", 12, topicC))
	r.beats("l1", 0)
	r.brings("list on l1:12")
	r.hears(noList())
	r.brings("list start, whole [c], on l1:12")
	r.hears(withGap(refuses(13)))
	r.saves()
	r.brings("save l1:12 [c], on c changed_elsewhere")
	r.saves()
	r.brings("save l1:13 [], " + closedWord + " c #0, gap, slept, over")
}

func TestFollows_FO21_WhatWasToldAsOnIsToldAsGoneToo(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicD)
	r.follows(topicC, true)
	r.brings("list add c, on l1:11")
	r.now = r.now.Add(10 * time.Second)
	r.brings("list add c, on l1:11")
	r.hears(changedList("l1", 12, topicD, topicC))
	r.brings("save l1:12 [d c]", "list add c, on l1:12")
	r.hears(changedList("l1", 13, topicD))
	r.now = r.now.Add(5 * time.Second)
	r.brings("list add c, on l1:13")
	r.hears(changedList("l1", 14, topicD, topicC))
	r.saves()
	r.brings("save l1:14 [d c], on c changed_elsewhere")
	r.saves()
	r.now = r.now.Add(10 * time.Second)
	r.brings("list add c, on l1:14")
	r.hears(changedList("l1", 15, topicD))
	r.brings("save l1:15 [d], off c changed_elsewhere")
}

func TestFollows_FO12_ARemovalIsNamedAsSavedOnlyOnceItIsAlsoAfterAMove(t *testing.T) {
	t.Parallel()
	r := runsWith(t, savedList(10))
	r.brings("list start, on l1:10")
	a := storedList("l1", 11, topicC)
	a.Added = []string{topicC}
	r.hears(a)
	r.brings("save l1:11 [c], on c move")
	r.saves()
	r.brings("list saved c, on l1:11")
	r.hears(withoutTopic(changedList("l1", 12), topicC))
	r.brings("save l1:12 [], " + cGone)
	r.saves()
	r.brings("list saved c, on l1:12")
}

func TestFollows_FO12_AReplacedCallHidesNoRemoval(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.follows(topicC, true)
	r.brings("list add c, on l1:11")
	r.beats("l1", 11, wantsNames)
	r.now = r.now.Add(10 * time.Second)
	r.brings("list start, on l1:11")
	r.beats("l1", 11, namesGone(topicC))
	r.brings("save l1:11 [], " + cGone + ", removed c #2")
	r.saves()
	r.hears(changedList("l1", 13))
	r.brings("save l1:13 []", "list start, on l1:13")
}

func TestFollows_MV2_TheSaveOfAnOlderRefusalTellsNoNewerOne(t *testing.T) {
	t.Parallel()
	refuses := func(seq uint64, reason string, cameBy uint64) native.SessionListResult {
		a := storedList("l1", seq)
		a.List.CameBy = cameBy
		a.Refused = []native.SessionTopicRefusal{{Topic: topicB, Reason: reason}}
		return a
	}
	r := runsWith(t, savedList(10))
	r.brings("list start, on l1:10")
	r.hears(refuses(11, closedWord, 0))
	r.brings("save l1:11 [], " + closedWord + " b #0")
	r.beats("l1", 12, wantsNames)
	r.brings("list start, on l1:11")
	r.hears(refuses(13, native.SessionTopicReasonNotTakenOver, 9))
	r.saves()
	r.brings("save l1:13 [], not_taken_over b #0")
	r.beats("l1", 13, wantsNames)
	r.brings("list start, on l1:13")
	r.saves()
	r.hears(refuses(14, native.SessionTopicReasonNotTakenOver, 9))
	r.brings("save l1:14 []")
}

func TestFollows_FO12_AHeartbeatWithoutTheRemovalLeavesTheReturnToTheWaitingList(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 8, namesGone(topicC))
	r.brings("save l1:11 [], "+cGone, "list on l1:11")
	r.hears(changedList("l1", 9, topicC))
	r.beats("l1", 5)
	r.saves()
	r.brings("asks the host")
	r.f.hostList(nil, true, r.now)
	r.brings("save l1:9 [c], on c changed_elsewhere")
}

func TestFollows_FO7_AnEndAndASavedNameThatAreTooLargeTogetherGoOneByOne(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicA, topicB)
	r.beats("l1", 11, namesGone(topicB))
	r.brings("save l1:11 [a], off b " + closedWord)
	r.saves()
	ended := r.wishes(topicA, true)
	r.brings("list remove a, saved b, on l1:11")
	r.isRefused(native.SessionCallRefusalListTooLarge, 0)
	r.brings("list remove a, on l1:11")
	r.hears(withoutTopic(storedList("l1", 12), topicB))
	r.brings("save l1:12 [], "+ended, "list saved b, on l1:12")
}

func TestFollows_FO24_TheLibraryWakesForTheLaterOfTwoWaits(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(changedList("l1", 12, topicC))
	r.brings("save l1:12 [c]", "list add a, on l1:12")
	r.saves()
	older := r.f.call.number
	r.now = r.now.Add(10 * time.Second)
	r.brings("list add a, on l1:12")
	r.isRefusedOf(older, native.SessionCallRefusalUnavailable, time.Minute)
	r.hears(changedList("l1", 13, topicC))
	r.brings("save l1:13 [c]")
	r.saves()
	if at := r.f.wake(r.now); at != r.now.Add(time.Minute) {
		t.Fatalf("the library wakes after %s, want after the minute that the service has named", at.Sub(r.now))
	}
}

func TestFollows_FO30_ALossThatWasToldUsesTheMarkUp(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(changedList("l1", 12))
	r.brings("save l1:12 [], off c changed_elsewhere", "list add a, on l1:12")
	r.hears(changedList("l1", 13, topicC))
	r.now = r.now.Add(5 * time.Second)
	r.brings("list add a, on l1:13")
	r.follows(topicC, true)
	r.hears(changedList("l1", 14))
	r.saves()
	r.brings("save l1:14 []")
}

func TestFollows_FO12_AListThatWasAskedForAfterTheRemovalIsNewer(t *testing.T) {
	t.Parallel()
	taken := func(t *testing.T) *followRun {
		t.Helper()
		r := signedInWith(t, topicC)
		r.beats("l1", 12, namesGone(topicC))
		r.brings("save l1:11 [], "+cGone, "list on l1:11")
		return r
	}
	t.Run("the log has lost its end", func(t *testing.T) {
		t.Parallel()
		r := taken(t)
		r.hears(changedList("l1", 8, topicC))
		r.saves()
		r.brings("asks the host")
		r.f.hostList(nil, true, r.now)
		r.brings("save l1:8 [c], on c changed_elsewhere")
		r.saves()
		r.brings()
	})
	t.Run("the log was lost", func(t *testing.T) {
		t.Parallel()
		r := taken(t)
		r.hears(changedList("l2", 6, topicC))
		r.saves()
		r.brings("save l2:6 [c], on c changed_elsewhere", "list start, on l2:6")
		r.saves()
		r.hears(storedList("l2", 7, topicC))
		r.brings("save l2:7 [c]")
	})
	for _, log := range []string{"l1", "l2"} {
		t.Run("the list still names it as taken off, under "+log, func(t *testing.T) {
			t.Parallel()
			r := taken(t)
			r.hears(withoutTopic(changedList(log, 8, topicC), topicC))
			r.saves()
			if log == "l1" {
				r.brings("asks the host")
				r.f.hostList(nil, true, r.now)
				r.brings("save l1:8 []", "list saved c, on l1:8")
				return
			}
			r.brings("save l2:8 []", "list start, on l2:8")
		})
	}
	for name, isLater := range map[string]bool{"the try from before it": false, "the try from after it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.beats("l1", 12)
			r.brings("list on l1:11")
			tries := []uint64{r.f.call.number}
			r.beats("l1", 13, namesGone(topicC))
			r.brings("save l1:11 [], " + cGone)
			r.now = r.now.Add(10 * time.Second)
			r.brings("list on l1:11")
			tries = append(tries, r.f.call.number)
			if isLater {
				r.hearsOf(tries[1], changedList("l1", 12, topicC))
				r.saves()
				r.brings("save l1:12 [c], on c changed_elsewhere")
				r.saves()
				r.hearsOf(tries[0], changedList("l1", 12, topicC))
				r.brings()
				return
			}
			r.hearsOf(tries[0], changedList("l1", 12, topicC))
			r.saves()
			r.brings("save l1:12 []", "list saved c, on l1:12")
			r.saves()
			r.hears(changedList("l1", 12, topicC))
			r.brings("save l1:12 [c], on c changed_elsewhere")
		})
	}
}

func TestFollows_FO12_ALaterWordOnTheRemovalCountsFromItsOwnTime(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 12, namesGone(topicC))
	r.brings("save l1:11 [], "+cGone, "list on l1:11")
	r.saves()
	r.beats("l1", 15, namesGone(topicC))
	r.hears(changedList("l1", 14, topicC))
	r.brings("save l1:14 []", "list saved c, on l1:14")
	r.saves()
	r.hears(changedList("l1", 9, topicC))
	r.brings("asks the host")
	r.f.hostList(nil, true, r.now)
	r.brings("save l1:9 [c], on c changed_elsewhere")
}

func TestFollows_FO12_ALossThatWasToldLeavesTheMarkToTheRemoval(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	r.hears(changedList("l1", 12))
	r.brings("save l1:12 [], off c changed_elsewhere", "list add a, on l1:12")
	marked := r.follows(topicC, true)
	r.saves()
	r.hears(changedList("l1", 13, topicC))
	r.brings("save l1:13 [c]")
	r.saves()
	r.beats("l1", 14, namesGone(topicC))
	r.brings("save l1:13 [], " + cGone + fmt.Sprintf(", removed c #%d", marked))
	r.saves()
	if left := r.f.pending(topicC); left != nil {
		t.Fatalf("after the removal %+v still waits, and the host has struck it", *left)
	}
}

func TestFollows_FO12_ARemovalThatAHeartbeatHasToldIsNotToldByTheWaitingList(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 9)
	r.brings("list on l1:11")
	r.hears(withoutTopic(changedList("l1", 9), topicC))
	r.brings("asks the host")
	r.beats("l1", 9, namesGone(topicC))
	r.brings("save l1:11 [], " + cGone)
	r.saves()
	r.beats("l1", 10)
	r.f.hostList(nil, true, r.now)
	r.brings("save l1:9 []")
}

func TestFollows_FO24_NoTokenCutsThePauseAfterNoList(t *testing.T) {
	t.Parallel()
	comes := map[string]func(*followRun){
		"a token":                func(r *followRun) { r.f.renewed("ours", r.now) },
		"a token's connection":   func(r *followRun) { r.f.disconnect(); r.f.renewed("ours", r.now); r.f.connect(false, r.now) },
		"another connection":     func(r *followRun) { r.f.disconnect(); r.f.connect(false, r.now) },
		"the answer to a change": func(r *followRun) { r.hears(storedList("l1", 12, topicC, topicA)) },
		"no list for the change": func(r *followRun) { r.hears(noList()) },
	}

	for name, waits := range map[string]time.Duration{"a token": 5 * time.Second, "a token's connection": 0, "another connection": 0, "the answer to a change": 5 * time.Second, "no list for the change": 0} {
		t.Run("the mail has none, "+name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.wishes(topicA, false)
			r.brings("list add a, on l1:11")
			r.f.mailHasNoList(r.now)
			comes[name](r)
			if after := r.waits(); after != waits {
				t.Fatalf("the list goes after %s, want %s", after, waits)
			}
		})
	}
	for name, waits := range map[string]time.Duration{"a token": 5 * time.Second, "a token's connection": 0, "another connection": 0} {
		t.Run("the whole list finds none twice, "+name, func(t *testing.T) {
			t.Parallel()
			r := sendsWhole(t, topicC)
			r.hears(noList())
			r.brings("list start, whole [c], on l1:10")
			r.hears(noList())
			r.brings()
			comes[name](r)
			if after := r.waits(); after != waits {
				t.Fatalf("the whole list goes after %s, want %s", after, waits)
			}
			r.hears(noList())
			if after, next := r.waits(), map[bool]time.Duration{true: 5 * time.Second, false: 10 * time.Second}[waits == 0]; after != next {
				t.Fatalf("the next one goes after %s, want %s", after, next)
			}
		})
	}
}

func (r *followRun) hearsAbout(topic string, gives [][]followChange, answers ...native.SessionListResult) (words []string) {
	r.Helper()
	for range 100 {
		due := r.f.next(r.now, false)
		switch {
		case due.asksHost:
			r.f.hostList(gives[0], true, r.now)
			gives = gives[1:]
		case due.news != nil:
			for word, told := range map[string]map[string]string{"on again": due.news.takenOn, "off": due.news.takenOff} {
				if told[topic] != "" {
					words = append(words, word)
				}
			}
			for _, a := range due.news.answered {
				if a.topic == topic {
					words = append(words, "followed")
				}
			}
			r.saves()
		case len(answers) == 0:
			return words
		case r.f.call.number == 0:
			r.now = r.f.wake(r.now)
		case answers[0].Status == "":
			answers = answers[1:]
			r.now = r.f.wake(r.now)
		default:
			r.hears(answers[0])
			answers = answers[1:]
		}
	}
	r.Fatalf("after %q %d answers are left", words, len(answers))
	return nil
}

func TestFollows_FO12_ATopicThatWasToldAsOnAgainDoesNotGoWithoutAWord(t *testing.T) {
	t.Parallel()
	in := func(cameBy uint64, a native.SessionListResult) native.SessionListResult {
		a.List.CameBy = cameBy
		return a
	}
	none := native.SessionListResult{}
	marked := hostChangeMarked(topicC, 40)
	followed := hostChange(topicC, false, 40)
	for name, run := range map[string]struct {
		saved   followRecord
		changes []followChange
		gives   [][]followChange
		answers []native.SessionListResult
		want    []string
	}{
		"another program had brought it": {savedList(10, topicC), nil, [][]followChange{{marked}}, []native.SessionListResult{
			noList(), changedList("l2", 5, topicB), storedList("l2", 6, topicB), none, changedList("l2", 7, topicB, topicC), changedList("l2", 8, topicB), storedList("l2", 9, topicB, topicC),
		}, []string{"on again", "off", "followed"}},
		"our whole list had brought it": {savedList(10, topicC), nil, [][]followChange{{marked}, {hostChange(topicB, false, 41), followed}}, []native.SessionListResult{
			noList(), changedList("l2", 5, topicB), noListIn(7), none, in(7, changedList("l2", 7, topicB, topicC)), in(7, changedList("l2", 8, topicB)), in(7, storedList("l2", 9, topicB)), in(7, storedList("l2", 10, topicB, topicC)),
		}, []string{"on again", "off", "followed"}},
		"no list has had it since the word": {savedList(10, topicC), nil, [][]followChange{{marked}}, []native.SessionListResult{
			noList(), changedList("l2", 5, topicB), storedList("l2", 6, topicB), none, changedList("l2", 7, topicB, topicA), storedList("l2", 8, topicB, topicA, topicC),
		}, []string{"on again", "followed"}},
		"the program had stopped with it on the saved list": {savedList(7, topicB, topicC), []followChange{followed}, nil, []native.SessionListResult{
			changedList("l1", 8, topicB), storedList("l1", 9, topicB), storedList("l1", 10, topicB, topicC),
		}, []string{"off", "followed"}},
		"only its follow waits, beside a saved list": {savedList(7, topicB), []followChange{followed}, nil, []native.SessionListResult{
			changedList("l1", 8, topicB, topicC), changedList("l1", 9, topicB), storedList("l1", 10, topicB), storedList("l1", 11, topicB, topicC),
		}, []string{"off", "followed"}},
		"only its follow waits, and no list is saved": {followRecord{}, []followChange{followed}, nil, []native.SessionListResult{
			changedList("l1", 8, topicB, topicC), changedList("l1", 9, topicB), storedList("l1", 10, topicB), storedList("l1", 11, topicB, topicC),
		}, []string{"off", "followed"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := runsWith(t, run.saved, run.changes...)
			if got := r.hearsAbout(topicC, append(run.gives, nil, nil), run.answers...); !slices.Equal(got, run.want) {
				t.Fatalf("the host hears %q of C, want %q", got, run.want)
			}
		})
	}
}

func TestFollows_FO12_ATopicThatGoesBehindAnOpenSaveIsToldAsGoneIfItWasToldAsOnAgain(t *testing.T) {
	t.Parallel()
	for _, isHad := range []bool{false, true} {
		t.Run(fmt.Sprintf("a list has had it %t", isHad), func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicB)
			r.f.addChange(hostChange(topicC, false, 40))
			r.f.pending(topicC).word = toldOn
			r.brings("list add c, on l1:11")
			r.hears(changedList("l1", 12, topicB, topicA))
			r.brings("save l1:12 [b a], on a changed_elsewhere", "list add c, on l1:12")
			r.now = r.now.Add(10 * time.Second)
			r.brings("list add c, on l1:12")
			topics := []string{topicB, topicA}
			if isHad {
				topics = append(topics, topicC)
			}
			r.hears(changedList("l1", 13, topics...))
			r.now = r.now.Add(5 * time.Second)
			r.brings("list add c, on l1:13")
			r.hears(changedList("l1", 14, topicB, topicA))
			r.saves()
			if isHad {
				r.brings("save l1:14 [b a], off c changed_elsewhere")
				return
			}
			r.brings("save l1:14 [b a]")
		})
	}
}

func TestFollows_FO18_OneAnswerEndsEachTryOfASignInThatWasGivenUp(t *testing.T) {
	t.Parallel()
	for _, isEnding := range []bool{false, true} {
		t.Run(fmt.Sprintf("the session is ending %t", isEnding), func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.beats("l1", 11, wantsNames)
			r.brings("list start, on l1:11")
			first := r.f.call.number
			r.now = r.now.Add(10 * time.Second)
			r.brings("list start, on l1:11")
			r.f.otherLog("l2")
			r.brings()
			if isEnding {
				r.f.end(r.now.Add(20*time.Second), endPauseMost)
				r.brings()
			}
			r.hearsOf(first, changedList("l2", 5, topicC))
			if !isEnding {
				r.f.end(r.now.Add(20*time.Second), endPauseMost)
			}
			r.brings("list end l2:5")
		})
	}
}

func TestFollows_FO24_AChangeThatHearsNoListAgainAndAgainGoesWithGrowingPauses(t *testing.T) {
	t.Parallel()
	isOvertaken := func(seq uint64, q *native.SessionListRequest) native.SessionListResult {
		if q.Start && !q.Whole {
			return storedList("l1", seq, topicC)
		}
		if q.Whole {
			return changedList("l1", seq, topicC)
		}
		return noList()
	}
	t.Run("another list stands instead of the whole one", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.wishes(topicA, false)
		if got, want := r.contends(13, isOvertaken), []string{"0s", "0s", "0s", "0s", "0s", "0s", "5s", "0s", "0s", "10s", "0s", "0s", "20s"}; !slices.Equal(got, want) {
			t.Fatalf("the change, the whole list and the sign-in go after %v, want %v", got, want)
		}
	})
	for name, run := range map[string]struct {
		topic string
		ends  bool
		left  []string
	}{
		"a follow": {topicA, false, []string{topicC, topicA}},
		"an end":   {topicC, true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.wishes(run.topic, run.ends)
			if got, want := r.contends(13, isBehindWithTheList), []string{"0s", "0s", "0s", "0s", "5s", "0s", "10s", "0s", "20s", "0s", "30s", "0s", "30s"}; !slices.Equal(got, want) {
				t.Fatalf("the change and the whole list go after %v, want %v", got, want)
			}
			r.hears(storedList("l1", 60, run.left...))
			r.wishes(topicB, false)
			if got, want := r.contends(5, isBehindWithTheList), []string{"0s", "0s", "0s", "0s", "5s"}; !slices.Equal(got, want) {
				t.Fatalf("after a stored change they go after %v, want %v", got, want)
			}
		})
	}
}

func TestFollows_FO24_ANewConnectionEndsThePauseWithoutAnAnswerAndNotTheOneAfterChanged(t *testing.T) {
	t.Parallel()
	connects := func(r *followRun) {
		r.f.disconnect()
		r.f.connect(false, r.now)
	}
	t.Run("the call had no answer", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.wishes(topicA, false)
		r.brings("list add a, on l1:11")
		for _, pause := range []time.Duration{10 * time.Second, 20 * time.Second} {
			r.now = r.now.Add(pause)
			r.brings("list add a, on l1:11")
		}
		connects(r)
		r.brings("list add a, on l1:11")
		r.now = r.now.Add(10*time.Second - 1)
		r.brings()
		r.now = r.now.Add(1)
		r.brings("list add a, on l1:11")
	})
	t.Run("others had overtaken it", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.wishes(topicA, false)
		r.brings("list add a, on l1:11")
		r.hears(changedList("l1", 12, topicC))
		r.brings("save l1:12 [c]", "list add a, on l1:12")
		r.saves()
		r.hears(changedList("l1", 13, topicC))
		connects(r)
		r.brings("save l1:13 [c]")
		r.saves()
		r.now = r.now.Add(5*time.Second - 1)
		r.brings()
		r.now = r.now.Add(1)
		r.brings("list add a, on l1:13")
	})
	t.Run("it has heard no_list twice, each time after a recovery", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.wishes(topicA, false)
		r.contends(4, func(seq uint64, q *native.SessionListRequest) native.SessionListResult {
			if q.Whole {
				return storedList("l1", seq, topicC)
			}
			return noList()
		})
		r.hears(storedList("l1", 40, topicC))
		connects(r)
		if after := r.waits(); after != 5*time.Second {
			t.Fatalf("on the new connection the change goes after %s, want 5s", after)
		}
	})
}

func TestFollows_LO9_TheFirstAnswerEndsACallThatWasGivenUp(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		asks func(*followRun)
		list string
	}{
		"a change":  {func(r *followRun) { r.wishes(topicA, false) }, "list add a, on l1:11"},
		"a sign-in": {func(r *followRun) { r.beats("l1", 11, wantsNames) }, "list start, on l1:11"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			run.asks(r)
			r.brings(run.list)
			first := r.f.call.number
			r.now = r.now.Add(10 * time.Second)
			r.brings(run.list)
			second := r.f.call.number
			r.beats("l2", 5)
			r.brings()
			r.hearsOf(first, changedList("l2", 5, topicC))
			r.brings("list start")
			signIn := r.f.call.number
			r.hearsOf(second, changedList("l2", 5, topicC))
			r.brings()
			r.hearsOf(signIn, changedList("l2", 5, topicC))
			r.brings("save l2:5 [c]", "list start, on l2:5")
		})
	}
}

func TestFollows_FO12_EachAnswerThatNamesTheRemovalIsNewerThanTheTriesBeforeIt(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 50, namesGone(topicC))
	r.brings("save l1:11 [], "+cGone, "list on l1:11")
	r.saves()
	r.beats("l1", 14, namesGone(topicC))
	r.hears(changedList("l1", 13, topicC))
	r.brings("save l1:13 []", "list saved c, on l1:13")
}

func TestFollows_FO24_RightsThatReallyChangeBeginNoPauseAnew(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	theirs := func(seq uint64) native.SessionListResult {
		a := changedList("l1", seq, topicC)
		a.ContextID = "theirs"
		return a
	}
	r.beats("l1", 12)
	r.brings("list on l1:11")
	r.hears(theirs(12))
	if got := r.contends(3, func(seq uint64, _ *native.SessionListRequest) native.SessionListResult { return theirs(seq) }); !slices.Equal(got, []string{"0s", "5s", "10s"}) {
		t.Fatalf("the rights are stated after %v", got)
	}
	r.hears(theirs(40))
	r.f.disconnect()
	r.f.renewed("grown", r.now)
	r.f.connect(true, r.now)
	if got := r.contends(2, func(seq uint64, _ *native.SessionListRequest) native.SessionListResult { return theirs(seq + 40) }); !slices.Equal(got, []string{"20s", "30s"}) {
		t.Fatalf("under the new rights the list goes after %v", got)
	}
	r.hears(theirs(80))
	r.f.disconnect()
	r.f.renewed("grown again", r.now)
	r.f.connect(true, r.now)
	if got := r.contends(2, func(seq uint64, _ *native.SessionListRequest) native.SessionListResult { return theirs(seq + 80) }); !slices.Equal(got, []string{"30s", "30s"}) {
		t.Fatalf("under still newer rights the list goes after %v", got)
	}
}

func (r *followRun) waits() time.Duration {
	began := r.now
	for r.now.Before(began.Add(time.Minute)) {
		due := r.f.next(r.now, false)
		if due.list != nil {
			return r.now.Sub(began)
		}
		if due.asksHost {
			r.f.hostList([]followChange{hostChange(topicC, false, 40)}, true, r.now)
			continue
		}
		if due.token {
			r.f.renewed(r.f.context, r.now)
			continue
		}
		if due.news != nil {
			r.saves()
			continue
		}
		at := r.f.wake(r.now)
		if at.IsZero() {
			return time.Minute
		}
		r.now = at
	}
	return time.Minute
}

func TestFollows_FO30_ANewerFollowLeavesALossToldOnce(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicB, topicC)
	r.follows(topicC, true)
	r.brings("list add c, on l1:11")
	r.hears(changedList("l1", 12, topicB))
	r.brings("save l1:12 [b], off c changed_elsewhere", "list add c, on l1:12")
	r.saves()
	r.hears(changedList("l1", 13, topicB, topicA))
	r.brings("save l1:13 [b a], on a changed_elsewhere")
	r.follows(topicC, true)
	for seq := uint64(14); seq < 16; seq++ {
		r.now = r.now.Add(10 * time.Second)
		r.brings("list add c, on l1:" + fmt.Sprint(seq-1))
		r.hears(changedList("l1", seq, append([]string{topicB, topicA}, map[uint64][]string{14: {topicC}}[seq]...)...))
	}
	r.saves()
	r.brings("save l1:15 [b a]")
}

func TestFollows_FO24_ARemovalOfAllThatWaitedEndsItsPauses(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	theirs := func(seq uint64, _ *native.SessionListRequest) native.SessionListResult {
		a := changedList("l1", seq, topicC)
		a.ContextID = "theirs"
		return a
	}
	r.follows(topicC, true)
	r.contends(4, theirs)
	r.hears(withoutTopic(theirs(40, nil), topicC))
	for r.f.pending(topicC) != nil {
		due := r.f.next(r.now, false)
		if due.token {
			r.f.renewed(r.f.context, r.now)
		}
		if due.news != nil {
			r.saves()
		}
	}
	if r.f.call.number != 0 {
		r.hears(withoutTopic(theirs(41, nil), topicC))
	}
	r.wishes(topicA, false)
	if after := r.waits(); after != 0 {
		t.Fatalf("the next change of the agent goes after %s", after)
	}
}

func TestFollows_FO24_ThePauseOfAQueryHoldsNoLaterChange(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 12)
	r.brings("list on l1:11")
	r.hears(changedList("l1", 11, topicC))
	r.brings("save l1:11 [c]")
	r.saves()
	r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
}

func TestFollows_FO18_RightsThatChangeAfterTheEndHoldItUpForNothing(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	theirs := func(seq uint64, _ *native.SessionListRequest) native.SessionListResult {
		a := changedList("l1", seq, topicC)
		a.ContextID = "theirs"
		return a
	}
	r.beats("l1", 12)
	r.contends(4, theirs)
	r.hears(theirs(40, nil))
	r.f.end(r.now.Add(20*time.Second), endPauseMost)
	r.f.disconnect()
	r.f.renewed("grown", r.now)
	r.f.connect(true, r.now)
	r.brings("list end l1:40")
}

func TestFollows_FO24_AWholeListWhoseOwnBaseIsInForceAgainIsFollowedAtOnce(t *testing.T) {
	t.Parallel()
	r := sendsWhole(t, topicC)
	r.hears(changedList("l1", 10, topicC))
	r.brings("save l1:10 [c]", "list start, on l1:10")
	r.saves()
	itself := func(uint64, *native.SessionListRequest) native.SessionListResult {
		return changedList("l1", 10, topicC)
	}
	r.hears(itself(0, nil))
	if got := r.contends(3, itself); !slices.Equal(got, []string{"5s", "10s", "20s"}) {
		t.Fatalf("a sign-in that hears its own base goes again after %v", got)
	}
}

func TestFollows_FO10_OnANewConnectionThePausesAfterTheMailsNoListBeginAnew(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	for range 4 {
		r.f.mailHasNoList(r.now)
	}
	r.f.disconnect()
	r.now = r.now.Add(time.Second)
	r.f.connect(false, r.now)
	r.brings("list on l1:11")
	r.hears(storedList("l1", 12, topicC))
	r.brings("save l1:12 [c]")
	r.saves()
	r.f.mailHasNoList(r.now)
	if after := r.waits(); after != 5*time.Second {
		t.Fatalf("on the new connection the list goes %s after the mail's first no_list", after)
	}
}

func TestFollows_FO24_AChangedUnderTheOwnRightsKeepsTheCountOfThePassiveList(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	theirs := func(seq uint64, _ *native.SessionListRequest) native.SessionListResult {
		a := changedList("l1", seq, topicC)
		a.ContextID = "theirs"
		return a
	}
	r.beats("l1", 12)
	r.contends(5, theirs)
	ours := changedList("l1", 40, topicC)
	ours.ContextID = r.f.context
	r.hears(ours)
	r.beats("l1", 41)
	if after := r.waits(); after != 0 {
		t.Fatalf("the query for the newer list goes after %s", after)
	}
	r.hears(theirs(41, nil))
	if after := r.waits(); after != 30*time.Second {
		t.Fatalf("the passive list goes after %s, want 30s", after)
	}
}

func TestFollows_FO3_OwnRightsThatEachTokenBringsAnewCutNoPause(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct{ takesTheirs, connects, follows bool }{
		"the answer's rights, a follow waits":                      {true, false, true},
		"the answer's rights, a follow waits, on a new connection": {true, true, true},
		"others each time, a follow waits":                         {false, false, true},
		"others each time, a follow waits, on a new connection":    {false, true, true},
		"others each time, nothing waits":                          {false, false, false},
		"others each time, nothing waits, on a new connection":     {false, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			if run.follows {
				r.wishes(topicA, false)
			}
			r.beats("l1", 12)
			began, last, theirs, seq, tokens := r.now, r.now, "", uint64(20), 0
			var goes []time.Duration
			for !r.now.After(began.Add(10 * time.Minute)) {
				if len(goes) > 40 {
					t.Fatalf("%d lists and %d tokens go in %s", len(goes), tokens, r.now.Sub(began))
				}
				due := r.f.next(r.now, false)
				if due.news != nil {
					r.saves()
				}
				if due.token {
					own := fmt.Sprint("ours ", seq)
					if run.takesTheirs {
						own = theirs
					}
					if tokens++; run.connects {
						r.f.disconnect()
					}
					if r.f.renewed(own, r.now); run.connects {
						r.f.connect(true, r.now)
					}
				}
				if due.list != nil {
					seq++
					goes, last, theirs = append(goes, r.now.Sub(last)), r.now, fmt.Sprint("theirs ", seq)
					a := changedList("l1", seq, topicC)
					a.ContextID = theirs
					r.hears(a)
				}
				if due.news == nil && !due.token && due.list == nil {
					at := r.f.wake(r.now)
					if at.IsZero() {
						t.Fatalf("after %v no list goes any more", goes)
					}
					r.now = at
				}
			}
			if len(goes) < 20 || len(goes) > 24 || tokens > len(goes) {
				t.Fatalf("%d lists and %d tokens go in ten minutes, after %v", len(goes), tokens, goes)
			}
			atOnce := 2
			if run.connects && !run.follows {
				atOnce = 3
			}
			for i, d := range goes[atOnce:] {
				if want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}[min(i, 3)]; d != want {
					t.Fatalf("after %d lists at once the lists go after %v", atOnce, goes)
				}
			}
		})
	}
}

func TestFollows_FO12_TheLossOfASavedTopicIsToldWhileANewerFollowWaits(t *testing.T) {
	t.Parallel()
	loses := func(r *followRun, seq uint64, want string, topics ...string) {
		r.Helper()
		r.hears(changedList("l1", seq, topics...))
		if due := r.f.next(r.now, false); due.news == nil || saveText(due.news) != want {
			t.Fatalf("%+v comes, want %q", due.news, want)
		}
	}
	t.Run("the older follow was stored and saved", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicD)
		r.wishes(topicC, false)
		r.brings("list add c, on l1:11")
		r.wishes(topicC, false)
		r.hears(storedList("l1", 12, topicD, topicC))
		r.savesAll()
		loses(r, 13, "save l1:13 [d], off c changed_elsewhere", topicD)
	})
	for _, isStored := range []bool{true, false} {
		t.Run(fmt.Sprintf("behind a slow save the topic went, the agent ended it, and follows it again: the end is stored %t", isStored), func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			a := r.wishes(topicA, false)
			r.brings("list add a, on l1:11")
			r.hears(storedList("l1", 12, topicC, topicA))
			r.brings("save l1:12 [c a], " + a)
			b := r.wishes(topicB, false)
			r.brings("list add b, on l1:12")
			r.hears(changedList("l1", 13, topicA))
			r.brings("list add b, on l1:13")
			r.hears(storedList("l1", 14, topicA, topicB))
			ended := r.wishes(topicC, true)
			r.brings("list remove c, on l1:14")
			want := "save l1:14 [a b], off c changed_elsewhere, " + b
			if isStored {
				r.hears(storedList("l1", 15, topicA, topicB))
				want = "save l1:15 [a b], off c changed_elsewhere, " + b + ", " + ended
			}
			r.wishes(topicC, false)
			r.f.next(r.now, false)
			r.saves()
			if due := r.f.next(r.now, false); due.news == nil || saveText(due.news) != want {
				t.Fatalf("%s comes, want %q", saveText(due.news), want)
			}
		})
	}
	t.Run("the follow behind the end is stored before the first save is through", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		a := r.wishes(topicA, false)
		r.brings("list add a, on l1:11")
		r.hears(storedList("l1", 12, topicC, topicA))
		r.brings("save l1:12 [c a], " + a)
		b := r.wishes(topicB, false)
		r.brings("list add b, on l1:12")
		r.hears(changedList("l1", 13, topicA))
		r.brings("list add b, on l1:13")
		r.hears(storedList("l1", 14, topicA, topicB))
		ended := r.wishes(topicC, true)
		r.brings("list remove c, on l1:14")
		r.hears(storedList("l1", 15, topicA, topicB))
		again := r.wishes(topicC, false)
		r.brings("list add c, on l1:15")
		off := r.wishes(topicA, true)
		r.hears(withoutTopic(changedList("l1", 16, topicB), topicA))
		r.brings("list add c, remove a, on l1:16")
		r.hears(storedList("l1", 17, topicB, topicC))
		r.saves()
		r.brings("save l1:16 [b], off a private_project, off c changed_elsewhere, " + b + ", " + ended)
		r.saves()
		r.brings("save l1:17 [b c], " + again + ", " + off)
	})
	t.Run("the agent's end is its last word", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		a := r.wishes(topicA, false)
		r.brings("list add a, on l1:11")
		r.hears(storedList("l1", 12, topicC, topicA))
		r.brings("save l1:12 [c a], " + a)
		b := r.wishes(topicB, false)
		r.brings("list add b, on l1:12")
		r.hears(changedList("l1", 13, topicA))
		r.brings("list add b, on l1:13")
		r.hears(storedList("l1", 14, topicA, topicB))
		ended := r.wishes(topicC, true)
		r.brings("list remove c, on l1:14")
		r.hears(storedList("l1", 15, topicA, topicB))
		r.saves()
		r.brings("save l1:15 [a b], " + b + ", " + ended)
	})
}

func TestFollows_FO12_ALossThatAnOwnFollowHidBehindASlowSaveIsToldWithTheNextOne(t *testing.T) {
	t.Parallel()
	begins := func(t *testing.T) *followRun {
		r := signedInWith(t, topicC)
		a := r.wishes(topicA, false)
		r.brings("list add a, on l1:11")
		r.hears(storedList("l1", 12, topicC, topicA))
		r.brings("save l1:12 [c a], " + a)
		r.wishes(topicB, false)
		r.brings("list add b, on l1:12")
		r.hears(changedList("l1", 13, topicA))
		r.brings("list add b, on l1:13")
		r.wishes(topicC, true)
		return r
	}
	words := func(r *followRun) (told []string) {
		if r.f.given {
			r.saves()
		}
		for due := r.f.next(r.now, false); due.news != nil; due = r.f.next(r.now, false) {
			told = append(told, saveText(due.news))
			r.saves()
		}
		return told
	}
	isTold := func(t *testing.T, times int, told []string) {
		t.Helper()
		if n := strings.Count(strings.Join(told, "; "), "off c changed_elsewhere"); n != times {
			t.Fatalf("the host hears %d times that C is off, want %d, in %q", n, times, told)
		}
	}
	t.Run("the own follow was stored, and a newer one waits", func(t *testing.T) {
		t.Parallel()
		r := begins(t)
		r.hears(storedList("l1", 14, topicA, topicB))
		r.brings("list remove c, on l1:14")
		r.wishes(topicC, false)
		r.now = r.now.Add(10 * time.Second)
		r.brings("list add c, on l1:14")
		r.wishes(topicC, false)
		r.hears(storedList("l1", 15, topicA, topicB, topicC))
		r.brings("list add c, on l1:15")
		r.hears(changedList("l1", 16, topicA, topicB))
		isTold(t, 1, words(r))
	})
	t.Run("the own follow has no answer, and the host saves in between", func(t *testing.T) {
		t.Parallel()
		r := begins(t)
		first := r.f.call.number
		r.wishes(topicC, false)
		r.now = r.now.Add(10 * time.Second)
		r.brings("list add b c, on l1:13")
		r.hearsOf(first, changedList("l1", 14, topicA, topicC))
		told := words(r)
		r.waits()
		r.hears(changedList("l1", 17))
		isTold(t, 1, append(told, words(r)...))
	})
	t.Run("a newer list has come since the own end went out", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.wishes(topicC, true)
		r.brings("list remove c, on l1:11")
		r.wishes(topicC, false)
		r.now = r.now.Add(10 * time.Second)
		r.brings("list add c, on l1:11")
		r.hears(changedList("l1", 12, topicC))
		r.brings("save l1:12 [c]", "list add c, on l1:12")
		r.hears(changedList("l1", 13))
		isTold(t, 1, words(r))
	})
	t.Run("the own end can have taken it off this very list", func(t *testing.T) {
		t.Parallel()
		r := begins(t)
		first := r.f.call.number
		r.wishes(topicC, false)
		r.now = r.now.Add(10 * time.Second)
		r.brings("list add b c, on l1:13")
		r.hearsOf(first, changedList("l1", 14, topicA, topicC))
		r.wishes(topicC, true)
		r.now = r.now.Add(5 * time.Second)
		r.brings("list add b, remove c, on l1:14")
		r.wishes(topicC, false)
		r.now = r.now.Add(10 * time.Second)
		r.brings("list add b c, on l1:14")
		r.hears(changedList("l1", 15, topicA, topicB))
		isTold(t, 0, words(r))
	})
}

func isBehindWithTheList(seq uint64, q *native.SessionListRequest) native.SessionListResult {
	if q.Whole {
		return storedList("l1", seq, topicC)
	}
	return noList()
}

func TestFollows_FO24_AStoredChangeBeginsTheCountOfNoListAnewForOneThatWaits(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.contends(13, isBehindWithTheList)
	r.wishes(topicB, false)
	r.hears(storedList("l1", 60, topicC, topicA))
	if got, want := r.contends(5, isBehindWithTheList), []string{"0s", "0s", "0s", "0s", "5s"}; !slices.Equal(got, want) {
		t.Fatalf("the change that still waited and its whole lists go after %v, want %v", got, want)
	}
}

func TestFollows_FO24_AWholeListWithTheLastChangeEndsTheCountOfNoList(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	a := r.f.wishes(topicA, false, false, r.now)
	r.contends(13, isBehindWithTheList)
	r.hears(noListIn(7))
	r.brings("asks the host")
	r.f.hostList([]followChange{hostChange(topicC, false, 40), hostChange(topicA, false, a)}, true, r.now)
	r.brings("list start, whole [c a], since the move 7, on l1:32")
	moved := storedList("l1", 60, topicC, topicA)
	moved.List.CameBy = 7
	r.hears(moved)
	r.wishes(topicB, false)
	if got, want := r.contends(5, isBehindWithTheList), []string{"0s", "0s", "0s", "0s", "5s"}; !slices.Equal(got, want) {
		t.Fatalf("the next change and its whole lists go after %v, want %v", got, want)
	}
}

func TestFollows_FO24_ASignInWaitsForNoPauseOfAChangeThatHearsNoList(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.contends(8, isBehindWithTheList)
	r.hears(storedList("l1", 60, topicC))
	r.brings("save l1:60 [c]")
	r.saves()
	r.brings()
	r.beats("l1", 60, wantsNames)
	r.brings("list start, on l1:60")
}

func TestFollows_LO9_AnAnswerToAGivenUpChangeEndsNoGivenUpSignIn(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.brings("list add a, on l1:11")
	change := r.f.call.number
	r.beats("l1", 11, wantsNames)
	r.now = r.now.Add(10 * time.Second)
	r.brings("list start, on l1:11")
	signIn := r.f.call.number
	r.beats("l2", 5)
	r.brings()
	r.hearsOf(change, changedList("l1", 12, topicC))
	r.brings()
	r.hearsOf(signIn, changedList("l1", 12, topicC))
	r.brings("list start")
}

func TestFollows_LO9_AnAnswerToAGivenUpCallLeavesThePauseOfTheSignInAfterIt(t *testing.T) {
	t.Parallel()
	t.Run("the sign-in has gone out and its answer cannot be read", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.beats("l1", 12)
		r.brings("list on l1:11")
		query := r.f.call.number
		r.beats("l1", 12, wantsNames)
		r.now = r.now.Add(10 * time.Second)
		r.brings("list start, on l1:11")
		r.f.answered(r.f.call.number, nil, r.now)
		r.hearsOf(query, changedList("l1", 12, topicC))
		if after := r.waits(); after != 10*time.Second {
			t.Fatalf("the sign-in goes again after %s, want 10s", after)
		}
	})
	t.Run("the wait that the service names for the given-up call is none of the sign-in's", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.wishes(topicA, false)
		r.brings("list add a, on l1:11")
		change := r.f.call.number
		r.beats("l1", 11, wantsNames)
		r.now = r.now.Add(10 * time.Second)
		r.brings("list start, on l1:11")
		r.isRefusedOf(change, native.SessionCallRefusalUnavailable, time.Minute)
		if after := r.waits(); after != 20*time.Second {
			t.Fatalf("the sign-in goes again after %s, want 20s", after)
		}
	})
	t.Run("the pause is that of the given-up call", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.wishes(topicA, false)
		r.brings("list add a, on l1:11")
		first := r.f.call.number
		r.now = r.now.Add(10 * time.Second)
		r.brings("list add a, on l1:11")
		r.beats("l2", 5)
		r.f.answered(r.f.call.number, nil, r.now)
		r.brings()
		r.hearsOf(first, changedList("l2", 5, topicC))
		r.brings("list start")
	})
	hasATryOut := func(t *testing.T) (r *followRun, signIn uint64) {
		r = signedInWith(t, topicC)
		r.wishes(topicC, true)
		r.brings("list remove c, on l1:11")
		change := r.f.call.number
		r.beats("l1", 11, wantsNames)
		r.now = r.now.Add(10 * time.Second)
		r.brings("list start, on l1:11")
		signIn = r.f.call.number
		r.now = r.now.Add(20 * time.Second)
		r.brings("list start, on l1:11")
		r.isRefusedOf(r.f.call.number, native.SessionCallRefusalUnavailable, time.Second)
		r.isRefusedOf(change, native.SessionCallRefusalListTooLarge, 0)
		r.brings()
		return r, signIn
	}
	t.Run("a try of the sign-in that is still out counts", func(t *testing.T) {
		t.Parallel()
		r, signIn := hasATryOut(t)
		r.hearsOf(signIn, storedList("l1", 12, topicC))
		r.brings("save l1:12 [c]")
		r.saves()
		r.now = r.now.Add(time.Second)
		r.brings("list remove c, on l1:12")
	})
	t.Run("the end names the list of a try that is still out", func(t *testing.T) {
		t.Parallel()
		r, signIn := hasATryOut(t)
		r.ends()
		r.brings()
		r.hearsOf(signIn, storedList("l1", 12, topicC))
		r.brings("list end l1:12")
	})
	t.Run("a try of another given-up call stays", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.wishes(topicA, false)
		r.brings("list add a, on l1:11")
		change := r.f.call.number
		r.beats("l1", 11, wantsNames)
		r.now = r.now.Add(10 * time.Second)
		r.brings("list start, on l1:11")
		signIn := r.f.call.number
		r.beats("l2", 5)
		r.hearsOf(signIn, changedList("l2", 5, topicC))
		r.brings("list start")
		r.hearsOf(change, storedList("l1", 12, topicC, topicA))
		r.ends()
		r.now = r.now.Add(10 * time.Second)
		r.brings("list end l1:12")
	})
}

func TestFollows_FO24_TwoStaysInTurnBringNoRoundOfWholeLists(t *testing.T) {
	t.Parallel()
	r := sendsWhole(t, topicC)
	stays := func(seq uint64, _ *native.SessionListRequest) native.SessionListResult {
		return noListIn(7 + 2*(seq%2))
	}
	r.hears(stays(0, nil))
	if got, want := r.contends(7, stays), []string{"0s", "0s", "0s", "5s", "10s", "20s", "30s"}; !slices.Equal(got, want) {
		t.Fatalf("the whole list goes after %v, want %v", got, want)
	}
	r.hears(storedList("l1", 60, topicC))
	if due := r.f.next(r.now, false); due.news == nil || due.list != nil {
		t.Fatalf("after the stored list comes %+v, want its save alone", due)
	}
	r.saves()
	r.beats("l1", 0)
	if after := r.waits(); after != 0 {
		t.Fatalf("after a stored list the next one goes after %s", after)
	}
	r.hears(noListIn(7))
	if got, want := r.contends(4, stays), []string{"0s", "0s", "0s", "5s"}; !slices.Equal(got, want) {
		t.Fatalf("in a new recovery the whole list goes after %v, want %v", got, want)
	}
}

func TestFollows_FO12_ARemovalNamedBesideAnOpenFollowIsNoNewerThanBefore(t *testing.T) {
	t.Parallel()
	hears := func(isNamedAgain bool) (got []string) {
		r := runsWith(t, savedList(10, topicC, topicB))
		r.brings("list start, on l1:10")
		r.hears(noList())
		r.beats("l1", 12, namesGone(topicC))
		r.brings("save marked")
		r.saves()
		if due := r.f.next(r.now, false); due.news == nil || due.list == nil || !due.list.Whole {
			t.Fatalf("after the mark comes %+v, want the removal's save and the whole list", due)
		}
		if isNamedAgain {
			r.beats("l1", 12, namesGone(topicC))
		}
		r.saves()
		r.hears(changedList("l1", 11, topicC, topicB))
		for due := r.f.next(r.now, false); due.news != nil || due.list != nil; due = r.f.next(r.now, false) {
			if due.news != nil {
				got = append(got, saveText(due.news))
				r.saves()
			}
			if due.list != nil {
				var w followWorld
				w.notes(*due.list)
				got = append(got, w.calls...)
			}
		}
		return got
	}
	with, without := hears(true), hears(false)
	if !slices.Equal(with, without) || !strings.Contains(with[0], "save l1:11 [c b]") {
		t.Fatalf("with the heartbeat comes %q, without it %q", with, without)
	}
}

func TestFollows_FO24_ALaterSignInBeginsNoPauseOfAChangeAnew(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.contends(4, isBehindWithTheList)
	r.hears(storedList("l1", 60, topicC))
	r.brings("save l1:60 [c]")
	r.saves()
	r.now = r.now.Add(4 * time.Second)
	r.beats("l1", 60, wantsNames)
	r.brings("list start, on l1:60")
	r.hears(storedList("l1", 61, topicC))
	if after := r.waits(); after != time.Second {
		t.Fatalf("the change goes after %s, want 1s", after)
	}
	r.hears(noList())
	if got, want := r.contends(2, isBehindWithTheList), []string{"0s", "10s"}; !slices.Equal(got, want) {
		t.Fatalf("after the next recovery the change goes after %v, want %v", got, want)
	}
}

func TestFollows_FO18_EndedToAListWithoutAnEndCannotBeRead(t *testing.T) {
	t.Parallel()
	ended := func(uint64, *native.SessionListRequest) native.SessionListResult {
		return native.SessionListResult{Status: native.SessionListStatusEnded}
	}
	want := []string{"0s", "5s", "10s", "20s", "30s", "30s"}
	r := runsWith(t, savedList(10, topicC))
	if got := r.contends(6, ended); !slices.Equal(got, want) {
		t.Fatalf("the sign-in goes after %v, want %v", got, want)
	}
	r = signedInWith(t, topicC)
	r.wishes(topicA, false)
	if got := r.contends(6, ended); !slices.Equal(got, want) {
		t.Fatalf("the change goes after %v, want %v", got, want)
	}
}

func TestFollows_FO12_ARemovalThatStandsKeepsThePausesOfItsWholeSave(t *testing.T) {
	t.Parallel()
	for name, gone := range map[string][]string{"one removal": {topicC}, "two removals in one save": {topicC, topicD}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, gone...)
			r.beats("l1", 12)
			var saved []string
			goes := r.contends(7, func(seq uint64, q *native.SessionListRequest) native.SessionListResult {
				if saved = append(saved, shortTopics(q.Saved...)); len(saved) == 1 {
					return withoutTopic(changedList("l1", seq), gone...)
				}
				return withoutTopic(storedList("l1", seq), topicC)
			})
			if want := []string{"0s", "0s", "5s", "10s", "20s", "30s", "30s"}; !slices.Equal(goes, want) {
				t.Fatalf("the lists go after %v, want %v", goes, want)
			}
			if want := []string{"", shortTopics(gone...), "c", "c", "c", "c"}; !slices.Equal(saved, want) {
				t.Fatalf("the lists name %q as saved, want %q", saved, want)
			}
		})
	}
}

func TestFollows_FO12_AListOnlyForSavedGoesWithGrowingPauses(t *testing.T) {
	t.Parallel()
	names := func(n int) string { return fmt.Sprint("notifications.t", n) }
	takesOff := func(r *followRun, from uint64, status string, gone func(n int) string) listAnswers {
		n := 0
		return func(seq uint64, _ *native.SessionListRequest) native.SessionListResult {
			a := storedList("l1", from+seq)
			if n == 0 || status == native.SessionListStatusChanged {
				a.Status, a.ContextID = native.SessionListStatusChanged, r.f.context
			}
			a.List.TakenOff = map[string][]string{closedWord: {gone(n)}}
			n++
			return a
		}
	}
	for which, gone := range map[string]func(n int) string{
		"the same removal":          func(int) string { return topicC },
		"another removal each time": names,
		"two removals in turn":      func(n int) string { return names(n % 2) },
	} {
		for _, status := range []string{native.SessionListStatusStored, native.SessionListStatusChanged} {
			t.Run(status+" names "+which, func(t *testing.T) {
				t.Parallel()
				r := signedInWith(t, topicC)
				r.beats("l1", 12)
				want := []string{"0s", "0s", "5s", "10s", "20s", "30s", "30s"}
				if status == native.SessionListStatusChanged {
					want = slices.Insert(want, 0, "0s")
				}
				if got := r.contends(len(want), takesOff(r, 0, status, gone)); !slices.Equal(got, want) {
					t.Fatalf("the list goes after %v, want %v", got, want)
				}
			})
		}
	}
	t.Run("stored adds the same topic again", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC)
		r.beats("l1", 12)
		got, want := r.contends(8, func(seq uint64, _ *native.SessionListRequest) native.SessionListResult {
			a := storedList("l1", seq, topicC)
			a.Added = []string{topicC}
			return a
		}), []string{"0s", "0s", "5s", "10s", "20s", "30s", "30s", "30s"}
		if !slices.Equal(got, want) {
			t.Fatalf("the list goes after %v, want %v", got, want)
		}
	})
	waits := func(t *testing.T) *followRun {
		t.Helper()
		r := signedInWith(t, topicC)
		r.beats("l1", 12)
		r.contends(4, takesOff(r, 0, native.SessionListStatusStored, names))
		a := storedList("l1", 60)
		a.List.TakenOff = map[string][]string{closedWord: {names(60)}}
		r.hears(a)
		r.f.next(r.now, false)
		r.saves()
		r.brings()
		return r
	}
	t.Run("a stored list without a removal ends the row", func(t *testing.T) {
		t.Parallel()
		r := waits(t)
		if after := r.waits(); after != 20*time.Second {
			t.Fatalf("the list goes after %s, want 20s", after)
		}
		r.hears(storedList("l1", 61))
		r.f.next(r.now, false)
		r.saves()
		r.brings()
		r.beats("l1", 90)
		if got, want := r.contends(4, takesOff(r, 100, native.SessionListStatusStored, names)), []string{"0s", "0s", "5s", "10s"}; !slices.Equal(got, want) {
			t.Fatalf("after the end of the row the list goes after %v, want %v", got, want)
		}
	})
	for name, run := range map[string]struct {
		comes func(r *followRun)
		goes  string
	}{
		"a follow":  {func(r *followRun) { r.wishes(topicA, false) }, "list add a, saved t60, on l1:60"},
		"an end":    {func(r *followRun) { r.wishes(topicA, true) }, "list remove a, saved t60, on l1:60"},
		"a sign-in": {func(r *followRun) { r.beats("l1", 60, wantsNames) }, "list start, on l1:60"},
	} {
		t.Run(name+" waits for no pause of the confirmations", func(t *testing.T) {
			t.Parallel()
			r := waits(t)
			run.comes(r)
			r.brings(run.goes)
		})
	}
	t.Run("a follow that was too long beside a confirmation goes before it", func(t *testing.T) {
		t.Parallel()
		r := waits(t)
		r.wishes(topicA, false)
		r.brings("list add a, saved t60, on l1:60")
		r.isRefused(native.SessionCallRefusalListTooLarge, 0)
		r.brings("list add a, on l1:60")
	})
	t.Run("the parts of confirmations that were too long go at once", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicA, topicB, topicC)
		r.beats("l1", 11, namesGone(topicA, topicB, topicC))
		r.f.next(r.now, false)
		r.saves()
		r.brings("list saved a b c, on l1:11")
		r.isRefused(native.SessionCallRefusalListTooLarge, 0)
		r.brings("list saved a, on l1:11")
		r.hears(withoutTopic(storedList("l1", 12), topicB, topicC))
		r.brings("save l1:12 []", "list saved b, on l1:12")
		r.saves()
		r.hears(withoutTopic(storedList("l1", 13), topicB, topicC))
		r.brings("save l1:13 []")
		r.saves()
		if after := r.waits(); after != 5*time.Second {
			t.Fatalf("after b is named once more the list goes after %s, want 5s", after)
		}
	})
	t.Run("removals one after the other are confirmed at once", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicA, topicB, topicC)
		seq := uint64(11)
		for _, topic := range []string{topicA, topicB, topicC} {
			r.beats("l1", seq, namesGone(topic))
			r.f.next(r.now, false)
			r.saves()
			r.brings(fmt.Sprintf("list saved %s, on l1:%d", shortTopics(topic), seq))
			seq++
			r.hears(storedList("l1", seq))
			r.f.next(r.now, false)
			r.saves()
			r.brings()
		}
	})
	t.Run("a sign-in waits out the pause after a changed", func(t *testing.T) {
		t.Parallel()
		r := signedInWith(t, topicC, topicB)
		r.beats("l1", 11, namesGone(topicB))
		overtaken := func(seq uint64, _ *native.SessionListRequest) native.SessionListResult {
			return withoutTopic(changedList("l1", seq, topicC), topicB)
		}
		r.contends(3, overtaken)
		r.hears(overtaken(23, nil))
		r.f.next(r.now, false)
		r.saves()
		r.beats("l1", 23, wantsNames)
		if after := r.waits(); after != 10*time.Second {
			t.Fatalf("the sign-in goes after %s, want 10s", after)
		}
	})
	t.Run("the pause goes on over a new connection", func(t *testing.T) {
		t.Parallel()
		r := waits(t)
		r.f.disconnect()
		r.f.connect(false, r.now)
		if after := r.waits(); after != 20*time.Second {
			t.Fatalf("the list goes after %s, want 20s", after)
		}
	})
	for name, answer := range map[string]native.SessionListResult{"no_list": noList(), "changed under another log": changedList("l2", 5)} {
		t.Run("another list names the removal between two calls that hear "+name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.beats("l1", 12)
			n := 0
			got := r.contends(9, func(seq uint64, q *native.SessionListRequest) native.SessionListResult {
				if len(q.Saved) > 0 {
					return answer
				}
				n++
				a := storedList("l1", seq)
				a.List.TakenOff = map[string][]string{closedWord: {names(n)}}
				return a
			})
			if want := []string{"0s", "0s", "0s", "0s", "0s", "5s", "0s", "10s", "0s"}; !slices.Equal(got, want) {
				t.Fatalf("the lists go after %v, want %v", got, want)
			}
		})
	}
}

func TestFollows_FO24_ARefusalThatIsNoneOfAListsWaitsForTheHeartbeat(t *testing.T) {
	t.Parallel()
	for _, code := range append(native.SessionCallRefusals(), "moved_away") {
		if code == native.SessionCallRefusalUnavailable || code == native.SessionCallRefusalListTooLarge {
			continue
		}
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.wishes(topicA, false)
			r.brings("list add a, on l1:11")
			r.isRefused(code, 0)
			r.brings("refused: " + code)
			r.now = r.now.Add(time.Minute)
			r.brings()
			r.f.freed(r.now)
			r.brings("list add a, on l1:11")
		})
	}
}

func TestFollows_LO9_BadRequestToAGivenUpSignInEndsItsOwnTryAlone(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 11, wantsNames)
	r.brings("list start, on l1:11")
	first := r.f.call.number
	r.now = r.now.Add(10 * time.Second)
	r.brings("list start, on l1:11")
	r.beats("l2", 5)
	r.isRefusedOf(r.f.call.number, native.SessionCallRefusalBadRequest, 0)
	r.brings()
	r.ends()
	r.brings()
	r.hearsOf(first, storedList("l1", 12, topicC))
	r.brings("list end l1:12")
}

func TestFollows_FO24_ThePartsOfAListThatWasTooLongShareTheirPauses(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.wishes(topicB, false)
	r.brings("list add a b, on l1:11")
	r.isRefused(native.SessionCallRefusalListTooLarge, 0)
	n := 0
	got := r.contends(6, func(seq uint64, q *native.SessionListRequest) native.SessionListResult {
		if n++; n == 2 {
			return storedList("l1", seq, append(q.Add, topicC)...)
		}
		return changedList("l1", seq, topicC)
	})
	if want := []string{"0s", "0s", "0s", "5s", "10s", "20s"}; !slices.Equal(got, want) {
		t.Fatalf("the first part is stored after one changed, and the lists go after %v, want %v", got, want)
	}
}

func TestFollows_FO12_ATopicThatAWaitingSaveTellsAsOnIsToldAsGoneInAnotherStay(t *testing.T) {
	t.Parallel()
	const off, on, gone = "off c private_project", "save l1:13 [c]", "off c changed_elsewhere"
	for name, run := range map[string]struct {
		saved int
		gap   *native.SessionMailPageGap
		want  []string
	}{
		"its save has begun":                       {1, nil, []string{off, on, gone}},
		"its save waits, and the word is taken":    {0, nil, []string{off, ""}},
		"its save waits, and stands by itself too": {0, &native.SessionMailPageGap{GapID: callID(99), Kind: "lost", Session: me, Since: 17}, []string{off, on, gone}},
	} {
		for _, stay := range []uint64{0, 7} {
			for word, follows := range map[string]func(r *followRun){
				"no word":              func(*followRun) {},
				"a follow with a mark": func(r *followRun) { r.follows(topicC, true) },
				"a new follow":         func(r *followRun) { r.follows(topicC, false) },
			} {
				t.Run(fmt.Sprintf("%s, stay %d, %s", name, stay, word), func(t *testing.T) {
					t.Parallel()
					r := signedInWith(t, topicC)
					var told []string
					saves := func(n int) {
						for range n {
							if due := r.f.next(r.now, false); due.news != nil {
								told = append(told, saveText(due.news))
							}
							r.saves()
						}
						if due := r.f.next(r.now, false); due.news != nil {
							told = append(told, saveText(due.news))
						}
					}
					r.beats("l1", 11, wantsNames)
					r.brings("list start, on l1:11")
					r.hears(withoutTopic(changedList("l1", 12), topicC))
					r.brings("save l1:12 [], "+cGone, "list start, on l1:12")
					told = append(told, cGone)
					a := changedList("l1", 13, topicC)
					a.Gap = run.gap
					r.hears(a)
					for range run.saved {
						r.saves()
						told = append(told, saveText(r.f.next(r.now, false).news))
					}
					follows(r)
					for range 4 {
						if r.f.call.number != 0 {
							break
						}
						r.now = r.f.wake(r.now)
						r.f.next(r.now, false)
					}
					a = changedList("l1", 14)
					a.List.CameBy = stay
					r.hears(a)
					saves(0)
					for range 4 {
						if len(r.f.news) == 0 {
							break
						}
						r.saves()
						saves(0)
					}
					if len(told) != len(run.want) {
						t.Fatalf("the host hears %q, want %q", told, run.want)
					}
					for i, want := range run.want {
						if !strings.Contains(told[i], want) || want == "" && strings.Contains(told[i], " c ") {
							t.Fatalf("the host hears %q, want %q", told, run.want)
						}
					}
				})
			}
		}
	}
}

func TestFollows_FO17_AWholeListSettlesTheWaitingFollowThatItNames(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicB)
	followed := fmt.Sprintf("followed c #%d", r.follows(topicC, true))
	r.brings("list add c, on l1:11")
	r.hears(inLater(storedList("l1", 12, topicB), topicC))
	r.brings("save l1:12 [b]")
	r.saves()
	r.beats("l1", 12, wantsNames)
	r.brings("list start, on l1:12")
	r.hears(noList())
	r.brings("save marked")
	r.saves()
	r.brings("list start, whole [b c], on l1:12")
	r.hears(storedList("l1", 13, topicB, topicC))
	r.brings("save l1:13 [b c], " + followed)
	r.saves()
	r.now = r.now.Add(time.Minute)
	r.brings()
}

func TestFollows_FO17_AWholeListNamesNoTopicWhoseRemovalIsBeingTold(t *testing.T) {
	t.Parallel()
	r := sendsWhole(t, topicB)
	r.hears(storedList("l1", 12, topicB))
	r.brings("save l1:12 [b]")
	r.saves()
	number := r.follows(topicC, true)
	r.brings("list add c, on l1:12")
	r.hears(inLater(storedList("l1", 13, topicB), topicC))
	r.brings("save l1:13 [b]")
	r.saves()
	r.beats("l1", 13, namesGone(topicC))
	r.brings(fmt.Sprintf("save l1:13 [b], %s, removed c #%d", cGone, number))
	r.beats("l1", 13, wantsNames)
	r.brings("list start, on l1:13")
	r.hears(noList())
	r.brings("list start, whole [b], on l1:13")
}

func TestFollows_FO17_AWholeListNamesATopicInLaterThatAnotherProgramFollows(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicB)
	number := r.follows(topicC, false)
	r.brings("list add c, on l1:11")
	r.hears(inLater(storedList("l1", 12, topicB), topicC))
	r.brings("save l1:12 [b]")
	r.saves()
	r.beats("l1", 13)
	r.brings("list on l1:12")
	r.hears(changedList("l1", 13, topicB, topicC))
	r.f.next(r.now, false)
	r.saves()
	r.beats("l2", 0)
	r.brings("list start")
	r.hears(noList())
	r.brings("save marked")
	r.saves()
	r.brings("asks the host")
	r.f.hostList([]followChange{{topic: topicC, number: number, since: r.now}, hostChange(topicB, false, 41)}, true, r.now)
	r.brings("list start, whole [b c]")
}

func TestFollows_FO7_AFollowThatIsTooLongBesideAWaitingConfirmationGoesAgainAfterIt(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC, topicB)
	r.beats("l1", 11, namesGone(topicC))
	r.f.next(r.now, false)
	r.saves()
	r.brings("list saved c, on l1:11")
	r.hears(withoutTopic(storedList("l1", 12), topicB))
	r.f.next(r.now, false)
	r.saves()
	r.brings()
	followed := r.wishes(topicA, false)
	for _, list := range []string{"list add a, saved b, on l1:12", "list add a, on l1:12"} {
		r.brings(list)
		r.isRefused(native.SessionCallRefusalListTooLarge, 0)
	}
	r.brings()
	r.now = r.now.Add(5 * time.Second)
	r.brings("list saved b, on l1:12")
	r.hears(storedList("l1", 13))
	r.brings("save l1:13 []", "list add a, on l1:13")
	r.saves()
	r.hears(storedList("l1", 14, topicA))
	r.brings("save l1:14 [a], " + followed)
}

func TestFollows_FO24_AWishThatWasNoPartOfASplitListHasItsOwnFirstChanged(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.wishes(topicB, false)
	r.brings("list add a b, on l1:11")
	r.isRefused(native.SessionCallRefusalListTooLarge, 0)
	r.brings("list add a, on l1:11")
	r.hears(storedList("l1", 12, topicC, topicA))
	goes := func(list string) {
		t.Helper()
		if due := r.f.next(r.now, false); due.news != nil {
			r.saves()
		} else {
			t.Fatal("the host has nothing to save")
		}
		if n := r.f.call.number; n == 0 {
			r.brings(list)
		} else if sent := r.f.sent.request; !slices.Equal(append(sent.Add, sent.Remove...), []string{list}) {
			t.Fatalf("%+v goes, want %s alone", sent, list)
		}
	}
	goes(topicB)
	r.wishes(topicD, false)
	r.hears(changedList("l1", 13, topicC, topicA))
	goes(topicB)
	r.hears(storedList("l1", 14, topicC, topicA, topicB))
	goes(topicD)
	r.hears(changedList("l1", 15, topicC, topicA, topicB))
	goes(topicD)
}

func TestFollows_FO24_ThePartsOfASplitListShareAPauseOnceOneWasOvertaken(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		answers string
		goes    []string
	}{
		"nothing between them":                 {"s", []string{": 5s", "a: 0s", "a: 0s", "a: 5s"}},
		"a sign-in between them was overtaken": {"cs", []string{": 5s", ": 0s", "a: 0s", "a: 0s", "a: 5s"}},
		"it was overtaken five times":          {"cccccs", []string{": 5s", ": 0s", ": 5s", ": 10s", ": 20s", ": 30s", "a: 0s", "a: 0s", "a: 5s"}},
		"a part was overtaken":                 {"sccs", []string{": 5s", "a: 0s", "a: 0s", "a: 5s", "b: 0s", "b: 10s", "b: 20s"}},
		"a sign-in was, and then a part":       {"ccscs", []string{": 5s", ": 0s", ": 5s", "a: 0s", "a: 0s", "b: 0s", "b: 5s", "b: 10s"}},
		"no part was, up to the last":          {"ccss", []string{": 5s", ": 0s", ": 5s", "a: 0s", "b: 0s", "b: 0s", "b: 5s"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, topicC)
			r.wishes(topicC, true)
			r.wishes(topicA, false)
			r.wishes(topicB, false)
			r.brings("list add a b, remove c, on l1:11")
			r.isRefused(native.SessionCallRefusalListTooLarge, 0)
			r.brings("list remove c, on l1:11")
			r.f.mailHasNoList(r.now)
			r.hears(storedList("l1", 12))
			var topics, parts []string
			goes := r.contends(len(run.goes), func(seq uint64, q *native.SessionListRequest) native.SessionListResult {
				parts = append(parts, shortTopics(q.Add...))
				if n := len(parts); n > len(run.answers) || run.answers[n-1] == 'c' {
					return changedList("l1", seq, topics...)
				}
				topics = append(topics, q.Add...)
				return storedList("l1", seq, topics...)
			})
			parts = append(parts, shortTopics(r.f.sent.request.Add...))
			for i := range goes {
				goes[i] = parts[i] + ": " + goes[i]
			}
			if !slices.Equal(goes, run.goes) {
				t.Fatalf("%q go, want %q", goes, run.goes)
			}
		})
	}
}

func TestFollows_FO24_AConfirmationIsAPartOfItsSplitListToo(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.beats("l1", 11, namesGone(topicC))
	r.brings("save l1:11 [], off c " + closedWord)
	r.saves()
	r.wishes(topicA, false)
	r.wishes(topicB, false)
	r.brings("list add a b, saved c, on l1:11")
	r.isRefused(native.SessionCallRefusalListTooLarge, 0)
	var lists []string
	goes := r.contends(6, func(seq uint64, q *native.SessionListRequest) native.SessionListResult {
		switch lists = append(lists, shortTopics(append(q.Add, q.Saved...)...)); {
		case len(lists) < 3:
			return withoutTopic(changedList("l1", seq), topicC)
		case len(lists) == 3:
			return storedList("l1", seq)
		}
		return changedList("l1", seq)
	})
	if want := []string{"0s", "0s", "5s", "0s", "10s", "20s"}; !slices.Equal(goes, want) || !slices.Equal(lists, []string{"c", "c", "c", "a", "a"}) {
		t.Fatalf("%q go after %v, want c three times and then a, after %v", lists, goes, want)
	}
}

func TestFollows_FO24_WhatTheHostGivesBackForASplitListSharesItsPauses(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	r.wishes(topicA, false)
	r.wishes(topicB, false)
	r.brings("list add a b, on l1:11")
	r.isRefused(native.SessionCallRefusalListTooLarge, 0)
	var goes, topics []string
	got := r.contends(6, func(seq uint64, q *native.SessionListRequest) native.SessionListResult {
		goes = append(goes, shortTopics(q.Add...))
		switch len(goes) {
		case 1:
			return changedList("l1", 5)
		case 2, 3:
			topics = append(topics, q.Add...)
			return storedList("l1", seq, topics...)
		}
		return changedList("l1", seq, topics...)
	})
	if want := []string{"0s", "0s", "0s", "0s", "5s", "10s"}; !slices.Equal(got, want) || !slices.Equal(goes, []string{"a", "a", "b", "c", "c"}) {
		t.Fatalf("%q go after %v, want a, a, b, c, c after %v", goes, got, want)
	}
}

func TestFollows_FO24_AConfirmedTopicThatTheHostGivesBackKeepsThePauses(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		host  []string
		lists []string
		goes  []string
	}{
		"each follow is overtaken once and then too long": {
			[]string{topicB, topicC},
			[]string{"saved b", "b c", "b", "b", "saved b", "b", "b", "saved b", "b"},
			[]string{"0s", "0s", "0s", "5s", "0s", "10s", "20s", "0s", "30s", "30s"},
		},
		"each follow is too long, the confirmed one last": {
			[]string{topicC, topicB},
			[]string{"saved b", "c b", "c", "b", "saved b", "c b", "c", "b", "saved b", "c b"},
			[]string{"0s", "0s", "0s", "0s", "0s", "5s", "0s", "0s", "0s", "10s", "0s"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := runsWith(t, savedList(10, topicC))
			r.brings("list start, on l1:10")
			a := storedList("l1", 11, topicC, topicB)
			a.Added = []string{topicB}
			r.hears(a)
			r.brings("save l1:11 [c b], on b move")
			r.saves()
			var lists []string
			low, alone := uint64(11), 0
			goes := r.contendsWith(run.host, len(run.goes), func(_ uint64, q *native.SessionListRequest) native.SessionListResult {
				if len(q.Saved) > 0 {
					lists = append(lists, "saved "+shortTopics(q.Saved...))
					low--
					return changedList("l1", low, topicB)
				}
				lists = append(lists, shortTopics(q.Add...))
				if len(q.Add) == 1 {
					alone++
				}
				if run.host[0] == topicC || len(q.Add) > 1 || alone%2 == 0 {
					return native.SessionListResult{}
				}
				return changedList("l1", 11, topicB, topicC)
			})
			if !slices.Equal(goes, run.goes) || !slices.Equal(lists, run.lists) {
				t.Fatalf("%q go after %v, want %q after %v", lists, goes, run.lists, run.goes)
			}
		})
	}
}

func (r *followRun) nextList(told *[]string) *native.SessionListRequest {
	r.Helper()
	for range 6 {
		due := r.f.next(r.now, false)
		if due.news != nil {
			*told = append(*told, saveText(due.news))
			r.saves()
		}
		if due.list != nil || due.news == nil {
			return due.list
		}
	}
	r.Fatal("the saves have no end")
	return nil
}

func TestFollows_FO17_AWholeListAnswersNoFollowWhoseTopicHasLeftIt(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	var told []string
	r.wishes(topicB, false)
	r.nextList(&told)
	r.hears(noList())
	if q := r.nextList(&told); q == nil || !slices.Equal(q.Add, []string{topicC}) {
		t.Fatalf("%+v goes, want the whole list with C", q)
	}
	r.wishes(topicC, true)
	followed := r.wishes(topicC, false)
	a := inLater(storedList("l1", 12), topicC)
	a.Later.RetryAfterMs = 60000
	r.hears(a)
	r.nextList(&told)
	r.hears(noList())
	if q := r.nextList(&told); q == nil || !q.Whole || !slices.Contains(q.Add, topicC) {
		t.Fatalf("%+v goes, want the whole list with C once more", q)
	}
	r.isRefused(native.SessionCallRefusalUnavailable, 20000)
	r.f.disconnect()
	r.f.connect(false, r.now)
	r.beats("l1", 9, namesGone(topicC))
	r.nextList(&told)
	r.now = r.now.Add(20 * time.Second)
	if q := r.nextList(&told); q == nil || !q.Whole || slices.Contains(q.Add, topicC) {
		t.Fatalf("%+v goes, want the whole list without C, which was taken off", q)
	}
	r.hears(storedList("l1", 13))
	r.nextList(&told)
	if strings.Contains(strings.Join(told, "; "), followed) || r.f.pending(topicC) == nil {
		t.Fatalf("the host hears %q, and C has gone out in no list since: want no %q, and the follow still open", told, followed)
	}
}

func TestFollows_FO4_NotKnownSignsInWithAnEmptyListAlsoWithAMarkedFollow(t *testing.T) {
	t.Parallel()
	r := runsWith(t, followRecord{})
	r.follows(topicC, true)
	var told []string
	r.nextList(&told)
	r.hears(noList())
	for range 6 {
		due := r.f.next(r.now, false)
		if due.news != nil {
			r.saves()
		}
		if due.asksHost {
			r.f.hostList(nil, false, r.now)
		}
		if due.list != nil {
			break
		}
	}
	if q := r.f.sent.request; !q.Whole || len(q.Add) != 0 {
		t.Fatalf("after \"not known\" %+v goes, want an empty whole list", q)
	}
}

func TestFollows_FO24_AWishThatIsRefusedForGoodLeavesNoPause(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	var told []string
	tooLong := func() { r.isRefused(native.SessionCallRefusalListTooLarge, 0) }
	goes := func(topics ...string) {
		t.Helper()
		if q := r.nextList(&told); q == nil || !slices.Equal(q.Add, topics) {
			t.Fatalf("%+v goes, want %q at once", q, topics)
		}
	}
	r.wishes(topicA, false)
	r.wishes(topicB, false)
	goes(topicA, topicB)
	tooLong()
	goes(topicA)
	tooLong()
	goes(topicB)
	r.wishes(topicD, false)
	r.hears(changedList("l1", 12, topicC))
	goes(topicB)
	tooLong()
	goes(topicD)
	r.hears(changedList("l1", 13, topicC))
	goes(topicD)
}

func TestFollows_MV2_ATopicThatAJoinedSaveTellsAsOnHearsNoSecondWord(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		saved []string
		want  []string
	}{
		"the host had it":     {[]string{topicC, topicD}, []string{"save l1:15 [d b a c], on c changed_elsewhere", "save l1:16 [d b a c]"}},
		"the host had it not": {[]string{topicD}, []string{"save l1:15 [d b a c]", "save l1:16 [d b a c], on c move"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := signedInWith(t, run.saved...)
			r.wishes(topicA, false)
			r.f.next(r.now, false)
			r.hears(storedList("l1", 12, append(slices.Clone(run.saved), topicA)...))
			r.wishes(topicB, false)
			r.f.next(r.now, false)
			r.hears(changedList("l1", 13, topicD, topicA))
			r.f.next(r.now, false)
			a := changedList("l1", 15, topicD, topicB, topicA, topicC)
			a.List.CameBy = 7
			r.hears(a)
			r.saves()
			var told []string
			r.nextList(&told)
			r.beats("l1", 15, wantsNames)
			r.now = r.now.Add(5 * time.Second)
			if q := r.nextList(&told); q == nil || !q.Start {
				t.Fatalf("%+v goes, want a sign-in", q)
			}
			a = storedList("l1", 16, topicD, topicB, topicA, topicC)
			a.List.CameBy, a.Added, a.PathChangeSaved = 7, []string{topicC}, "7.l1"
			r.hears(a)
			r.nextList(&told)
			if !slices.Equal(told, run.want) {
				t.Fatalf("the host hears %q, want %q", told, run.want)
			}
		})
	}
}

func TestFollows_FO12_AJoinedSaveTellsATopicAsOnAndAListOfAnotherStayLacksIt(t *testing.T) {
	t.Parallel()
	const topicX, topicY = "notifications.x", "notifications.y"
	r := signedInWith(t, topicC, topicB)
	r.beats("l1", 11, wantsNames)
	r.brings("list start, on l1:11")
	r.hears(storedList("l1", 11, topicC, topicB))
	r.brings("save l1:11 [c b]")
	r.wishes(topicX, false)
	r.brings("list add x, on l1:11")
	r.hears(changedList("l1", 12, topicB))
	r.brings("list add x, on l1:12")
	r.hears(withoutTopic(changedList("l1", 14, topicC), topicB))
	r.brings()
	r.wishes(topicC, false)
	r.now = r.now.Add(5 * time.Second)
	r.brings("list add x c, on l1:14")
	r.hears(withoutTopic(storedList("l1", 15, topicC, topicX), topicB))
	r.wishes(topicY, false)
	r.brings("list add y, on l1:15")
	a := changedList("l1", 20, topicB, topicX)
	a.List.CameBy = 7
	r.hears(a)
	r.saves()
	var told []string
	for range 4 {
		r.nextList(&told)
	}
	if len(told) != 2 || !strings.Contains(told[0], "on c changed_elsewhere") || !strings.Contains(told[1], "off c changed_elsewhere") {
		t.Fatalf("the host hears %q, want C as on, and then as gone, since the list of the new stay lacks it", told)
	}
}

func TestFollows_FO6_AFollowWithoutTheMarkProvesNoFollowBeforeIt(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		says     func(r *followRun)
		isBack   bool
		answered string
	}{
		"the marked follow waits alone":  {func(*followRun) {}, true, "followed c #38"},
		"it is said again with the mark": {func(r *followRun) { r.follows(topicC, true) }, true, "followed c #38, followed c #39"},
		"a follow without it comes":      {func(r *followRun) { r.follows(topicC, false) }, false, "followed c #38, followed c #39"},
		"two follows without it come":    {func(r *followRun) { r.follows(topicC, false); r.follows(topicC, false) }, false, "followed c #38, followed c #39, followed c #40"},
		"an end waits between them":      {func(r *followRun) { r.wishes(topicC, true); r.follows(topicC, false) }, true, "followed c #38, ended c #39, followed c #40"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := runsWith(t, followRecord{})
			r.brings("list start")
			r.hears(noList())
			r.brings("save marked")
			r.saves()
			r.brings("asks the host")
			r.f.hostList([]followChange{hostChangeMarked(topicC, 38)}, true, r.now)
			r.brings("list start, whole [c]")
			run.says(r)
			r.hears(changedList("l1", 20, topicB))
			if run.isBack {
				r.brings("save l1:20 [b], on c changed_elsewhere")
				r.saves()
				r.brings("list start, on l1:20")
			} else {
				r.brings("save l1:20 [b]", "list start, on l1:20")
				r.saves()
			}
			r.hears(storedList("l1", 21, topicB))
			r.brings("save l1:21 [b]", "list add c, on l1:21")
			r.saves()
			r.hears(storedList("l1", 22, topicB, topicC))
			r.brings("save l1:22 [b c], " + run.answered)
		})
	}
}

func TestFollows_FO6_AnEndThatComesAfterTheHostsNamesGoesOutBehindThem(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		isWaiting, isNamed, endsFirst bool
		want                          []string
	}{
		"no follow of the topic waits": {want: []string{
			"list start, whole [b], since the move 9, on l1:10", "save l1:20 [b], followed b #40",
			"list remove c, on l1:20", "save l1:21 [b], ended c #41",
		}},
		"its follow waits": {isWaiting: true, want: []string{
			"list start, whole [b c], since the move 9, on l1:10", "save l1:20 [b c], followed b #40",
			"list remove c, on l1:20", "save l1:21 [b], followed c #30, ended c #41",
		}},
		"its follow waits, and the host had named it": {isWaiting: true, isNamed: true, want: []string{
			"list start, whole [b c], since the move 9, on l1:10", "save l1:20 [b c], followed b #40",
			"list remove c, on l1:20", "save l1:21 [b], followed c #30, ended c #41",
		}},
		"its follow waits, and the end comes before the names": {isWaiting: true, endsFirst: true, want: []string{
			"list start, whole [b], since the move 9, on l1:10", "save l1:20 [b], followed b #40",
			"list remove c, on l1:20", "save l1:21 [b], followed c #30, ended c #41",
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var waits []followChange
			if run.isWaiting {
				waits = []followChange{hostChangeMarked(topicC, 30)}
			}
			saved := savedList(10, topicB, topicC)
			saved.cameBy = 5
			r := runsOver(t, saved, waits...)
			r.brings("list start, on l1:10")
			stay := uint64(9)
			if run.isNamed {
				stay = 7
			}
			r.hears(noListIn(stay))
			r.brings("save marked")
			r.keeps()
			r.brings("asks the host")
			if run.isNamed {
				r.names(hostChangeMarked(topicB, 40))
				r.brings("list start, whole [c b], since the move 7, on l1:10")
				r.hears(noListIn(9))
				r.brings("asks the host")
			}
			r.f.numbers = 40
			b := hostChangeMarked(topicB, 40)
			r.hostSaves(b)
			if run.endsFirst {
				r.agent(topicC, true, false)
			}
			r.f.hostList([]followChange{b}, true, r.now)
			if !run.endsFirst {
				r.agent(topicC, true, false)
			}
			var got []string
			topics, seq := []string{}, uint64(20)
			for range 8 {
				due := r.f.next(r.now, false)
				if due.news != nil {
					got = append(got, saveText(due.news))
					r.keeps()
				}
				if l := due.list; l != nil {
					var w followWorld
					w.notes(*l)
					got = append(got, "list "+w.calls[0])
					topics = slices.DeleteFunc(append(topics, l.Add...), func(t string) bool { return slices.Contains(l.Remove, t) })
					r.hears(inStay(9, storedList("l1", seq, topics...)))
					seq++
				}
			}
			if !slices.Equal(got, run.want) || len(r.waits) != 0 {
				t.Fatalf("now comes\n%q, want\n%q, and %+v waits in the end", got, run.want, r.waits)
			}
			r.starts()
			r.brings("list start, on l1:21")
		})
	}
}

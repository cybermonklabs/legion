package nativeclient

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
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
			n := r.f.next(r.now).news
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
					if due := r.f.next(r.now); due.list != nil && slices.Contains(due.list.Add, topicC) {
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
			if n := r.f.next(r.now).news; n == nil || n.takenOff[topicC] != closedWord {
				t.Fatalf("the host is to save %+v, want the removal of c", n)
			}
			r.hears(withoutTopic(storedList("l1", 12, topicA), topicC))
			r.follows(topicB, false)
			r.brings(run.held)
			r.isRefused(native.SessionCallRefusalUnavailable, 1000)
			r.now = r.now.Add(2 * time.Second)
			r.saves()
			var w followWorld
			due := r.f.next(r.now)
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
					r.brings("save l1:12 [], " + cGone + ", followed c #" + fmt.Sprint(number))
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
					r.brings("save l1:11 [], " + cGone + ", followed c #" + fmt.Sprint(number))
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
		r.hears(changedList("l1", 13, topicC))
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
				if n := r.f.next(r.now).news; n == nil || n.takenOff[topicC] != closedWord || len(n.answered) != 0 {
					t.Fatalf("the host is to save %+v, want the removal of c alone", n)
				}
			}
			r.f.hostList([]followChange{hostChangeMarked(topicC, 40), hostChangeMarked(topicB, 41)}, true, r.now)
			if run.beats {
				r.saves()
				r.hasNoFollowOf(topicC)
			}
			n := r.f.next(r.now).news
			if n == nil || n.takenOn[topicC] != "" || n.takenOn[topicB] != changedElsewhere || n.takenOff[topicB] != "" || !run.beats && n.takenOff[topicC] != closedWord || run.beats && n.takenOff[topicC] != "" {
				t.Fatalf("the host is to save %+v, want b as restored, and c as removed once", n)
			}
			r.saves()
			due := r.f.next(r.now)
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

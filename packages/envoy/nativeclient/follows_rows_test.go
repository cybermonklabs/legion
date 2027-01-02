package nativeclient

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestFollows_FO32_ATopicThatWentAndCameBesideASaveIsToldOnceEachWay(t *testing.T) {
	t.Parallel()
	begins := func(t *testing.T) (r *followRun, goes func() *native.SessionListRequest, saves func(), told *[]string) {
		r, told = signedInWith(t, topicC), &[]string{}
		goes = func() *native.SessionListRequest {
			t.Helper()
			for range 50 {
				due := r.f.next(r.now, false)
				if due.news != nil {
					*told = append(*told, saveText(due.news))
				}
				if due.list != nil {
					return due.list
				}
				r.now = r.f.wake(r.now)
			}
			t.Fatalf("no list goes, after %q", *told)
			return nil
		}
		saves = func() {
			for range 10 {
				if due := r.f.next(r.now, true); due.news != nil {
					*told = append(*told, saveText(due.news))
				}
				if r.f.given {
					r.saves()
				}
			}
		}
		r.wishes(topicA, false)
		goes()
		r.hears(storedList("l1", 12, topicC, topicA))
		r.wishes(topicB, false)
		goes()
		if !r.f.given {
			t.Fatal("no save waits")
		}
		return r, goes, saves, told
	}
	hears := func(t *testing.T, told []string, off int) {
		t.Helper()
		all := strings.Join(told, "; ")
		if off == 0 && strings.Contains(all, "on c ") {
			t.Errorf("the host hears that C is on again, and it never heard that it was off: %q", told)
		}
		if n, followed := strings.Count(all, "off c "), strings.Count(all, "followed c "); n != off || followed != 1 {
			t.Errorf("the host hears %d times that C is off and %d times that it is followed, want %d and once: %q", n, followed, off, told)
		}
		if at := strings.Index(all, "followed c "); off == 1 && strings.Index(all, "off c ") > at {
			t.Errorf("the host hears that C is followed before it hears that it was off: %q", told)
		}
	}
	for _, isSlow := range []bool{true, false} {
		for _, isOut := range []bool{true, false} {
			t.Run(fmt.Sprintf("the save is slow %t, the end is out %t", isSlow, isOut), func(t *testing.T) {
				t.Parallel()
				r, goes, saves, told := begins(t)
				r.hears(changedList("l1", 13, topicA))
				goes()
				r.wishes(topicC, true)
				if isOut {
					r.now = r.now.Add(5 * time.Second)
					if q := goes(); !slices.Contains(q.Remove, topicC) {
						t.Fatalf("%+v goes, want the end of C in it", q)
					}
				}
				r.wishes(topicC, false)
				r.hears(changedList("l1", 14, topicA, topicC))
				if !isSlow {
					saves()
				}
				goes()
				r.hears(changedList("l1", 15, topicA))
				if isSlow {
					saves()
				}
				if q := goes(); !slices.Contains(q.Add, topicC) {
					t.Fatalf("%+v goes, want the follow of C in it", q)
				}
				saves()
				r.hears(storedList("l1", 16, topicA, topicB, topicC))
				saves()
				hears(t, *told, 1)
			})
		}
	}
	t.Run("only the own end has reached the service", func(t *testing.T) {
		t.Parallel()
		r, goes, saves, told := begins(t)
		r.hears(storedList("l1", 13, topicC, topicA, topicB))
		r.wishes(topicC, true)
		if q := goes(); !slices.Equal(q.Remove, []string{topicC}) {
			t.Fatalf("%+v goes, want the end of C", q)
		}
		r.wishes(topicC, false)
		r.now = r.now.Add(5 * time.Second)
		if q := goes(); !slices.Equal(q.Add, []string{topicC}) {
			t.Fatalf("%+v goes, want the follow of C", q)
		}
		r.hears(changedList("l1", 14, topicA, topicB))
		saves()
		goes()
		r.hears(storedList("l1", 15, topicA, topicB, topicC))
		saves()
		hears(t, *told, 0)
	})
}

func TestFollows_FO37_NewRightsGoOnWithThePausesOfThePassiveList(t *testing.T) {
	t.Parallel()
	r := signedInWith(t, topicC)
	theirs := func(seq uint64, _ *native.SessionListRequest) native.SessionListResult {
		a := changedList("l1", seq, topicC)
		a.ContextID = "theirs"
		return a
	}
	r.beats("l1", 12)
	if goes := r.contends(3, theirs); !slices.Equal(goes, []string{"0s", "0s", "5s"}) {
		t.Fatalf("the passive list goes after %v before another list has the own rights", goes)
	}
	ours := changedList("l1", 40, topicC)
	ours.ContextID = r.f.context
	r.hears(ours)
	r.f.disconnect()
	r.f.renewed("grown", r.now)
	r.f.connect(true, r.now)
	goes := r.contends(5, func(seq uint64, q *native.SessionListRequest) native.SessionListResult { return theirs(seq+40, q) })
	if goes[0] == "0s" {
		goes = goes[1:]
	}
	if !slices.Equal(goes, []string{"10s", "20s", "30s", "30s", "30s"}[:len(goes)]) {
		t.Fatalf("under the new rights the list goes after %v, want it at once or after the running pause, and then with pauses that grow on", goes)
	}
}

func TestFollows_LO6_EveryNameIsNamedAgainOnceTheRecordsAreRestored(t *testing.T) {
	t.Parallel()
	later, held := ReplacedSession{Session: sessionA, Answer: ReplacedLater}, ReplacedSession{Session: sessionD, Answer: ReplacedHeld, By: sessionE}
	r := replaces(t, isTaken(sessionB), later, held)
	r.brings("list start, on l1:10")
	r.hears(storedList("l1", 11, topicC))
	r.brings("save l1:11 [c]")
	r.saves()
	r.now = r.now.Add(5 * 24 * time.Hour)
	before := r.f.answers
	r.beats("l1", 11, wantsNames)
	r.brings("list start, on l1:11, replaces B A D")
	again := map[string]native.SessionReplaced{sessionB: wordAgain, sessionA: wordAgain, sessionD: wordAgain}
	for seq := uint64(12); seq < 15; seq++ {
		r.hears(says(storedList("l1", seq, topicC), again))
		r.brings("save l1:" + fmt.Sprint(seq) + " [c]")
		r.saves()
		r.beats("l1", seq)
		r.brings()
		r.now = r.now.Add(7 * time.Second)
		r.brings("list on l1:" + fmt.Sprint(seq) + ", replaces B A D")
	}
	r.hears(says(storedList("l1", 15, topicC), map[string]native.SessionReplaced{sessionB: wordTaken, sessionA: wordLater, sessionD: wordHeld}))
	r.brings("save l1:15 [c]")
	r.saves()
	r.beats("l1", 15, wantsNames, func(h *followBeat) { h.answers = before })
	r.brings()
	for range 20 {
		r.now = r.now.Add(90 * time.Second)
		r.beats("l1", 15)
		r.brings()
	}
}

package nativeclient

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func contends(r *followRun, context string, answer func(seq uint64, q *native.SessionListRequest) native.SessionListResult) string {
	var at []string
	seq, begun := uint64(20), r.now
	n, soon := 0, 0
	var last time.Time
	for r.now.Sub(begun) < 2*time.Minute {
		due := r.f.next(r.now)
		if due.asksHost {
			r.f.hostList([]followChange{hostChange(topicC, false, 400+seq)}, true, r.now)
		}
		if due.token {
			r.f.renewed(context, r.now)
		}
		if due.news != nil {
			r.f.isSaved(due.news.number, r.now)
		}
		if due.list != nil {
			var w followWorld
			w.notes(*due.list)
			if n++; !last.IsZero() && r.now.Sub(last) < time.Second {
				soon++
			}
			last = r.now
			if len(at) < 7 {
				at = append(at, fmt.Sprintf("%.2f %s", r.now.Sub(begun).Seconds(), w.calls[0]))
			}
			seq++
			a := answer(seq, due.list)
			if a.ContextID == "" {
				a.ContextID = context
			}
			r.now = r.now.Add(90 * time.Millisecond)
			r.hears(a)
			continue
		}
		r.now = r.now.Add(10 * time.Millisecond)
	}
	return fmt.Sprintf("%4d lists in 2 minutes, %4d within a second of the one before | %s", n, soon, strings.Join(at, "; "))
}

func TestContention(t *testing.T) {
	inBetween := func(logID string, topics ...string) func(uint64, *native.SessionListRequest) native.SessionListResult {
		return func(seq uint64, _ *native.SessionListRequest) native.SessionListResult { return changedList(logID, seq, topics...) }
	}
	none := func(seq uint64, q *native.SessionListRequest) native.SessionListResult { return noList() }
	for _, run := range []struct {
		name string
		play func(t *testing.T) string
	}{
		{"1 a follow of the agent", func(t *testing.T) string {
			r := signedInWith(t, topicC)
			r.wishes(topicA, false)
			return contends(r, "", inBetween("l1", topicC))
		}},
		{"2 an end of the agent", func(t *testing.T) string {
			r := signedInWith(t, topicC, topicA)
			r.wishes(topicA, true)
			return contends(r, "", inBetween("l1", topicC, topicA))
		}},
		{"3 a removal to name as saved", func(t *testing.T) string {
			r := signedInWith(t, topicC, topicA)
			r.beats("l1", 11, namesGone(topicA))
			return contends(r, "", func(seq uint64, _ *native.SessionListRequest) native.SessionListResult {
				return withoutTopic(changedList("l1", seq, topicC), topicA)
			})
		}},
		{"4 new rights, a new connection", func(t *testing.T) string {
			r := signedInWith(t, topicC)
			r.f.disconnect()
			r.f.renewed("ours", r.now)
			r.f.connect(true, r.now)
			return contends(r, "ours", inBetween("l1", topicC))
		}},
		{"5 a new token on the same connection", func(t *testing.T) string {
			r := signedInWith(t, topicC)
			r.f.renewed("ours", r.now)
			return contends(r, "ours", inBetween("l1", topicC))
		}},
		{"6 the other program's rights, nothing of our own", func(t *testing.T) string {
			r := signedInWith(t, topicC)
			r.f.renewed("ours", r.now)
			return contends(r, "ours", func(seq uint64, _ *native.SessionListRequest) native.SessionListResult {
				a := changedList("l1", seq, topicC)
				a.ContextID = "theirs"
				return a
			})
		}},
		{"7 the other program's rights, and a follow", func(t *testing.T) string {
			r := signedInWith(t, topicC)
			r.f.renewed("ours", r.now)
			r.wishes(topicA, false)
			return contends(r, "ours", func(seq uint64, _ *native.SessionListRequest) native.SessionListResult {
				a := changedList("l1", seq, topicC)
				a.ContextID = "theirs"
				return a
			})
		}},
		{"8 another log", func(t *testing.T) string {
			r := signedInWith(t, topicC)
			r.f.otherLog("l2")
			return contends(r, "", inBetween("l2", topicC))
		}},
		{"9 the names are wanted", func(t *testing.T) string {
			r := signedInWith(t, topicC)
			r.beats("l1", 11, wantsNames)
			return contends(r, "", inBetween("l1", topicC))
		}},
		{"10 the start of the program", func(t *testing.T) string {
			return contends(runsWith(t, savedList(10, topicC)), "", inBetween("l1", topicC))
		}},
		{"11 no list, then lists in between", func(t *testing.T) string {
			r := signedInWith(t, topicC)
			r.beats("l1", 0)
			first := true
			return contends(r, "", func(seq uint64, q *native.SessionListRequest) native.SessionListResult {
				if first {
					first = false
					return noList()
				}
				return changedList("l1", seq, topicC)
			})
		}},
		{"12 no list again and again", func(t *testing.T) string {
			r := signedInWith(t, topicC)
			r.beats("l1", 0)
			return contends(r, "", none)
		}},
		{"13 no list, in another stay each time", func(t *testing.T) string {
			r := signedInWith(t, topicC)
			r.beats("l1", 0)
			return contends(r, "", func(seq uint64, q *native.SessionListRequest) native.SessionListResult { return noListIn(seq) })
		}},
		{"14 a heartbeat names another number", func(t *testing.T) string {
			r := signedInWith(t, topicC)
			r.beats("l1", 15)
			return contends(r, "", inBetween("l1", topicC))
		}},
		{"15 lower lists in turn", func(t *testing.T) string {
			r := signedInWith(t, topicC)
			r.wishes(topicA, false)
			return contends(r, "", func(seq uint64, q *native.SessionListRequest) native.SessionListResult { return changedList("l1", 1000-seq, topicC) })
		}},
		{"16 another log each time", func(t *testing.T) string {
			r := signedInWith(t, topicC)
			r.f.otherLog("l2")
			return contends(r, "", func(seq uint64, q *native.SessionListRequest) native.SessionListResult { return changedList(fmt.Sprint("m", seq), seq, topicC) })
		}},
	} {
		t.Logf("%-50s %s", run.name, run.play(t))
	}
}

func TestReviewersTwo(t *testing.T) {
	for _, order := range strings.Split(os.Getenv("ORDERS"), "|") {
		w := playsFollows(strings.Split(order, "; "))
		t.Logf("%q; the host heard %q", w.wrong, w.heard)
	}
}

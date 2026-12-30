package nativeclient

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestPairs(t *testing.T) {
	for _, second := range []uint64{0, 7} {
		r := behindASlowSave(t, topicB, topicC)
		r.wishes(topicD, false)
		r.f.next(r.now)
		r.hears(changedList("l1", 13, topicB))
		r.f.next(r.now)
		a := changedIn(second, 14, topicB, topicC)
		a.List.LogID = "l1"
		r.hears(a)
		r.saves()
		for range 6 {
			r.now = r.now.Add(10 * time.Second)
			due := r.f.next(r.now)
			if due.news != nil {
				t.Logf("stay %d: %s; without a word %v", second, saveText(due.news), due.news.list.untold)
				r.saves()
			}
			if due.list != nil {
				b := storedIn(second, 15, topicB, topicC, topicD)
				b.Added = []string{topicC}
				r.hears(b)
			}
		}
	}
}

func storedIn(cameBy, seq uint64, topics ...string) (a native.SessionListResult) {
	a = changedIn(cameBy, seq, topics...)
	a.List.LogID, a.Status = "l1", native.SessionListStatusStored
	return a
}

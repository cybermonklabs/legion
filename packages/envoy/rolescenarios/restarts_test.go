package rolescenarios

import (
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// arrivals are, by each message's own id, the numbers under which the holder found it among its role's mail. A copy can
// be read again under its number until its receipt has come through. A second number is a second arrival.
type arrivals struct {
	mu sync.Mutex
	at map[string]map[uint64]bool
}

func (s *arrivals) readBy(holder *agent) bool {
	page := holder.triesToRead(0)
	s.mu.Lock()
	for _, one := range page.Copies {
		id := textOf(holder.r.t, one.Body)
		if s.at[id] == nil {
			s.at[id] = map[uint64]bool{}
		}
		s.at[id][one.Seq] = true
	}
	s.mu.Unlock()
	for _, one := range page.Copies {
		holder.triesToConfirm(one)
	}
	return page.Result == native.RoleCatchupResultPage
}

// keepsSending sends one message after another for the reviewer, each under its id until it is kept, and then once more
// under that id, as a sender does that never got the answer.
func (c *contest) keepsSending(r *rig, by *caller) {
	c.goes(func(n int) {
		id := fmt.Sprintf("%s-%04d", by.kind, n)
		for range 2 {
			if got := r.send(by, reviewer, id, id); got.Outcome != rolelease.SendDelivered && got.Outcome != rolelease.SendStored {
				c.s.t.Errorf("the sender of %s hears %+v", id, got)
			}
			c.served.Add(1)
		}
		c.keeps(c.kept, id)
	})
}

func TestEachServerOfBothSetsRestarts(t *testing.T) {
	t.Parallel()
	s := newTwoSets(t)
	c := &contest{s: s, holder: s.onNative.agent("ses_holder").holds(), kept: map[string]bool{}}
	arrived := &arrivals{at: map[string]map[uint64]bool{}}
	c.goes(func(int) {
		if arrived.readBy(c.holder) {
			c.served.Add(1)
		}
	})
	c.keepsSending(s.onLog, s.onLog.daemon)
	c.keepsSending(s.onNative, s.onNative.agent("ses_sender").by)
	c.goesOn("before the first restart")
	restartsEach := func(of string, r *rig) {
		for i, one := range r.cluster.Servers {
			one.Stop(t)
			one.Start(t)
			r.cluster.AwaitReady(t)
			c.goesOn(fmt.Sprintf("after the restart of number %d of %s", i+1, of))
		}
	}
	restartsEach("today's servers", s.onLog)
	restartsEach("the new servers", s.onNative)

	c.over.Store(true)
	c.loops.Wait()
	sent := slices.Sorted(maps.Keys(c.kept))
	testwait.Until(t, "each message that was kept to reach the holder", func() ([]string, bool) {
		arrived.readBy(c.holder)
		missing := slices.DeleteFunc(slices.Clone(sent), func(id string) bool { return len(arrived.at[id]) != 0 })
		return missing, len(missing) == 0
	})
	for id, numbers := range arrived.at {
		if len(numbers) != 1 {
			t.Errorf("%s reached the holder %d times", id, len(numbers))
		}
	}
	if got := c.holder.triesToClaim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld || got.HolderEpoch != c.holder.epoch {
		t.Errorf("the holder, whose epoch is %d, claims its role again and hears %+v", c.holder.epoch, got)
	}
	t.Logf("each of %d messages reached the holder once", len(sent))
}

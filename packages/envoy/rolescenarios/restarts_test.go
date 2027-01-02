package rolescenarios

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

// storings are, by each message's own id, the numbers under which the holder found it in the stream of its role. Only a
// receipt of the holder takes a message out of that stream, so they are all that were ever stored.
type storings struct {
	mu sync.Mutex
	at map[string]map[uint64]bool
}

func (s *storings) readBy(holder *agent) bool {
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

func (s *storings) other(than int, ids ...string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(ids, func(id string) bool { return len(s.at[id]) == than })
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
	stored := &storings{at: map[string]map[uint64]bool{}}
	c.goes(func(int) {
		if stored.readBy(c.holder) {
			c.served.Add(1)
		}
	})
	sender := s.onNative.agent("ses_sender").by
	c.keepsSending(s.onLog, s.onLog.daemon)
	c.keepsSending(s.onNative, sender)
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
		stored.readBy(c.holder)
		missing := slices.DeleteFunc(slices.Clone(sent), func(id string) bool { return len(stored.at[id]) != 0 })
		return missing, len(missing) == 0
	})
	if more := stored.other(1, slices.Clone(sent)...); len(more) != 0 {
		t.Errorf("of %d messages these were not stored once: %v", len(sent), more)
	}
	if got := c.holder.triesToClaim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld || got.HolderEpoch != c.holder.epoch {
		t.Errorf("the holder, whose epoch is %d, claims its role again and hears %+v", c.holder.epoch, got)
	}
	t.Logf("each of %d messages was stored once", len(sent))

	t.Run("a message that is stored again counts twice", func(t *testing.T) {
		js, err := testnats.Connect(t, s.onNative.cluster.URL()).JetStream()
		if err != nil {
			t.Fatal(err)
		}
		const id = "stored-again"
		s.onNative.sent(sender, id)
		held, err := testnats.StoredMessages(js, topology.RoleMailStreamOf(reviewer.Project, reviewer.Name).Name())
		if err != nil || len(held) != 1 {
			t.Fatalf("the stream of the role holds %d messages, want the one: %v", len(held), err)
		}
		again := &nats.Msg{Subject: held[0].Subject, Header: held[0].Header, Data: held[0].Data}
		maps.DeleteFunc(again.Header, func(name string, _ []string) bool { return strings.HasPrefix(name, "Nats-") })
		read := func(times int) {
			t.Helper()
			testwait.Until(t, fmt.Sprintf("the holder to find the message %d times", times), func() (map[uint64]bool, bool) {
				stored.readBy(c.holder)
				return stored.at[id], len(stored.at[id]) == times
			})
		}
		read(1)
		if _, err := js.PublishMsg(again); err != nil {
			t.Fatal(err)
		}
		read(2)
		if more := stored.other(1, id); len(more) != 1 {
			t.Error("the count does not name the message that was stored twice")
		}
	})
}

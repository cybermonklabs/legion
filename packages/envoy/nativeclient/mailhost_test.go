package nativeclient

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

type givenItems struct {
	SessionMailHost
	items []Item
}

func (h *givenItems) Give(_ context.Context, item Item, _ func(Answer) uint64) error {
	h.items = append(h.items, item)
	return nil
}

func TestSessionMail_R19_AnItemCarriesTheNumberThatTheLibraryHasTakenIn(t *testing.T) {
	t.Parallel()
	host := &givenItems{}
	m := &ownMail{
		s: &Session{ctx: t.Context(), clock: clock.Real(), times: DefaultTimes()}, host: host, awake: make(chan struct{}, 1), kick: make(chan struct{}, 1), watched: newMailWatch(),
		core: newMailCore(newFollows(me, followSearchLimits(), false, followRecord{}, nil), newInbox(me, searchLimits()), newCoverage(time.Now(), "")),
	}
	whole := copyOf(1)
	m.core.box.items = []*boxItem{{key: nameOf(1), copy: &whole, state: open, given: 1}}
	m.putOffs, m.taken = 2, 1
	m.gives(boxGive{nameOf(1), 1}, time.Now())
	m.nextForHost()()
	if len(host.items) != 1 || host.items[0].PutOffs != 1 {
		t.Fatalf("the host gets %+v, want one item with the number 1: the second \"not now\" waits in the loop", host.items)
	}
}

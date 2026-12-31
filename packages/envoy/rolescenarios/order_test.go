package rolescenarios

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type losesPushes struct {
	roleservice.Notices
	pushes *atomic.Int64
}

func (n losesPushes) Push(ctx context.Context, subject string, body []byte) error {
	if n.pushes.Add(1)%2 == 0 {
		return nil
	}
	return n.Notices.Push(ctx, subject, body)
}

// One replica dies in the middle of 1,000 messages, and every second push is lost. When a push comes, the
// holder reads on after its last copy, as the client libraries do.
func TestARoleMailboxIsReadInOrder(t *testing.T) {
	t.Parallel()
	const messages, atWork, atOnce = 1000, 600, 4
	var pushes atomic.Int64
	r := newRig(t, func(stores roleservice.Stores) roleservice.Stores {
		stores.Notices = losesPushes{stores.Notices, &pushes}
		return stores
	})
	sender, a := r.agent("ses_sender").by, r.agent("ses_a").holds()
	heard := r.pushesTo(a)
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		var senders sync.WaitGroup
		for first := range atOnce {
			senders.Go(func() {
				for i := first; i < messages; i += atOnce {
					r.sent(sender, fmt.Sprintf("message-%04d", i))
					if i == messages/2 {
						r.replicas[0].dies()
					}
				}
			})
		}
		senders.Wait()
	}()

	var handled []string
	var order []uint64
	var last uint64
	read := func() {
		for _, c := range a.readsAfter(last) {
			last = c.Seq
			if a.receipt(c) == native.RoleEndResultDone {
				handled, order = append(handled, textOf(t, c.Body)), append(order, c.Seq)
			}
		}
	}
	for len(handled) < atWork {
		testwait.Receive(t, "a push for a holder that lags", heard)
		read()
	}
	testwait.Receive(t, "the end of the sends", sent)

	b := r.agent("ses_b")
	left := a.reads()
	rolestoretest.WriterBack(t, r.admin, time.Hour)
	r.clock.Pass(301 * time.Second)
	for i, c := range b.holds().reads() {
		if c.Copy != left[i].Copy || c.FirstAt != left[i].FirstAt || !c.Repeat {
			t.Fatalf("the new holder gets %+v, want %+v as a possible repeat", c, left[i])
		}
	}
	r.sent(sender, "after the claim")
	copies := b.reads()
	if last := copies[len(copies)-1]; last.Repeat || textOf(t, last.Body) != "after the claim" {
		t.Errorf("a message after the claim is %+v", last)
	}
	handled = append(handled, b.handles()...)
	for _, c := range copies {
		order = append(order, c.Seq)
	}
	slices.Sort(handled)
	if !slices.IsSorted(order) || len(order) != messages+1 || len(slices.Compact(handled)) != messages+1 {
		t.Errorf("%d messages are handled, or not in the order in which they were stored", len(order))
	}
	if n := r.inMailbox(); n != 0 {
		t.Errorf("%d copies are left", n)
	}
}

func TestAClaimAndASendAtTheSameMoment(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	sender, a, b := r.agent("ses_sender").by, r.agent("ses_a"), r.agent("ses_b")
	a.beat()
	b.beat()
	early := 0
	for round := range 40 {
		role := rolelease.Role{Project: reviewer.Project, Name: fmt.Sprintf("role-%02d", round)}
		store := func(id string) {
			if got := r.send(sender, role, id, id); got.Outcome != rolelease.SendDelivered && got.Outcome != rolelease.SendStored {
				t.Errorf("the sender of %s hears %+v", id, got)
			}
		}
		for _, claim := range []struct {
			what, mode string
			by         *agent
		}{{"first", native.RoleClaimModeSoft, a}, {"takeover", native.RoleClaimModeHard, b}} {
			before, during := fmt.Sprintf("%02d-%s-before", round, claim.what), fmt.Sprintf("%02d-%s-during", round, claim.what)
			claim.by.role = role
			store(before)
			var sending sync.WaitGroup
			sending.Go(func() { store(during) })
			got := claim.by.claim(claim.mode)
			if got.Result != native.RoleClaimResultHeld {
				t.Fatalf("%s claims %s and hears %+v", claim.by.by.identity, role.Name, got)
			}
			handled := claim.by.handles()
			if len(handled) == 2 {
				early++
			}
			sending.Wait()
			if handled = append(handled, claim.by.handles()...); !slices.Equal(handled, []string{before, during}) {
				t.Errorf("%s reads %q, want the message from before its claim and then the one that came with it", claim.by.by.identity, handled)
			}
		}
	}
	t.Logf("the first page has both messages in %d of 80 claims", early)
}

// A page leaves one copy out, as a page does whose list came from a moment before the copy was stored. The
// holder reads on after the last one that it got. The next push comes from a pass, and it reads from the
// start.
func TestAMissedMessageComesBack(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	sender, a := r.agent("ses_sender").by, r.agent("ses_a").holds()
	for _, id := range []string{"one", "two", "three"} {
		r.sent(sender, id)
	}
	copies := a.reads()
	last := copies[2]
	for _, c := range []native.RoleMailCopy{copies[0], last} {
		if got := a.receipt(c); got != native.RoleEndResultDone {
			t.Fatalf("a receipt hears %s", got)
		}
	}
	if got := a.page(last.Seq); len(got.Copies) != 0 {
		t.Fatalf("a read after the last copy gives %+v", got)
	}
	pushed := r.pushesTo(a)
	r.pass()
	push := testwait.Receive(t, "the push of a pass", pushed)
	if text := string(push.Data); !strings.Contains(text, fmt.Sprintf(`"holder_epoch":%d`, a.epoch)) || strings.Contains(text, "two") {
		t.Errorf("the push holds %s", text)
	}
	if got := a.handles(); !slices.Equal(got, []string{"two"}) {
		t.Errorf("then the holder handles %q", got)
	}

	var pushes atomic.Int64
	pushes.Store(1)
	lossy := r.replica(func(stores roleservice.Stores) roleservice.Stores {
		stores.Notices = losesPushes{stores.Notices, &pushes}
		return stores
	})
	r.sent(sender, "ends unread")
	testwait.Receive(t, "the push of the last message", pushed)
	pass := func(after time.Duration) {
		t.Helper()
		r.clock.Pass(after)
		a.beat()
		if err := lossy.engine.Pass(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
	}
	pass(72*time.Hour + time.Minute)
	if n := pushes.Load(); n != 2 || r.inMailbox() != 0 {
		t.Fatalf("the pass that ends the message makes %d pushes and leaves %d copies", n-1, r.inMailbox())
	}
	pass(time.Minute)
	testwait.Receive(t, "the push of a gap with no mail behind it", pushed)
	if got := a.reads(); len(got) != 0 || a.gapAt == 0 {
		t.Errorf("then the holder reads %+v with a gap at %d", got, a.gapAt)
	}
	pass(5 * time.Minute)
	if n := pushes.Load(); n != 3 {
		t.Errorf("five minutes after the gap there are %d pushes more", n-3)
	}
}

// Every replica loses the connection that it pushes on, and keeps the one of its stores.
func TestWithoutAPushTheMailStaysAndAStoppedAgentIsWoken(t *testing.T) {
	t.Parallel()
	l := newRig(t).twoRoles()
	for _, p := range l.replicas {
		p.pushes.Close()
	}
	woken := l.wakes(l.stopped.role)
	for a, want := range map[*agent]string{l.running: rolelease.SendDelivered, l.stopped: rolelease.SendStored} {
		if got := l.send(l.sender, a.role, "sent to "+a.role.Name, "sent to "+a.role.Name); got.Outcome != want {
			t.Errorf("the send to %s hears %+v, want %s", a.role.Name, got, want)
		}
	}
	if got := l.wakes(l.stopped.role); got <= woken {
		t.Errorf("the stopped agent has %d wakes after the send, and had %d before it", got, woken)
	}
	for _, p := range l.replicas {
		if err := p.engine.Pass(testwait.Context(t)); !errors.Is(err, nats.ErrConnectionClosed) {
			t.Errorf("a pass says %v, want %v", err, nats.ErrConnectionClosed)
		}
	}
	for _, a := range []*agent{l.running, l.stopped} {
		if got := a.handles(); !slices.Equal(got, []string{"waits for " + a.role.Name, "sent to " + a.role.Name}) {
			t.Errorf("%s handles %q", a.by.identity, got)
		}
	}
}

// A holder that never reads does not hold up another role.
func TestASilentHolderDelaysNobody(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	sender, silent, busy := r.agent("ses_sender").by, r.agent("ses_a").holds(), r.agent("ses_b")
	busy.role = rolelease.Role{Project: "ACME", Name: "planner"}
	busy.holds()
	for i := range 300 {
		r.sent(sender, fmt.Sprintf("message-%04d", i))
	}
	if got := r.send(sender, busy.role, "for the planner", "for the planner"); got.Outcome != rolelease.SendDelivered {
		t.Fatalf("the send hears %+v", got)
	}
	pushed := r.pushesTo(busy)
	r.pass()
	testwait.Receive(t, "the push to the other role's holder", pushed)
	if got := busy.handles(); !slices.Equal(got, []string{"for the planner"}) {
		t.Errorf("the other holder handles %q", got)
	}
	if got := silent.reads(); len(got) != 300 {
		t.Errorf("the silent holder's mailbox has %d copies", len(got))
	}
}

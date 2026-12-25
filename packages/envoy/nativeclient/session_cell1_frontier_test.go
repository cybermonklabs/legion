package nativeclient_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestCell1ReplyLifetimeEndsAfterOldLinkClosesAndNewLinkDrains(t *testing.T) {
	t.Parallel()
	held := &heldSubscribeLink{subscribed: make(chan struct{}), release: make(chan struct{}), drains: make(chan *heldControlDrain, 4)}
	r := startHeldScopeRig(t, activatedPosition(contextID(t, "scope-o"), 2), held)
	x, old := cell1TakeBeforeOverlapDrains(t, r, held)
	old.drop()
	testwait.WithinPolling(t, 3*time.Second, time.Millisecond, "drain after old link closed", func() bool { return len(held.drains) > 0 })
	drain := testwait.Receive(t, "last link's drain", held.drains)
	held.in <- x
	cell1Refused(t, r, 2)
	if n := len(r.host.calls.all()); n != 8193 {
		t.Fatalf("host took %d requests before drain, want 8193", n)
	}
	close(drain.release)
	testwait.Receive(t, "ordered marker queued", drain.queued)
	held.in <- x
	testwait.WithinPolling(t, 3*time.Second, time.Millisecond, "fresh request answered after ordered drain", func() bool { return cell1Answers(r, x.Reply) == 2 })
	if n := len(r.host.calls.all()); n != 8194 {
		t.Fatalf("host took %d requests after drain, want 8194", n)
	}
}

func TestCell1StaleDrainDoesNotReleaseAnotherOverlapsReplies(t *testing.T) {
	t.Parallel()
	b := &heldSubscribeLink{subscribed: make(chan struct{}), release: make(chan struct{}), drains: make(chan *heldControlDrain, 4)}
	c := &heldSubscribeLink{subscribed: make(chan struct{}), release: make(chan struct{})}
	r := startHeldScopeRig(t, activatedPosition(contextID(t, "scope-o"), 2), b, c)
	x, old := cell1TakeBeforeOverlapDrains(t, r, b)
	old.drop()
	testwait.WithinPolling(t, 3*time.Second, time.Millisecond, "B drain after A closed", func() bool { return len(b.drains) > 0 })
	stale := testwait.Receive(t, "B's first drain", b.drains)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	moved := make(chan error, 1)
	go func() {
		_, err := r.s.ChangeScope(ctx, native.TokenAnswer{Scope: "scope-third", Projects: []string{"INFRA"}}, []string{originTopic})
		moved <- err
	}()
	testwait.Receive(t, "third overlapping subscription", c.subscribed)
	close(stale.release)
	testwait.Receive(t, "stale marker queued", stale.queued)
	b.in <- x
	cell1Refused(t, r, 2)
	if n := len(r.host.calls.all()); n != 8193 {
		t.Fatalf("stale drain released X while C could still hold it: %d host calls", n)
	}
	cancel()
	if err := testwait.Receive(t, "cancelled scope subscription", moved); err != context.Canceled {
		t.Fatalf("scope error %v, want cancellation", err)
	}
	fresh := testwait.Receive(t, "B's drain after C closed", b.drains)
	b.in <- x
	cell1Refused(t, r, 3)
	close(fresh.release)
	testwait.Receive(t, "fresh marker queued", fresh.queued)
	b.in <- x
	testwait.WithinPolling(t, 3*time.Second, time.Millisecond, "fresh request answered after definitive drain", func() bool { return cell1Answers(r, x.Reply) == 2 })
	if n := len(r.host.calls.all()); n != 8194 {
		t.Fatalf("host calls after definitive drain %d, want 8194", n)
	}
}

func cell1TakeBeforeOverlapDrains(t *testing.T, r *sessionRig, held *heldSubscribeLink) (*nats.Msg, *fakeLink) {
	t.Helper()
	r.host.answer = []byte(`{"history":[]}`)
	old := r.link()
	moved := make(chan error, 1)
	go func() {
		_, err := r.s.ChangeScope(testwait.Context(t), native.TokenAnswer{Scope: "scope-n", Projects: []string{"INFRA"}}, []string{originTopic})
		moved <- err
	}()
	testwait.Receive(t, "new subscription", held.subscribed)
	x := &nats.Msg{Subject: controlSubject(), Reply: "_INBOX.dispatch.frontier", Data: []byte(`{"v":1,"type":"replay"}`)}
	old.in <- x
	r.publishedOn(x.Reply, 1)
	for i := range 8192 {
		old.in <- &nats.Msg{Subject: controlSubject(), Reply: fmt.Sprintf("_INBOX.dispatch.frontier-later.%d", i), Data: x.Data}
	}
	testwait.Until(t, "all controls before adoption", func() (int, bool) { n := len(r.host.calls.all()); return n, n == 8193 })
	close(held.release)
	if err := testwait.Receive(t, "scope adoption", moved); err != nil {
		t.Fatal(err)
	}
	held.in <- x
	cell1Refused(t, r, 1)
	return x, old
}

func cell1Answers(r *sessionRig, reply string) int {
	n := 0
	for _, p := range r.published.all() {
		if p.msg.Subject == reply {
			n++
		}
	}
	return n
}

func cell1Refused(t *testing.T, r *sessionRig, count int) {
	t.Helper()
	testwait.WithinPolling(t, 3*time.Second, time.Millisecond, "overlapping copy refused without another host call", func() bool {
		return r.countsOf(nativeclient.CountControlRefused) >= count || len(r.host.calls.all()) > 8193
	})
	if len(r.host.calls.all()) != 8193 {
		t.Fatal("overlapping buffered copy reached the host again")
	}
}

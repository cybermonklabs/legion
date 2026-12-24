package nativeclient_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// heldSubscribeLink is the connection of a scope change's new context that subscribes, tells
// subscribed, and returns from Subscribe only once release closes: the session adopts it only
// then, and until then what the server delivers to its subscription waits in its buffer.
type heldSubscribeLink struct {
	*fakeLink
	subscribed chan struct{}
	release    chan struct{}
	drains     chan *heldControlDrain
}

func (l *heldSubscribeLink) Subscribe(ctx context.Context, subjects []string) error {
	if err := l.fakeLink.Subscribe(ctx, subjects); err != nil {
		return err
	}
	close(l.subscribed)
	select {
	case <-l.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type heldControlDrain struct {
	release chan struct{}
	queued  chan struct{}
}

func (l *heldSubscribeLink) DrainBarrier(ctx context.Context, marker *nats.Msg) error {
	if l.drains == nil {
		return l.fakeLink.DrainBarrier(ctx, marker)
	}
	drain := &heldControlDrain{release: make(chan struct{}), queued: make(chan struct{})}
	select {
	case l.drains <- drain:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-drain.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	err := l.fakeLink.DrainBarrier(ctx, marker)
	close(drain.queued)
	return err
}

// startHeldScopeRig is startSessionRig with position, whose dial gives each context but the rig's
// own the connection held, so a scope change subscribes and waits for held.release before the
// session adopts its connection.
func startHeldScopeRig(t *testing.T, position *native.NativePosition, held ...*heldSubscribeLink) *sessionRig {
	t.Helper()
	r := &sessionRig{
		t:          t,
		clock:      clocktest.New(t0),
		bucket:     &fakeBucket{revision: 6},
		host:       newFakeHost(),
		counts:     &recorded[nativeclient.Count]{},
		published:  &recorded[published]{},
		afterClose: &recorded[published]{},
		presence:   &recorded[native.Presence]{},
		links:      &recorded[*fakeLink]{},
		requests:   &recorded[*serviceCall]{},
		stores:     &recorded[storeCall]{},
		ready:      make(chan struct{}),
	}
	r.watchHost()
	r.bucket.put(t, *position)
	r.ctx = contextID(t, "scope-o")
	r.mailbox = mailboxOf(t, r.ctx)
	r.host.defaultMailbox = r.mailbox
	r.host.begin(r.ctx)
	var err error
	if r.live, err = native.SessionLiveSubject(session, r.ctx); err != nil {
		t.Fatal(err)
	}
	if r.replyPrefix, err = native.SessionReplyPrefix(session, r.ctx); err != nil {
		t.Fatal(err)
	}
	cfg := nativeclient.SessionConfig{
		Session:         session,
		Token:           rigToken,
		Topics:          []string{originTopic},
		Activated:       true,
		Host:            r.host,
		Presence:        native.Presence{ClientInstanceID: "instance-1", Plugin: "rig", PluginVersion: "1"},
		Periods:         sessionPeriods,
		PresencePeriod:  rigPresence,
		ReconnectPeriod: rigReconnect,
		OnCount:         r.counts.add,
	}
	nextHeld := 0
	r.s, err = nativeclient.StartWith(testwait.Context(t), cfg, r.clock, func(_ context.Context, cid string, lost func(), _ func(error)) (nativeclient.Link, error) {
		l := &fakeLink{rig: r, cid: cid, lostFunc: lost, in: make(chan *nats.Msg, 64), closed: make(chan struct{})}
		r.links.add(l)
		if cid == r.ctx {
			return l, nil
		}
		h := held[nextHeld]
		nextHeld++
		h.fakeLink = l
		return h, nil
	})
	if err != nil {
		t.Fatalf("start the session: %v", err)
	}
	close(r.ready)
	return r
}

func TestARequestTheNewConnectionHeldWhileTheOldAnsweredABufferOfLaterOnesIsAnsweredOnce(t *testing.T) {
	t.Parallel()
	held := &heldSubscribeLink{subscribed: make(chan struct{}), release: make(chan struct{})}
	r := startHeldScopeRig(t, positionAt(contextID(t, "scope-o"), 2, 2), held)
	r.host.answer = []byte(`{"history":[]}`)
	old := r.link()
	moved := make(chan error, 1)
	go func() {
		_, err := r.s.ChangeScope(testwait.Context(t), native.TokenAnswer{Scope: "scope-n", Projects: []string{"INFRA"}}, []string{originTopic})
		moved <- err
	}()
	testwait.Receive(t, "the new context's connection subscribed", held.subscribed)

	x := nats.Msg{Subject: controlSubject(), Reply: "_INBOX.dispatch.x", Data: []byte(`{"v":1,"type":"replay"}`)}
	kept, first := x, x
	held.in <- &kept
	old.in <- &first
	r.publishedOn(x.Reply, 1)
	const later = 8192
	for i := range later {
		old.in <- &nats.Msg{Subject: controlSubject(), Reply: fmt.Sprintf("_INBOX.dispatch.later.%d", i), Data: []byte(`{"v":1,"type":"replay"}`)}
	}
	testwait.Until(t, "the host called for X and each later request", func() (int, bool) {
		n := len(r.host.calls.all())
		return n, n >= later+1
	})
	if len(moved) != 0 {
		t.Fatalf("the scope change answered %v before its connection's release", <-moved)
	}

	close(held.release)
	if err := testwait.Receive(t, "the scope change", moved); err != nil {
		t.Fatalf("ChangeScope: %v", err)
	}
	taken := testwait.Until(t, "X, which the new connection held, refused or taken", func() (bool, bool) {
		taken := len(r.host.calls.all()) > later+1
		return taken, taken || r.countsOf(nativeclient.CountControlRefused) > 0
	})
	if taken {
		t.Fatalf("the host took replay %s a second time, from the new context's connection, after the old context took %d later requests", x.Reply, later)
	}
	if c := r.countOf(nativeclient.CountControlRefused, 1); !strings.Contains(c.Detail, x.Reply) {
		t.Fatalf("the refused copy was counted as %+v, want a count naming %s", c, x.Reply)
	}
	answers := 0
	for _, p := range r.published.all() {
		if p.msg.Subject == x.Reply {
			answers++
		}
	}
	if answers != 1 {
		t.Fatalf("the session sent %d answers to replay %s, want one", answers, x.Reply)
	}
}

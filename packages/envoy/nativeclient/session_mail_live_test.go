//go:build natslive

package nativeclient_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func sessionCalls() []string {
	return []string{native.SessionCallVerbList, native.SessionCallVerbMail, native.SessionCallVerbReceipt, native.SessionCallVerbRefuse}
}

func mailGrant(t *testing.T, contextID string) (grant testnats.Grant, added []string) {
	t.Helper()
	grant = wireGrant(t, contextID)
	for _, verb := range sessionCalls() {
		subject, err := native.SessionServiceSubject(verb, mySession, contextID)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(grant.Publish.Allow, subject) {
			added = append(added, verb)
			grant.Publish.Allow = append(grant.Publish.Allow, subject)
		}
	}
	return grant, added
}

func TestWireSessionMailWorksUnderTheSessionsOwnPermissions(t *testing.T) {
	t.Parallel()
	_, answer := signIn(t, "agent-7", 7)
	seed, public := testnats.User(t)
	var mu sync.Mutex
	var refused []error
	under, err := nativeclient.NewRights(mySession, answer, testnats.SeedOption(t, seed), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		mu.Lock()
		defer mu.Unlock()
		refused = append(refused, err)
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(under.Projects, []string{"ACME", "OPS"}) {
		t.Errorf("the rights name the projects %q", under.Projects)
	}
	grant, added := mailGrant(t, under.Context)
	t.Logf("the session's grant lacks the calls %q, which this test adds", added)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant})
	hub, err := testnats.ConnectSeed(t, server.AdminURL, "", nats.NoEcho())
	if err != nil {
		t.Fatalf("connect the services' side: %v", err)
	}
	t.Cleanup(hub.Close)

	r := newMailRig(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the library logged:\n%s", r.logs)
		}
	})
	r.config.Rights = under
	r.config.Dial = nativeclient.NATS(nativeclient.NATSConfig{Servers: []string{server.URL()}, Session: mySession, Name: "the host of " + t.Name()})
	r.config.Times = nativeclient.Times{
		Repeat: 200 * time.Millisecond, RepeatMost: time.Second, Heartbeat: 300 * time.Millisecond, HeartbeatAnswer: 200 * time.Millisecond,
		HeartbeatMost: 200 * time.Millisecond, End: 5 * time.Second, Farewell: 5 * time.Second,
	}
	r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
		if g.Text == "two" {
			return new(nativeclient.Never("not for this agent"))
		}
		return &nativeclient.Handled
	})
	replies, err := native.SessionServiceReplyPrefix(mySession, under.Context)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Subscribe(native.CatchupPrefix+">", func(m *nats.Msg) {
		verb := strings.Split(m.Subject, ".")[3]
		if want, err := native.SessionServiceSubject(verb, mySession, under.Context); err != nil || m.Subject != want || m.Reply != "" {
			t.Errorf("a %s goes out on %s and asks for its answer on %q, want %s and no address (%v)", verb, m.Subject, m.Reply, want, err)
		}
		if authority := m.Header.Get(native.RoleAuthorityHeader); verb != native.HeartbeatVerb && authority != under.Authority {
			t.Errorf("a %s states %q, want %q", verb, authority, under.Authority)
		}
		q := r.svc.read(verb, m.Data)
		r.svc.arrives(q)
		r.svc.mu.Lock()
		raw := r.svc.serve(q, under)
		r.svc.mu.Unlock()
		if err := hub.Publish(replies+"."+q.id, raw); err != nil && !errors.Is(err, nats.ErrConnectionClosed) {
			t.Errorf("answer a %s: %v", verb, err)
		}
	}); err != nil {
		t.Fatalf("serve: %v", err)
	}
	if err := hub.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("serve: %v", err)
	}
	live, err := native.SessionLiveSubject(mySession, under.Context)
	if err != nil {
		t.Fatal(err)
	}
	comesLive := func(text string) {
		t.Helper()
		seq := r.svc.stores(text)
		r.svc.mu.Lock()
		header, raw := r.svc.liveText(r.svc.parcels[seq-1].copy, under)
		r.svc.mu.Unlock()
		if err := hub.PublishMsg(&nats.Msg{Subject: live, Header: header, Data: raw}); err != nil {
			t.Fatalf("publish on %s: %v", live, err)
		}
	}
	placeIs := func(seq uint64) {
		t.Helper()
		testwait.Eventually(t, "the place reaches the end of the mailbox", func() bool {
			r.svc.mu.Lock()
			defer r.svc.mu.Unlock()
			return r.svc.place.Seq == seq
		})
	}

	r.hasList(topicOne)
	r.svc.stores("one")
	r.start()
	placeIs(1)
	comesLive("two")
	comesLive("three")
	placeIs(3)
	r.wishes(topicTwo, false)
	testwait.Eventually(t, "the wish is answered and saved", func() bool {
		disk, _ := r.host.stored()
		return len(disk.Changes) == 0 && slices.Equal(disk.List.Topics, []string{topicOne, topicTwo})
	})
	if b := r.mailbox(); b.CameLive != 2 || b.CameByPage != 1 {
		t.Errorf("the mailbox stands as %+v, want one by the first page and two live", b)
	}
	r.End(context.Background())
	r.host.got("one", "two", "three")
	r.svc.mu.Lock()
	if r.svc.list != nil || len(r.svc.presence) != 0 || !r.svc.parcels[1].refused {
		t.Errorf("after the end the list is %+v, the presences are %v, and the second message is refused %t", r.svc.list, r.svc.presence, r.svc.parcels[1].refused)
	}
	r.svc.mu.Unlock()
	mu.Lock()
	defer mu.Unlock()
	if len(refused) != 0 {
		t.Errorf("the server refused the session: %v", refused)
	}
}

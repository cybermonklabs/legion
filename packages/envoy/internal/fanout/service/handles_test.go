package service

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/followers"
	"github.com/sjawhar/envoy/internal/fanout/owner"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type server struct {
	jetstream.JetStream
	took []string
	err  error
}

func (s *server) PublishMsg(_ context.Context, msg *nats.Msg, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	s.took = append(s.took, msg.Subject)
	return &jetstream.PubAck{}, s.err
}

func TestACopyGoesOverThePresentConnectionOfTheOwnerAlone(t *testing.T) {
	clock := clocktest.New(time.Unix(0, 0))
	held := map[int]bool{}
	c := &copying{}
	c.copies = copyHandle{writeHandle: writeHandle{handle{on: &c.on, of: func(on *Stores) jetstream.JetStream { return on.Mailboxes.Write }}}, owned: c.owned}
	for slice := range native.FanoutSlices {
		c.slices[slice].Store(&copier{taken: Taken{Claim: func() (state.Owner, bool) { return state.Owner{}, held[slice] }}})
		held[slice] = true
	}
	next := func(err error) *server {
		s := &server{err: err}
		c.on.Store(&Stores{Life: &Life{ctx: t.Context(), clock: clock, until: clock.Now().Add(time.Minute)}, Mailboxes: Servers{Write: s}})
		return s
	}
	send := func() error {
		_, err := c.copies.PublishMsg(t.Context(), &nats.Msg{Subject: native.SessionMailboxPrefix + "ses_a.context"})
		return err
	}
	first := next(nil)
	if err := send(); err != nil {
		t.Fatal(err)
	}
	second := next(nil)
	if err := send(); err != nil || len(first.took) != 1 || len(second.took) != 1 {
		t.Fatalf("after the next connections came: %v, with %v on the old one and %v on the new one, want one copy on each", err, first.took, second.took)
	}
	clock.Advance(time.Minute)
	if err := send(); !unanswered.Is(err) || len(second.took) != 1 {
		t.Errorf("past the end of the connections: %v with %v, want no write and an error that is asked again", err, second.took)
	}
	next(nats.ErrConnectionClosed)
	if err := send(); !unanswered.Is(err) || errors.Is(err, nats.ErrConnectionClosed) {
		t.Errorf("on a connection that has closed: %v, want an error that is asked again", err)
	}
	last := next(nil)
	for slice := range held {
		held[slice] = false
	}
	if err := send(); !errors.Is(err, owner.ErrNotHeld) || len(last.took) != 0 {
		t.Errorf("without the claim: %v with %v, want no write", err, last.took)
	}
}

func TestTheListOfPrivateProjectsCountsAsWholeForAMinute(t *testing.T) {
	now := followers.Now()
	whole := followers.PrivateList{Readable: true, Synced: true, ReadStart: now}
	unsynced, unreadable := whole, whole
	unsynced.Synced, unreadable.Readable = false, false
	for name, row := range map[string]struct {
		read followers.PrivateList
		past time.Duration
		want visible.PrivateList
	}{
		"just_read":  {whole, 0, visible.PrivateList{State: visible.ListWhole, Projects: []string{"SECRET"}}},
		"too_old":    {whole, 2 * time.Minute, visible.PrivateList{State: visible.ListUnread}},
		"unsynced":   {unsynced, 0, visible.PrivateList{State: visible.ListPartial}},
		"unreadable": {unreadable, 0, visible.PrivateList{State: visible.ListUnread}},
	} {
		p := &privateList{newest: row.read, names: []string{"SECRET"}, now: func() followers.Instant {
			return followers.Instant{Wall: now.Wall.Add(row.past), Monotonic: now.Monotonic + row.past}
		}}
		if got := p.judged(); !reflect.DeepEqual(got, row.want) {
			t.Errorf("%s: copies are judged by %+v, want %+v", name, got, row.want)
		}
	}
}

type blocked struct {
	jetstream.JetStream
	opened chan string
}

func (blocked) Options() jetstream.JetStreamOptions {
	return jetstream.JetStreamOptions{DefaultTimeout: time.Minute}
}

func (blocked) Conn() *nats.Conn { return &nats.Conn{} }

func (b blocked) PublishMsg(ctx context.Context, msg *nats.Msg, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	b.opened <- msg.Subject
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestTheNextConnectionsBringTheirLimitOfQuietCopies(t *testing.T) {
	c := &copying{writers: map[string]*copywrite.Writer{}}
	c.copies = copyHandle{writeHandle: writeHandle{handle{on: &c.on, of: func(on *Stores) jetstream.JetStream { return on.Mailboxes.Write }}}, owned: func(string) error { return nil }}
	js := blocked{opened: make(chan string, 4)}
	on := func(quiet int) *Stores {
		return &Stores{Life: &Life{ctx: t.Context(), clock: clock.Real(), until: time.Now().Add(time.Minute)}, Mailboxes: Servers{Write: js}, QuietCopies: quiet}
	}
	c.goOnWith(on(1))
	writer := c.writer("mailbox")
	t.Cleanup(func() {
		ended, end := context.WithCancel(t.Context())
		end()
		_ = writer.Close(ended)
	})
	for i := range 4 {
		writer.Send(route.Copy{Session: fmt.Sprintf("ses_%d", i), Context: strings.Repeat("a", 64), Kind: native.SessionMailCopyKindMessage, ListSeq: 1, Change: 1, MessageID: strings.Repeat("b", 64)},
			route.Message{LogID: "log", Seq: 1, StoredAt: 1}, func(copywrite.Result) {})
	}
	testwait.Receive(t, "the one copy that the first connections allow", js.opened)
	c.goOnWith(on(3))
	for range 2 {
		testwait.Receive(t, "a further copy under the limit of the next connections", js.opened)
	}
	select {
	case more := <-js.opened:
		t.Errorf("a fourth copy is open on %s under a limit of three", more)
	case <-time.After(50 * time.Millisecond):
	}
}

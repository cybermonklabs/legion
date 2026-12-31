//go:build natslive

package nativeclient_test

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func sessionCalls() []string {
	return []string{native.SessionCallVerbList, native.SessionCallVerbMail, native.SessionCallVerbReceipt, native.SessionCallVerbRefuse}
}

func mailGrant(t *testing.T, session, contextID string) testnats.Grant {
	t.Helper()
	grant := wireGrant(t, contextID)
	for _, subjects := range [][]string{grant.Publish.Allow, grant.Subscribe.Allow} {
		for i, subject := range subjects {
			subjects[i] = strings.ReplaceAll(subject, mySession, session)
		}
	}
	var added []string
	for _, verb := range sessionCalls() {
		subject, err := native.SessionServiceSubject(verb, session, contextID)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(grant.Publish.Allow, subject) {
			added = append(added, verb)
			grant.Publish.Allow = append(grant.Publish.Allow, subject)
		}
	}
	t.Logf("the session's grant lacks the calls %q, which this test adds", added)
	return grant
}

func TestWireSessionMailWorksUnderTheSessionsOwnPermissions(t *testing.T) {
	t.Parallel()
	w := newMailWire(t)
	if !slices.Equal(w.mine.rights.Projects, []string{"ACME", "OPS"}) {
		t.Errorf("the rights name the projects %q", w.mine.rights.Projects)
	}
	p := w.program(w.mine, "the host")
	p.host.answersWith(func(g *mailItem) *nativeclient.Answer {
		if g.Text == "two" {
			return &nativeclient.Never
		}
		return &nativeclient.Handled
	})
	p.hasList(topicOne)
	w.stores(w.mine, "one")
	p.start()
	p.placeReaches(1)
	p.wantSubscriptions(w.mine)
	w.stores(w.mine, "two")
	w.stores(w.mine, "three")
	p.placeReaches(3)
	p.wantReads(1)
	p.wishes(topicTwo, false)
	w.awaits("the wish is answered and saved", func() bool {
		disk, _ := p.host.stored()
		return len(disk.Changes) == 0 && slices.Equal(disk.List.Topics, []string{topicOne, topicTwo})
	})
	if b := p.mailbox(); b.CameLive != 2 || b.CameByPage != 1 {
		t.Errorf("the mailbox stands as %+v, want one by the first page and two live", b)
	}
	p.endsForGood()
	p.host.got("one", "two", "three")
	p.wantLive(2, 3)
	p.wantReads(1)
	for _, verb := range append(sessionCalls(), native.HeartbeatVerb) {
		if len(p.svc.sent(verb)) == 0 {
			t.Errorf("no %s went out", verb)
		}
	}
	if s := p.svc.state(); s.list != nil || len(s.presence) != 0 || !s.parcels[1].refused {
		t.Errorf("after the end the list is %+v, the presences are %v, and the second message is refused %t", s.list, s.presence, s.parcels[1].refused)
	}
	w.ends()
}

func TestWireALostLiveTextComesWithTheNextOne(t *testing.T) {
	t.Parallel()
	w := newMailWire(t)
	p := w.program(w.mine, "the host")
	p.hasList(topicOne)
	w.stores(w.mine, "one")
	p.start()
	p.placeReaches(1)
	lost := p.holdsLive(w.mine, "two")
	w.stores(w.mine, "two")
	testwait.Receive(t, "the live text is on its way", lost.Held())
	lost.Drop()
	p.host.got("one")
	p.wantReads(1)
	w.stores(w.mine, "three")
	p.gets("one", "two", "three")
	p.placeReaches(3)
	p.endsForGood()
	p.host.got("one", "two", "three")
	p.wantLive(3)
	p.wantReads(2)
	if r := p.svc.nth(native.SessionCallVerbMail, 2).mail; !maps.Equal(r.After, map[string]uint64{mySession: 1}) || r.Reach != 3 {
		t.Errorf("the read behind the next live text says %+v, want after 1 and a reach of 3", r)
	}
	w.ends()
}

func TestWireALostLiveTextComesAfterTheNextHeartbeat(t *testing.T) {
	t.Parallel()
	w := newMailWire(t)
	p := w.program(w.mine, "the host")
	p.config.Times.Heartbeat = 100 * time.Millisecond
	p.hasList(topicOne)
	w.stores(w.mine, "one")
	p.start()
	p.placeReaches(1)
	lost := p.holdsLive(w.mine, "two")
	before := len(p.svc.state().requests)
	w.stores(w.mine, "two")
	testwait.Receive(t, "the live text is on its way", lost.Held())
	lost.Drop()
	beats := func() (n int) {
		for _, q := range p.svc.state().requests[before:] {
			if q.Verb == native.HeartbeatVerb {
				n++
			}
		}
		return n
	}
	const enough = 30
	w.awaits("the lost message comes, or many heartbeats have named it", func() bool { return len(p.host.texts()) == 2 || beats() >= enough })
	if len(p.svc.sent(native.SessionCallVerbMail)) == 1 {
		t.Fatalf("%d heartbeats went out while the newest number was 2, and no read followed", beats())
	}
	p.gets("one", "two")
	p.placeReaches(2)
	p.endsForGood()
	p.host.got("one", "two")
	p.wantLive()
	p.wantReads(2)
	requests := p.svc.state().requests
	read := slices.IndexFunc(requests[before:], func(q mailRequest) bool { return q.Verb == native.SessionCallVerbMail }) + before
	if verb := requests[read-1].Verb; verb != native.HeartbeatVerb {
		t.Errorf("the read went out behind a %s, want it behind a heartbeat", verb)
	}
	if r := requests[read].mail; !maps.Equal(r.After, map[string]uint64{mySession: 1}) || r.Reach != 2 {
		t.Errorf("the read behind the heartbeat says %+v, want after 1 and a reach of 2", r)
	}
	w.ends()
}

func TestWireAfterNewRightsTheLiveNameIsTheNewOne(t *testing.T) {
	t.Parallel()
	w := newMailWire(t)
	p := w.program(w.mine, "the host")
	p.hasList(topicOne)
	w.stores(w.mine, "one")
	p.start()
	p.placeReaches(1)
	p.wantSubscriptions(w.mine)
	held := p.holdsLive(w.mine, "two")
	w.stores(w.mine, "two")
	testwait.Receive(t, "the live text is on its way over the old connection", held.Held())
	p.SetRights(w.renewed.rights)
	p.gets("one", "two")
	p.placeReaches(2)
	p.wantSubscriptions(w.renewed)
	held.Release()
	p.wantReads(2)

	w.stores(w.renewed, "three")
	p.gets("one", "two", "three")
	p.placeReaches(3)
	p.wantReads(2)
	p.wantLive(3)
	if t.Failed() {
		t.FailNow()
	}
	if last, before := p.came[0].Get(native.HeaderNatsLastSequence), p.came[0].Get(native.HeaderMailboxBefore); last != "0" || before != "2" {
		t.Errorf("the first live text under the new name says %s and %s of what came before it, want NATS's 0 and fan-out's 2", last, before)
	}

	first := p.svc.nth(native.SessionCallVerbMail, 1)
	forged := p.svc.state().parcels[0].copy
	forged.Seq, forged.Before, forged.LogSeq, forged.MessageID, forged.Body, forged.HandledElsewhere = 9, 3, 90, messageID(9), body("from before"), "no"
	late := must(native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: first.id, Result: &native.SessionMailPage{
		MailboxID: p.svc.store, LogID: p.svc.log, Through: map[string]native.SessionPlace{mySession: {Seq: 9, LogID: p.svc.log, LogSeq: 90}}, Copies: []native.SessionMailCopy{forged},
	}}))
	p.late = 1
	w.answers(w.mine, first.id, late)
	w.answers(w.renewed, first.id, late)
	w.awaits("the late answer to a call of the old connection is dropped", func() bool { return p.drops.Answers() == 1 })

	w.stores(w.mine, "four")
	w.stores(w.renewed, "five")
	p.gets("one", "two", "three", "four", "five")
	p.placeReaches(5)
	p.endsForGood()
	p.host.got("one", "two", "three", "four", "five")
	p.wantLive(3, 5)
	p.wantReads(3)
	var under []int
	for _, q := range p.svc.state().requests {
		under = append(under, q.Conn)
	}
	if !slices.IsSorted(under) || !slices.Equal(slices.Compact(under), []int{w.mine.number, w.renewed.number}) {
		t.Errorf("the calls go out under the rights %d in turn, want the old ones and then the new ones", under)
	}
	w.ends()
}

func TestWireNoLiveTextOfAnotherSessionArrives(t *testing.T) {
	t.Parallel()
	w := newMailWire(t)
	mine, theirs := w.program(w.mine, "my host"), w.program(w.theirs, "their host")
	mine.hasList(topicOne)
	theirs.hasList(topicOne)
	w.stores(w.mine, "mine, one")
	w.stores(w.theirs, "theirs, one")
	mine.start()
	theirs.start()
	mine.placeReaches(1)
	theirs.placeReaches(2)
	mine.wantSubscriptions(w.mine)
	theirs.wantSubscriptions(w.theirs)
	w.stores(w.theirs, "theirs, two")
	w.stores(w.mine, "mine, two")
	w.stores(w.theirs, "theirs, three")
	w.stores(w.mine, "mine, three")
	w.stores(w.theirs, "theirs, four")
	mine.placeReaches(6)
	theirs.placeReaches(7)
	mine.endsForGood()
	theirs.endsForGood()
	mine.host.got("mine, one", "mine, two", "mine, three")
	theirs.host.got("theirs, one", "theirs, two", "theirs, three", "theirs, four")
	mine.wantLive(4, 6)
	theirs.wantLive(3, 5, 7)
	for _, p := range w.programs {
		p.wantReads(1)
		if n := p.MailStatus().DroppedLive; n != 0 {
			t.Errorf("%s has dropped %d live texts, want none", p.name, n)
		}
	}
	w.ends()
}

func TestWireAMessageIsTheSameFromALiveTextAndFromAPage(t *testing.T) {
	t.Parallel()
	w := newMailWire(t)
	first, second := w.program(w.mine, "the first host"), w.program(w.mine, "the second host")
	first.hasList(topicOne)
	w.stores(w.mine, "one")
	first.start()
	first.placeReaches(1)
	first.host.answersWith(nil)
	second.host.answersWith(nil)
	w.stores(w.mine, "two")
	first.gets("one", "two")
	first.wantReads(1)
	second.savesTheList()
	second.start()
	second.gets("two")
	first.wantLive(2)
	second.wantLive()
	second.wantReads(2)
	if a, b := first.mailbox(), second.mailbox(); a.CameLive != 1 || b.CameLive != 0 || b.CameByPage != 1 {
		t.Errorf("the mailboxes stand as %+v and %+v, want the message live in the first and by a page in the second", a, b)
	}

	live, page := first.host.nth(2), second.host.nth(1)
	a, b := *live.Item.Mail.Message, *page.Item.Mail.Message
	if a.Mail.HandledElsewhere != "" || b.Mail.HandledElsewhere != "no" {
		t.Errorf("the message says %q live and %q on a page of what others have handled, want only the page to know it", a.Mail.HandledElsewhere, b.Mail.HandledElsewhere)
	}
	b.Mail.HandledElsewhere = ""
	stored := first.svc.state().parcels[1].copy
	if !reflect.DeepEqual(a, b) || !reflect.DeepEqual(a.Mail, stored) || live.Text != "two" {
		t.Errorf("the message is\n%+v\nfrom the live text and\n%+v\nfrom the page, and the stream holds\n%+v", a, b, stored)
	}
	for _, g := range []*mailItem{live, page} {
		g.answer(nativeclient.Handled)
	}
	first.placeReaches(2)
	first.Stop(context.Background())
	second.endsForGood()
	first.host.got("one", "two")
	second.host.got("two")
	w.ends()
}

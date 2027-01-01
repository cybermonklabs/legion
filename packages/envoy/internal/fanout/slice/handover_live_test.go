//go:build natslive && unix

package slice

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestOwedMailOfAReplacedSessionFollowsTheChainOfItsOwnNumber(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	a, middle, b, c := rig.name(0), rig.name(1), rig.name(2), rig.name(3)
	for _, session := range []string{a, middle, b, c} {
		rig.list(session)
	}
	rig.handover(a, middle, nil)
	rig.handover(middle, b, nil)
	var mu sync.Mutex
	var told []string
	run := rig.served(rig.take("first"), func(_ *Config, d *Dependencies) {
		d.ListChanged = func(session string) {
			mu.Lock()
			defer mu.Unlock()
			told = append(told, session)
		}
	})
	run.begin()
	rig.passed(rig.mail(rig.foreign(), "after the first handovers"))
	mu.Lock()
	if want := []string{a, middle, b, c, a, middle, middle, b}; !slices.Equal(told, want) {
		t.Errorf("the entries told of changes for %v, want %v", told, want)
	}
	mu.Unlock()
	rig.capMailboxes(1)
	rig.storedCopy("filler", 0, 1, messageID)
	early := rig.mail(a, "before the middle name opens again")
	rig.markOf(b)
	rig.list(middle)
	rig.handover(middle, c, nil)
	late := rig.mail(a, "after the middle name is handed over again")
	rig.passed(late)
	rig.capMailboxes(-1)
	testwait.Until(t, "the behind mark to end", func() (bool, bool) {
		stands := rig.hasMark(b)
		return stands, !stands
	})
	if got, want := rig.entriesOf(b), []string{jsonNumber(early)}; !slices.Equal(got, want) {
		t.Fatalf("the end of the chain at the owed mail's own number holds %v, want %v", got, want)
	}
	rig.untilEntries(c, jsonNumber(late))
	for _, session := range []string{a, middle} {
		if got := rig.entriesOf(session); len(got) != 0 {
			t.Errorf("a replaced session got %v", got)
		}
	}
}

func TestAnInstructionStaysWithTheReplacedSessionItNames(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	a, b := rig.name(0), rig.name(1)
	rig.list(a)
	rig.list(b)
	rig.handover(a, b, nil)
	run := rig.runner(rig.take("first"), func(_ *Config, d *Dependencies) {
		d.Routing = []route.Option{route.InstructionsFrom(time.Now().Add(-time.Hour))}
	})
	run.begin()
	var sent []uint64
	for _, kind := range []string{native.AgentInputInstruction, native.AgentInputControl} {
		subject, err := native.AgentInputSubject("acme", a, kind)
		if err != nil {
			t.Fatal(err)
		}
		sent = append(sent, rig.publish(subject, kind))
	}
	mail := rig.mail(a, "ordinary mail")
	rig.passed(mail)
	if got := sourcesOf(rig.copies(a)); !slices.Equal(got, sent) {
		t.Errorf("the replaced session has copies of %v, want the daemon's messages %v", got, sent)
	}
	if got := sourcesOf(rig.copies(b)); !slices.Equal(got, []uint64{mail}) {
		t.Errorf("its successor has copies of %v, want the ordinary mail %d alone", got, mail)
	}
	records := replaced{a: {HandedOver: true, LogID: rig.logID, Handover: 3, Change: 1}}
	if waits, err := rig.handovers(rig.states, records).IsUnfinished(rig.ctx, []string{a}); err != nil || waits {
		t.Errorf("unread instructions of a replaced session hold its successor: %v %v", waits, err)
	}
}

func TestEndsLeadDirectMailWhereTheyShould(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	ended, before, a, back := rig.name(0), rig.name(1), rig.name(2), rig.name(3)
	for _, session := range []string{ended, before, a, back} {
		rig.list(session, topic)
	}
	rig.handover(before, ended, nil)
	rig.entry(fanouttest.FixtureListEntry{Session: ended, Kind: route.EntryOwnEnd, Change: 1}, nil)
	rig.handover(a, back, nil)
	rig.entry(fanouttest.FixtureListEntry{Session: back, Kind: route.EntryMoveBackEnd, Change: 1}, nil)
	run := rig.runner(rig.take("first"), nil)
	run.begin()
	toEnded := []uint64{rig.mail(ended, "direct"), rig.publish(childOf(ended), "to a child"), rig.mail(before, "to the session it replaced")}
	rig.publish(topic, "to a topic of the last lists")
	rig.mail(back, "to a session that moved back")
	toA := rig.mail(a, "to a session whose successor moved back")
	rig.passed(toA)
	for session, want := range map[string][]uint64{ended: toEnded, before: nil, a: {toA}, back: nil} {
		if got := sourcesOf(rig.copies(session)); !slices.Equal(got, want) {
			t.Errorf("after the ends %s has copies of %v, want %v", map[string]string{ended: "the ended session", before: "the session it replaced", a: "the session whose successor moved back", back: "the session that moved back"}[session], got, want)
		}
	}
}

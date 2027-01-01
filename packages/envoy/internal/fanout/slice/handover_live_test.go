//go:build natslive && unix

package slice

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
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

type replaced map[string]Replaced

func (r replaced) Replaced(_ context.Context, session string) (Replaced, error) {
	record, ok := r[session]
	if !ok {
		return Replaced{}, errors.New("the record cannot be read")
	}
	return record, nil
}

func (r *rig) handovers(served Served, records ReplacedReader) Handovers {
	r.t.Helper()
	mail, err := copywrite.NewMailboxes(r.js, native.MailboxStream, r.js.Options().DefaultTimeout)
	if err != nil {
		r.t.Fatal(err)
	}
	return Handovers{Served: served, Records: records, Mailboxes: mail, Owed: func(mark native.FanoutBehind) uint64 { return mark.LogSeq }}
}

func TestAReplacedSessionIsUnfinishedUntilItsMailIsStoredAndHandled(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	a := rig.name(0)
	rig.list(a)
	handled := rig.storedCopy(a, 0, 1, messageID)
	run := rig.served(rig.take("first"), nil)
	run.begin()
	rig.passed(1)
	rig.capMailboxes(1)
	owed := rig.mail(a, "refused before the handover")
	mark := rig.markOf(a)
	handover := rig.handover(a, rig.foreign(), nil)
	signIn := rig.mail(rig.foreign(), "the last sign-in")
	rig.passed(signIn)
	record := Replaced{HandedOver: true, LogID: rig.logID, Handover: handover, SignIn: signIn, Change: 1, Place: handled}
	unfinished := func(what string, want bool, set func(*Replaced)) {
		t.Helper()
		record := record
		if set != nil {
			set(&record)
		}
		waits, err := rig.handovers(rig.states, replaced{a: record}).IsUnfinished(rig.ctx, []string{a})
		if err != nil || waits != want {
			t.Errorf("%s: mail waits = %v (%v), want %v", what, waits, err, want)
		}
	}
	unfinished("a behind mark below the handover", true, func(r *Replaced) { r.Place = 1 << 40 })
	unfinished("a name that has a list again", false, func(r *Replaced) { r.HandedOver = false })
	unfinished("a mark of an earlier stay counts for nothing", false, func(r *Replaced) { r.Change, r.Place = 2, 1<<40 })
	rig.capMailboxes(-1)
	testwait.Until(t, "the mark to end", func() (bool, bool) { return true, !rig.hasMark(a) })
	stored := rig.copies(a)
	newest := stored[len(stored)-1]
	if newest.header.LogSeq != owed || mark.LogSeq != owed {
		t.Fatalf("the mark was at %d and the newest copy is of %d, want %d", mark.LogSeq, newest.header.LogSeq, owed)
	}
	unfinished("a stored copy that nobody has handled", true, nil)
	unfinished("a copy that the session has handled", false, func(r *Replaced) { r.Place = newest.seq })
	unfinished("a copy that a successor has handled", false, func(r *Replaced) { r.OthersPlace = newest.seq })
	unfinished("a sign-in above the place", true, func(r *Replaced) { r.Place, r.SignIn = newest.seq, rig.place().LogSeq+1 })
	unfinished("a number of another log", true, func(r *Replaced) { r.Place, r.LogID = newest.seq, "another" })
	if waits, err := rig.handovers(rig.states, replaced{}).IsUnfinished(rig.ctx, []string{a}); err == nil || !waits {
		t.Errorf("a record that cannot be read gave %v and %v, want waiting mail and the error", waits, err)
	}
	frontier, err := rig.handovers(rig.states, nil).Frontier(rig.ctx, a, 1)
	if place := rig.place(); err != nil || frontier != (Position{LogID: place.LogID, LogSeq: place.LogSeq}) {
		t.Errorf("without a mark the frontier is %+v (%v), want the log place %d", frontier, err, place.LogSeq)
	}
}

type afterFirstRead struct {
	Served
	once *sync.Once
	then func()
}

func (s afterFirstRead) ReadPlace(ctx context.Context, slice int) (native.FanoutPlace, uint64, error) {
	place, revision, err := s.Served.ReadPlace(ctx, slice)
	s.once.Do(s.then)
	return place, revision, err
}

func (s afterFirstRead) ReadBehind(ctx context.Context, slice int, session string) (native.FanoutBehind, uint64, error) {
	mark, revision, err := s.Served.ReadBehind(ctx, slice, session)
	s.once.Do(s.then)
	return mark, revision, err
}

func TestAMarkThatComesBetweenTheTwoReadsLeavesTheSessionUnfinished(t *testing.T) {
	rig := newRig(t)
	a := rig.name(0)
	rig.list(a)
	owed := rig.mail(a, "owed")
	handover := rig.handover(a, rig.foreign(), nil)
	start := rig.start("first")
	start.Place.LogSeq, start.Place.LogAt = 1, 1
	if answer, err := rig.states.WritePlace(rig.ctx, rig.slice, start.Place, start.Owner); err != nil || answer.Outcome != state.Stored {
		t.Fatalf("the first place: %+v %v", answer, err)
	}
	raw, err := rig.raw.GetMsg(bus.Stream, owed, nats.Context(rig.ctx))
	if err != nil {
		t.Fatal(err)
	}
	race := afterFirstRead{Served: rig.states, once: new(sync.Once), then: func() {
		if answer, err := rig.states.WriteBehind(rig.ctx, rig.slice, a, rig.owedMark(a, owed), start.Owner); err != nil || answer.Outcome != state.Stored {
			t.Errorf("the mark: %+v %v", answer, err)
		}
		place := start.Place
		place.LogSeq, place.LogAt = handover, raw.Time.UnixNano()
		if answer, err := rig.states.WritePlace(rig.ctx, rig.slice, place, start.Owner); err != nil || answer.Outcome != state.Stored {
			t.Errorf("the later place: %+v %v", answer, err)
		}
	}}
	records := replaced{a: {HandedOver: true, LogID: rig.logID, Handover: handover, Change: 1}}
	if waits, err := rig.handovers(race, records).IsUnfinished(rig.ctx, []string{a}); err != nil || !waits {
		t.Fatalf("a mark and a later place that came between the two reads gave waiting mail = %v (%v), want true", waits, err)
	}
}

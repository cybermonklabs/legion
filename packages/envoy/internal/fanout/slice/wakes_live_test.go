//go:build natslive && unix

package slice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/notice"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

const (
	openLane = "notifications.legion.open.wake"
	shutLane = "private.SHUT.notifications.legion.wake"
)

type wakeRig struct {
	*rig
	clock *clocktest.Fake

	mu         sync.Mutex
	handled    map[string]uint64
	unreadable map[string]bool
	projects   map[string]string
}

func newWakeRig(t *testing.T) *wakeRig {
	t.Helper()
	w := &wakeRig{rig: newRig(t), clock: clocktest.New(time.Now().Add(-time.Hour).Truncate(time.Millisecond)),
		handled: map[string]uint64{}, unreadable: map[string]bool{}, projects: map[string]string{}}
	presences := w.cluster.CreateKeyValue(t, w.conn, &nats.KeyValueConfig{Bucket: native.PresenceBucket, Replicas: 3})
	record, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: time.Now().Add(-3 * time.Hour), Previous: time.Now().Add(-30 * time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := presences.Put(native.ReadServiceKey, record); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *wakeRig) with(change func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	change()
}

func (w *wakeRig) Recorded(_ context.Context, session string) (Recorded, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.unreadable[session] {
		return Recorded{}, errors.New("the record cannot be read")
	}
	record := Recorded{OthersPlace: w.handled[session]}
	for _, list := range slices.Backward(w.entriesNow()) {
		if list.Entry.Session == session {
			record.Newest = &list.Entry
			break
		}
	}
	return record, nil
}

func (w *wakeRig) project(_ context.Context, session string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	project, known := w.projects[session]
	if !known {
		return "", fmt.Errorf("the project of %s is not known", session)
	}
	return project, nil
}

func privateProjects() ([]string, error) { return []string{"SHUT"}, nil }

func (w *wakeRig) wakes(border time.Time) func(*Config, *Dependencies) {
	return func(_ *Config, d *Dependencies) {
		d.Routing = []route.Option{route.InstructionsFrom(time.Now().Add(-2 * time.Hour))}
		d.Wakes = &Wakes{Publisher: w.js, Presences: notice.NewReader(w.js), Records: w, Project: w.project, PrivateProjects: privateProjects, Border: border, Clock: w.clock}
	}
}

func (w *wakeRig) told(kind string) map[string][]string {
	w.t.Helper()
	log, err := storeOf(w.ctx, w.js, bus.Stream)
	if err != nil {
		w.t.Fatal(err)
	}
	told := map[string][]string{}
	for seq := log.first; seq <= log.last; seq++ {
		raw, err := w.raw.GetMsg(bus.Stream, seq, nats.Context(w.ctx))
		if err != nil {
			w.t.Fatal(err)
		}
		if !strings.HasSuffix(raw.Subject, ".wake") {
			continue
		}
		var envelope contracts.Envelope
		var report struct{ Kind, Session string }
		if err := errors.Join(json.Unmarshal(raw.Data, &envelope), json.Unmarshal([]byte(envelope.Payload), &report)); err != nil {
			w.t.Fatal(err)
		}
		if report.Kind == kind {
			told[raw.Subject] = append(told[raw.Subject], report.Session)
		}
	}
	for _, sessions := range told {
		slices.Sort(sessions)
	}
	return told
}

func (w *wakeRig) wantTold(kind, what string, want map[string][]string) {
	w.t.Helper()
	for _, sessions := range want {
		slices.Sort(sessions)
	}
	holds := func(got map[string][]string) bool { return maps.EqualFunc(got, want, slices.Equal) }
	got := testwait.Until(w.t, what, func() (map[string][]string, bool) {
		got := w.told(kind)
		return got, holds(got) || w.t.Failed()
	})
	if !holds(got) {
		w.t.Errorf("%s: the lanes hold %v, want %v", what, got, want)
	}
}

func (w *wakeRig) instruct(session string) uint64 {
	w.t.Helper()
	subject, err := native.AgentInputSubject("open", session, native.AgentInputInstruction)
	if err != nil {
		w.t.Fatal(err)
	}
	return w.publish(subject, "an instruction to "+session)
}

func (w *wakeRig) lookAgain() {
	w.t.Helper()
	next := w.clock.Now().Add(time.Minute)
	w.clock.AwaitArmedWhere(w.t, "the looks to end", func(armed []time.Time) bool { return len(armed) == 1 && armed[0].Equal(next) })
	w.clock.Set(next)
}

func TestAnAbsentSessionIsWokenForTheUnreadMailOfEachMailboxThatLeadsToIt(t *testing.T) {
	w := newWakeRig(t)
	w.begun()
	absent, shut, live, done := w.name(0), w.name(1), w.name(2), w.name(3)
	replaced, heir, instructed, next, back, lost := w.name(4), w.name(5), w.name(6), w.name(7), w.name(8), w.name(9)
	alone, stray := w.name(10), w.name(11)
	w.with(func() {
		for _, session := range []string{absent, live, done, replaced, heir, instructed, next, back, lost} {
			w.projects[session] = "open"
		}
		w.projects[shut], w.projects[alone] = "shut", ""
		w.unreadable[lost] = true
	})
	if _, err := presence.Write(w.ctx, w.conn, live, native.Presence{SessionID: live, ClientInstanceID: "4f1c2b7e-8a7f-4b63-9f0b-0d2f5c1f7a10"}); err != nil {
		t.Fatal(err)
	}
	former := w.runner(w.take("first"), w.wakes(time.Time{}))
	former.begin()
	for _, session := range []string{absent, shut, live, done, replaced, heir, instructed, next, back, lost, alone, stray} {
		w.list(session)
	}
	for _, session := range []string{absent, shut, live, done, replaced, back, lost, alone, stray} {
		w.mail(session, "to "+session)
	}
	w.instruct(replaced)
	w.instruct(instructed)
	w.handover(replaced, heir, nil)
	w.handover(instructed, next, nil)
	last := w.entry(fanouttest.FixtureListEntry{Session: back, Kind: route.EntryMoveBackEnd, Change: 1}, nil)
	w.passed(last)
	copies := w.copies(done)
	w.with(func() { w.handled[done] = copies[len(copies)-1].seq })
	former.stop()

	run := w.runner(w.take("second"), w.wakes(time.Time{}))
	run.begin()
	w.clock.AwaitArmedAt(t, "the first looks", w.clock.Now().Add(time.Minute))
	w.clock.Advance(time.Minute)
	open := []string{absent, heir}
	woken := map[string][]string{bus.LegionWakeTopic: append([]string{alone}, open...), openLane: open, shutLane: {shut}}
	w.wantTold("agent_message", "a wake for the absent sessions alone", woken)

	w.with(func() {
		delete(w.unreadable, lost)
		delete(w.handled, done)
		w.projects[stray] = "open"
	})
	w.passed(w.mail(heir, "the heir's own"))
	w.lookAgain()
	open = append(open, lost, heir, stray)
	woken = map[string][]string{bus.LegionWakeTopic: append([]string{alone}, open...), openLane: open, shutLane: {shut}}
	w.wantTold("agent_message", "one wake for a record and a project that can be read again and one for the heir's own mailbox", woken)
}

func TestTheRowOwesTheFirstListsNoticeUntilItIsAccepted(t *testing.T) {
	w := newWakeRig(t)
	w.begun()
	session := w.name(0)
	former := w.runner(w.take("first"), w.wakes(time.Time{}))
	former.begin()
	list := w.list(session)
	w.passed(list)
	row, _ := w.row(session)
	if want := (&native.FanoutListID{LogSeq: list, WriteID: writeID(1)}); !reflect.DeepEqual(row.ReadyOwed, want) {
		t.Fatalf("with the place past the first list the row owes %+v, want %+v", row.ReadyOwed, want)
	}
	w.passed(w.list(session, topic))
	former.stop()

	border := time.Now()
	run := w.runner(w.take("second"), w.wakes(border))
	run.begin()
	w.passed(w.mail(session, "after the border"))
	w.clock.AwaitArmedAt(t, "the next try of the refused notice", w.clock.Now().Add(5*time.Second))
	if row, _ := w.row(session); row.ReadyOwed == nil || row.ReadyOwed.LogSeq != list {
		t.Fatalf("the row owes %+v before the notice was accepted, want the first list at %d", row.ReadyOwed, list)
	}
	w.with(func() { w.projects[session] = "open" })
	w.clock.Advance(5 * time.Second)
	w.wantTold(listenerwire.DeliveryReadyKind, "the notice on the project's own lane alone", map[string][]string{openLane: {session}})
	testwait.Until(t, "the row to owe no notice", func() (native.FanoutRow, bool) {
		row, _ := w.row(session)
		return row, row.ReadyOwed == nil
	})

	run.stop()
	w.forgetRow(session)
	again := w.runner(w.take("third"), w.wakes(border))
	again.begin()
	w.passed(w.mail(session, "after the row is lost"))
	w.wantTold(listenerwire.DeliveryReadyKind, "the notice again from the row that was made anew", map[string][]string{openLane: {session, session}})
	if row, _ := w.row(session); !slices.Contains(reasonsOf(t, w.rig, session), native.FanoutGapRowLost) {
		t.Fatalf("the row is %+v without a word that the one before was lost", row)
	}
}

func TestARefusedWakeHoldsThePlaceAtItsCauseUntilItIsAccepted(t *testing.T) {
	run := New(Config{}, Dependencies{Wakes: &Wakes{}})
	c := run.core
	c.logID, c.front = "log", newFrontier(native.FanoutPlace{LogID: "log"})
	before, cause := c.front.add(1, 100, 1), c.front.add(2, 200, 1)
	told := func() {
		for _, event := range run.queue.take() {
			event()
		}
	}
	c.front.complete(cause)
	wake := notice.Copy{Session: "ses_a", LogID: "log", LogSeq: 2}
	c.wakes.WakeOwed(wake)
	told()
	c.front.complete(before)
	if at := c.front.p.LogSeq; at != 1 {
		t.Fatalf("the place goes to %d while the wake for message 2 is refused, want 1", at)
	}
	c.wakes.WakeDone(wake)
	told()
	if at := c.front.p.LogSeq; at != 2 {
		t.Fatalf("the place stands at %d after the wake was accepted, want 2", at)
	}
}

func TestAnAbsentSessionIsWokenForACopyThatNobodyCanRead(t *testing.T) {
	w := newWakeRig(t)
	w.servedOnce(2)
	named, unnamed, heir := w.name(0), w.name(1), w.name(2)
	w.with(func() { w.projects[named], w.projects[unnamed], w.projects[heir] = "open", "open", "open" })
	passed := w.place().LogSeq
	inRow := w.storedCopy(named, w.copies(named)[0].seq, passed, messageID)
	row, _ := w.row(named)
	row.Copy = inRow
	w.put(w.rowKey(named), row)
	above := w.storedCopy(unnamed, w.copies(unnamed)[0].seq, passed, messageID)
	w.forgetRow(unnamed)
	w.putPlace(w.placeAt(passed))

	run := w.ownerReading("second", w.listedAlone("newest", inRow, above))
	w.wakes(time.Time{})(&run.cfg, &run.d)
	run.Runner = New(run.cfg, run.d)
	run.begin()
	w.list(heir)
	w.instruct(named)
	w.handover(named, heir, nil)
	w.passed(w.list(unnamed))
	for session, damaged := range map[string]uint64{named: inRow, unnamed: above} {
		testwait.Until(t, "the row to name what stands behind the damaged copy", func() (uint64, bool) {
			row, _ := w.row(session)
			return row.Copy, row.Copy > damaged
		})
	}
	w.clock.AwaitArmedAt(t, "the first looks", w.clock.Now().Add(time.Minute))
	w.clock.Advance(time.Minute)
	open := []string{unnamed, heir}
	w.wantTold("agent_message", "a wake for each session whose damaged copy the look or the writer found", map[string][]string{bus.LegionWakeTopic: open, openLane: open})
}

func TestADirectMessageWakesASessionWithoutAListOnceAlsoUnderANewOwner(t *testing.T) {
	w := newWakeRig(t)
	w.begun()
	never, aged, back, stray, unknown, listed := w.name(0), w.name(1), w.name(2), w.name(3), w.name(4), w.name(5)
	w.with(func() {
		w.projects[never], w.projects[aged], w.projects[back], w.projects[stray], w.projects[listed] = "open", "open", "shut", "", "open"
	})
	former := w.runner(w.take("first"), w.wakes(time.Time{}))
	former.begin()
	w.list(listed)
	w.list(aged)
	w.list(back)
	w.passed(w.entry(fanouttest.FixtureListEntry{Session: back, Kind: route.EntryMoveBackEnd, Change: 1}, nil))
	former.stop()

	start := w.take("second")
	for i := range start.Lists {
		if entry := &start.Lists[i].Entry; entry.Session == aged {
			entry.StoredAt = time.Now().Add(-73 * time.Hour).UnixNano()
		}
	}
	second := w.runner(start, w.wakes(time.Time{}))
	second.begin()
	for _, session := range []string{never, aged, back, stray} {
		w.passed(w.mail(session, "to "+session))
	}
	open := []string{never, aged}
	w.wantTold("agent_message", "a wake for each one that a project names", map[string][]string{bus.LegionWakeTopic: open, openLane: open, shutLane: {back}})

	held := w.mail(unknown, "to one whose project nobody can tell yet")
	after := w.mail(listed, "after it")
	w.untilEntries(listed, jsonNumber(after))
	w.clock.AwaitArmedAt(t, "the next try of the wake", w.clock.Now().Add(5*time.Second))
	standing := testwait.Until(t, "the message after it to hold nothing", func() (uint64, bool) {
		place, err := asked(w.ctx, second.Runner, func() uint64 {
			if work := second.core.front.at(after); work != nil && work.open > 0 {
				return 0
			}
			return second.core.front.p.LogSeq
		})
		return place, err == nil && place != 0
	})
	if standing >= held {
		t.Fatalf("the place stands at %d while the wake for message %d is open, want it below", standing, held)
	}
	second.stop()
	w.with(func() { w.projects[unknown] = "open" })
	w.runner(w.take("third"), w.wakes(time.Time{})).begin()
	w.passed(after)
	open = append(open, unknown)
	w.wantTold("agent_message", "the wake that the former owner owed, and no other one again", map[string][]string{bus.LegionWakeTopic: open, openLane: open, shutLane: {back}})
}

func TestAFullWindowFreesThePlaceFromTheWakesInItsLowerHalf(t *testing.T) {
	c := New(Config{Window: 4}, Dependencies{Wakes: &Wakes{}}).core
	c.logID, c.front = "log", newFrontier(native.FanoutPlace{LogID: "log"})
	wake := func(work *logWork) {
		c.wakes.withoutList("ses_a", route.Message{LogID: "log", Seq: work.seq}, work)
		c.front.complete(work)
	}
	first := c.front.add(1, 1, 1)
	c.front.add(2, 2, 0)
	c.front.add(3, 3, 0)
	wake(c.front.add(4, 4, 1))
	for _, step := range []struct {
		while      string
		read, want uint64
		then       func()
	}{
		{"the window is not full", 3, 0, func() {}},
		{"another write of message 1 is open", 4, 0, func() { wake(first) }},
		{"only the wakes for messages 1 and 4 are open", 4, 3, func() {}},
	} {
		c.read = step.read
		c.makeRoom()
		if at := c.front.p.LogSeq; at != step.want {
			t.Fatalf("while %s the place stands at %d, want %d", step.while, at, step.want)
		}
		step.then()
	}
}

func TestAWakeThatCannotGoOutStopsNoCopyOnceTheWindowIsFull(t *testing.T) {
	w := newWakeRig(t)
	w.begun()
	unknown, listed := w.name(0), w.name(1)
	const window = 4
	run := w.runner(w.take("first"), func(cfg *Config, d *Dependencies) {
		cfg.Window = window
		w.wakes(time.Time{})(cfg, d)
	})
	run.begin()
	w.passed(w.list(listed))
	w.mail(unknown, "to one whose project nobody can tell yet")
	var last uint64
	var want []string
	for i := range 2 * window {
		last = w.mail(listed, fmt.Sprintf("copied beside the open wake %d", i))
		want = append(want, jsonNumber(last))
		w.untilEntries(listed, want...)
	}
	w.passed(last)
	w.with(func() { w.projects[unknown] = "open" })
	w.clock.Advance(5 * time.Second)
	w.wantTold("agent_message", "the wake that no longer holds the place", map[string][]string{bus.LegionWakeTopic: {unknown}, openLane: {unknown}})
}

func TestWhatTheLogHeldBeforeTheFirstStartWakesNobody(t *testing.T) {
	w := newWakeRig(t)
	early, late := w.name(0), w.name(1)
	w.with(func() { w.projects[early], w.projects[late] = "open", "open" })
	before := w.mail(early, "before fan-out ever ran")
	start := w.take("first")
	if start.Place.LogSeq >= before {
		t.Fatalf("the first start begins at %d, want it below message %d", start.Place.LogSeq, before)
	}
	w.runner(start, w.wakes(time.Time{})).begin()
	w.passed(w.mail(late, "after the first start"))
	want := map[string][]string{bus.LegionWakeTopic: {late}, openLane: {late}}
	if got := w.told("agent_message"); !maps.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("the lanes hold %v, want %v: a wake for the message after the first start alone", got, want)
	}
}

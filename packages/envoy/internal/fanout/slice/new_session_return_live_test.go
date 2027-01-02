//go:build natslive && unix

package slice

import (
	"cmp"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAReturnAfterTheListHasEndedGetsTheDirectMailThatWaited(t *testing.T) {
	for _, c := range []struct {
		name    string
		absence func(rig *rig, run *served, sessions []string, stands uint64) *served
		gaps    []string // the one after the mail from before the absence, and the one after the mail from it
	}{
		{"its_owner_ran_all_along", func(rig *rig, run *served, sessions []string, stands uint64) *served {
			run.ageLists(rig, sessions, time.Now().Add(-absence))
			rig.endLogBelow(stands)
			return run
		}, []string{native.FanoutGapListChainBroken, ""}},
		{"an_owner_that_read_its_old_list", func(rig *rig, run *served, sessions []string, stands uint64) *served {
			run.stop()
			rig.ageLists(sessions, time.Now().Add(-absence))
			rig.endLogBelow(stands)
			return rig.begins("second")
		}, []string{native.FanoutGapRowLost, ""}},
		{"an_owner_after_its_record_had_gone", func(rig *rig, run *served, sessions []string, stands uint64) *served {
			run.stop()
			rig.ageLists(sessions, time.Now().Add(-absence))
			rig.endLogBelow(stands)
			rig.keeping.Lock()
			rig.stored = nil
			rig.keeping.Unlock()
			return rig.begins("second")
		}, []string{native.FanoutGapRowLost, ""}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newRig(t)
			from := look.Known{LogID: rig.logID, Seq: rig.mail(rig.foreign(), "settled on the old path")}
			stayed, moved, again := rig.name(0), rig.name(1), rig.name(2)
			sessions := []string{stayed, moved, again}
			change, starts := map[string]uint64{stayed: 2, moved: 2, again: 2}, map[string]uint64{moved: from.Seq, again: from.Seq}
			list := func(write int) {
				for _, session := range sessions {
					header := nats.Header{}
					if start := starts[session]; start != 0 {
						header.Set(fromHeader, from.LogID+"/"+jsonNumber(start))
					}
					header[fanouttest.FixtureListWriteHeader] = []string{writeID(write)}
					rig.writes[session] = 0
					rig.entry(fanouttest.FixtureListEntry{Session: session, Kind: route.EntryList, Change: change[session]}, header)
				}
			}
			want := map[string][]string{}
			mail := func(text string) (last uint64) {
				for _, session := range sessions {
					last = rig.mail(session, text)
					want[session] = append(want[session], jsonNumber(last))
				}
				return last
			}
			run := rig.begins("first")
			list(1)
			stands := rig.mail(rig.foreign(), "the first message that stands")
			before := mail("before the absence")
			for _, session := range sessions {
				rig.untilEntries(session, want[session]...)
			}
			rig.passed(before)
			run = c.absence(rig, run, sessions, stands)
			away := mail("while it is away, and for the one that moves again on the old path")
			rig.passed(away)
			change[again], starts[again] = 4, away
			list(99)
			mail("after the return")
			for _, session := range sessions {
				told := []string{want[session][0], c.gaps[0], want[session][1], c.gaps[1], want[session][2]}
				if session == again {
					told[2] = ""
				}
				rig.untilEntries(session, slices.DeleteFunc(told, func(entry string) bool { return entry == "" })...)
			}
		})
	}
}

func TestARowNamesNoLaterListThanTheStartThatIsNotMarkedYet(t *testing.T) {
	rig := newRig(t)
	name := rig.name(0)
	list := func(write, before int) uint64 {
		rig.writes[name] = before
		return rig.entry(fanouttest.FixtureListEntry{Session: name, Kind: route.EntryList, Change: 1}, nats.Header{fanouttest.FixtureListWriteHeader: {writeID(write)}})
	}
	run := rig.served(rig.take("first"), nil)
	counted, release := make(chan string, 2), make(chan struct{}, 1)
	release <- struct{}{}
	var once sync.Once
	defer once.Do(func() { close(release) })
	run.holds.afterCount = func(session string) {
		counted <- session
		<-release
	}
	run.begin()
	list(1, 0)
	testwait.Receive(t, "the count of the new session's mail", counted)
	before := rig.mail(name, "before the absence")
	rig.untilEntries(name, jsonNumber(before))
	rig.passed(before)
	run.ageLists(rig, []string{name}, time.Now().Add(-absence))
	away := rig.mail(name, "while it is away")
	returned := list(50, 0)
	testwait.Receive(t, "the count of the returning session's mail", counted)
	list(51, 50)
	run.reads(rig.mail(rig.foreign(), "after both lists"))
	rig.untilEntries(name, jsonNumber(before), native.FanoutGapListChainBroken)
	run.untilSession(name, "the later list's row to be stored or to wait", func(s *session) bool { return s.sent == nil && !s.writing })
	row, _ := rig.row(name)
	run.kill()
	once.Do(func() { close(release) })
	testwait.Receive(t, "the first owner to end", run.ended)
	if row.List == nil || row.List.LogSeq != returned {
		t.Errorf("before its start is marked the row of a returning session names the list %+v, want the one at %d, beside which it still names the one that ended", row.List, returned)
	}
	rig.begins("second")
	rig.untilEntries(name, jsonNumber(before), native.FanoutGapListChainBroken, jsonNumber(away), jsonNumber(rig.mail(name, "after the return")))
}

func TestAReturnThatNamesItsMoveAgainLeavesTheNoteOfTheMove(t *testing.T) {
	rig := newRig(t)
	from := look.Known{LogID: rig.logID, Seq: rig.mail(rig.foreign(), "settled on the old path")}
	name := rig.name(0)
	run := rig.begins("first")
	moved := rig.moved(name, 2, from, topic)
	before := rig.mail(name, "before the absence")
	rig.untilEntries(name, jsonNumber(before))
	rig.passed(before)
	run.ageLists(rig, []string{name}, time.Now().Add(-absence))
	away := rig.mail(name, "while it is away")
	rig.writes[name] = 0
	rig.entry(fanouttest.FixtureListEntry{Session: name, Kind: route.EntryList, Topics: []string{topic}, Change: 2},
		nats.Header{fromHeader: {from.LogID + "/" + jsonNumber(from.Seq)}, fanouttest.FixtureListWriteHeader: {writeID(99)}})
	after := rig.mail(name, "after the return")
	rig.untilEntries(name, jsonNumber(before), native.FanoutGapListChainBroken, jsonNumber(away), jsonNumber(after))
	rig.passed(after)
	if row, _ := rig.row(name); row.FromChange != 2 || row.FromListLogSeq != moved {
		t.Errorf("after the return the row notes the move in the stay %d at the list %d, want 2 and %d", row.FromChange, row.FromListLogSeq, moved)
	}
}

func TestAReturnTellsOfItsSubagentsMailFromTheAbsenceAndANewMoveDoesNot(t *testing.T) {
	rig := newRig(t)
	from := look.Known{LogID: rig.logID, Seq: rig.mail(rig.foreign(), "settled on the old path")}
	back, again := rig.name(0), rig.name(1)
	list := func(write int, name string, change, start uint64) {
		rig.writes[name] = 0
		rig.entry(fanouttest.FixtureListEntry{Session: name, Kind: route.EntryList, Change: change},
			nats.Header{fromHeader: {from.LogID + "/" + jsonNumber(start)}, fanouttest.FixtureListWriteHeader: {writeID(write)}})
	}
	run := rig.begins("first")
	before := map[string]uint64{}
	for _, name := range []string{back, again} {
		list(1, name, 2, from.Seq)
		before[name] = rig.mail(name, "before the absence")
		rig.untilEntries(name, jsonNumber(before[name]))
	}
	rig.passed(before[again])
	run.ageLists(rig, []string{back, again}, time.Now().Add(-absence))
	rig.publish(childOf(back), "a reply while its agent is away")
	replied := rig.publish(childOf(again), "a reply that the old way delivers")
	rig.passed(replied)
	list(99, back, 2, from.Seq)
	list(99, again, 4, replied)
	rig.untilEntries(back, jsonNumber(before[back]), native.FanoutGapSubagentMailBeforeList, native.FanoutGapListChainBroken, jsonNumber(rig.mail(back, "after the return")))
	rig.untilEntries(again, jsonNumber(before[again]), native.FanoutGapListChainBroken, jsonNumber(rig.mail(again, "after the return")))
}

func TestAReturnWithMailStillInLine(t *testing.T) {
	for _, c := range []struct {
		name              string
		refused, newOwner bool
		want              func(before, first, second, onTopic, away, after string) []string
	}{
		{"refused", true, false, func(before, first, second, onTopic, away, after string) []string {
			return []string{before, first, second, onTopic, away, native.FanoutGapListChainBroken, after}
		}},
		{"refused_and_a_new_owner", true, true, func(before, first, second, onTopic, away, after string) []string {
			return []string{before, native.FanoutGapStoodStill, first, second, onTopic, away, native.FanoutGapListChainBroken, after}
		}},
		{"on_its_way", false, false, func(before, first, second, _, away, after string) []string {
			return []string{before, first, second, native.FanoutGapListChainBroken, away, after}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newRig(t)
			name := rig.name(0)
			list := func(write int, topics ...string) uint64 {
				rig.writes[name] = 0
				return rig.entry(fanouttest.FixtureListEntry{Session: name, Kind: route.EntryList, Topics: topics, Change: 1}, nats.Header{fanouttest.FixtureListWriteHeader: {writeID(write)}})
			}
			slow := &slowWriter{}
			run := rig.served(rig.take("first"), func(_ *Config, d *Dependencies) { slow.Writer, d.Writer = d.Writer, slow })
			run.begin()
			list(1, topic)
			before := rig.publish(topic, "before the absence")
			rig.untilEntries(name, jsonNumber(before))
			if c.refused {
				rig.capMailboxes(1)
			} else {
				slow.waits(true)
			}
			first, second := rig.publish(topic, "on a topic that the new list does not name"), rig.publish(topic, "on it again")
			if c.refused {
				testwait.Until(t, "the mark of the refused copy", func() (bool, bool) { has := rig.hasMark(name); return has, has })
			} else {
				run.untilSession(name, "one copy to be on its way and one behind it", func(s *session) bool { return s.sent != nil && len(s.open) == 2 })
			}
			ended := time.Unix(0, rig.logTime(second)+1).Add(-look.Kept)
			if c.newOwner {
				rig.passed(second)
				run.stop()
				rig.ageLists([]string{name}, ended)
				run = rig.begins("second")
			} else {
				run.ageLists(rig, []string{name}, ended)
			}
			onTopic := rig.publish(topic, "on the topic, while it is away")
			away := rig.mail(name, "while it is away")
			list(99)
			if c.refused {
				rig.passed(rig.mail(rig.foreign(), "the new list is in force"))
				rig.capMailboxes(-1)
			} else {
				run.untilSession(name, "the first list to wait for the copies", func(s *session) bool { return s.starting() != nil && !s.starting().asked })
				slow.waits(false)
			}
			after := rig.mail(name, "after the return")
			rig.untilEntries(name, c.want(jsonNumber(before), jsonNumber(first), jsonNumber(second), jsonNumber(onTopic), jsonNumber(away), jsonNumber(after))...)
		})
	}
}

func TestATopicOfAnEndedListBringsNothingOnceTheMailInLineIsServed(t *testing.T) {
	rig := newRig(t)
	name := rig.name(0)
	run := rig.served(rig.take("first"), nil)
	run.begin()
	rig.list(name, topic)
	before := rig.publish(topic, "before the absence")
	rig.untilEntries(name, jsonNumber(before))
	rig.capMailboxes(1)
	inLine := rig.publish(topic, "refused")
	testwait.Until(t, "the mark of the refused copy", func() (bool, bool) { has := rig.hasMark(name); return has, has })
	run.ageLists(rig, []string{name}, time.Unix(0, rig.logTime(inLine)+1).Add(-look.Kept))
	owed := rig.publish(topic, "after the list has ended, while older mail is owed")
	rig.passed(owed)
	rig.capMailboxes(-1)
	rig.untilEntries(name, jsonNumber(before), jsonNumber(inLine), jsonNumber(owed))
	testwait.Until(t, "the mark to end", func() (bool, bool) { has := rig.hasMark(name); return has, !has })
	rig.passed(rig.publish(topic, "after the mail in line"))
	rig.untilEntries(name, jsonNumber(before), jsonNumber(inLine), jsonNumber(owed))
}

type slowWriter struct {
	Writer

	mu      sync.Mutex
	holds   bool
	waiting []func()
}

func (w *slowWriter) Send(c route.Copy, m route.Message, done func(copywrite.Result)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.holds {
		w.waiting = append(w.waiting, func() { w.Writer.Send(c, m, done) })
		return
	}
	w.Writer.Send(c, m, done)
}

func (w *slowWriter) waits(holds bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.holds = holds
	for _, send := range w.waiting {
		send()
	}
	w.waiting = nil
}

func TestAReplacedSessionThatIsOpenedAgainGetsNothingThatItsSuccessorGot(t *testing.T) {
	rig := newRig(t)
	replaced, next := rig.name(0), rig.name(1)
	run := rig.begins("first")
	rig.list(replaced)
	rig.list(next)
	rig.handover(replaced, next, nil)
	taken := rig.mail(replaced, "while the next one takes its mail")
	rig.untilEntries(next, jsonNumber(taken))
	rig.passed(taken)
	run.stop()
	rig.ageLists([]string{replaced}, time.Unix(0, rig.logTime(taken)+1).Add(-look.Kept))
	waited := rig.mail(replaced, "once the handover has ended")
	rig.writes[replaced] = 0
	rig.entry(fanouttest.FixtureListEntry{Session: replaced, Kind: route.EntryList, Change: 1}, nats.Header{fanouttest.FixtureListWriteHeader: {writeID(99)}})
	after := rig.mail(replaced, "between the list and the count")
	rig.begins("second")
	rig.untilEntries(replaced, native.FanoutGapRowLost, jsonNumber(waited), jsonNumber(after))
	rig.untilEntries(next, jsonNumber(taken))
}

const absence = 73 * time.Hour

func (r *rig) ageLists(sessions []string, stored time.Time) {
	r.t.Helper()
	at := stored.UnixNano()
	r.keeping.Lock()
	defer r.keeping.Unlock()
	for _, session := range sessions {
		row, _ := r.row(session)
		row.List.StoredAt = at
		r.put(r.rowKey(session), row)
		for i := range r.stored {
			if r.stored[i].Entry.Session == session {
				r.stored[i].Entry.StoredAt = at
			}
		}
	}
}

func (s *served) ageLists(r *rig, sessions []string, stored time.Time) {
	r.t.Helper()
	r.ageLists(sessions, stored)
	at, aged := stored.UnixNano(), make(chan int, 1)
	s.core.r.queue.put(func() {
		var entries []route.ListEntry
		for _, name := range sessions {
			session := s.core.sessions[name]
			for i := range session.lists {
				session.lists[i].Entry.StoredAt = at
				entry := session.lists[i].Entry
				entry.FirstSeq, entry.Seq = cmp.Or(entry.FirstSeq, entry.Seq), s.core.applied
				entries = append(entries, entry)
			}
			session.row.List.StoredAt = at
		}
		s.core.route.Load(entries)
		aged <- len(entries)
	})
	if n := testwait.Receive(r.t, "the running slice to age its lists", aged); n != len(sessions) {
		r.t.Fatalf("the running slice holds %d lists of %v, want one of each", n, sessions)
	}
}

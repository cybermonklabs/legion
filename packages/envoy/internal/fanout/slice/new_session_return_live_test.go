//go:build natslive && unix

package slice

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAReturnAfterTheListHasEndedGetsTheDirectMailThatWaited(t *testing.T) {
	for _, c := range []struct {
		name    string
		absence func(rig *rig, run *served, sessions []string) *served
		gap     string
	}{
		{"its_owner_ran_all_along", func(rig *rig, run *served, sessions []string) *served {
			run.ageLists(rig, sessions)
			return run
		}, native.FanoutGapListChainBroken},
		{"an_owner_that_read_its_old_list", func(rig *rig, run *served, sessions []string) *served {
			run.stop()
			rig.ageLists(sessions)
			return rig.begins("second")
		}, native.FanoutGapRowLost},
		{"an_owner_after_its_record_had_gone", func(rig *rig, run *served, sessions []string) *served {
			run.stop()
			rig.ageLists(sessions)
			rig.keeping.Lock()
			rig.stored = nil
			rig.keeping.Unlock()
			return rig.begins("second")
		}, native.FanoutGapRowLost},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newRig(t)
			from := look.Known{LogID: rig.logID, Seq: rig.mail(rig.foreign(), "settled on the old path")}
			stayed, moved := rig.name(0), rig.name(1)
			sessions := []string{stayed, moved}
			headers := map[string]nats.Header{stayed: {}, moved: {fromHeader: {from.LogID + "/" + jsonNumber(from.Seq)}}}
			list := func(write int) {
				for _, session := range sessions {
					header := maps.Clone(headers[session])
					header[fanouttest.FixtureListWriteHeader] = []string{writeID(write)}
					rig.writes[session] = 0
					rig.entry(fanouttest.FixtureListEntry{Session: session, Kind: route.EntryList, Change: 2}, header)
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
			run = c.absence(rig, run, sessions)
			rig.endLogBelow(stands)
			rig.passed(mail("while it is away"))
			list(99)
			mail("after the return")
			for _, session := range sessions {
				rig.untilEntries(session, slices.Insert(want[session], 1, c.gap)...)
			}
		})
	}
}

func TestAReturnWithMailStillInLineIsToldOfWhatWaited(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	list := func(write int, topics ...string) {
		rig.writes[session] = 0
		rig.entry(fanouttest.FixtureListEntry{Session: session, Kind: route.EntryList, Topics: topics, Change: 1}, nats.Header{fanouttest.FixtureListWriteHeader: {writeID(write)}})
	}
	run := rig.begins("first")
	list(1, topic)
	rig.passed(rig.mail(rig.foreign(), "the list is in force"))
	rig.capMailboxes(1)
	inLine := rig.publish(topic, "on a topic that the new list does not name")
	testwait.Until(t, "the mark of the refused copy", func() (bool, bool) { has := rig.hasMark(session); return has, has })
	run.ageLists(rig, []string{session})
	rig.publish(topic, "on the topic, while it is away")
	rig.passed(rig.mail(session, "while it is away"))
	list(99)
	rig.passed(rig.mail(rig.foreign(), "the new list is in force"))
	rig.capMailboxes(-1)
	after := rig.mail(session, "after the return")
	rig.untilEntries(session, native.FanoutGapListChainBroken, jsonNumber(inLine), jsonNumber(after))
}

const absence = 73 * time.Hour

func (r *rig) begins(process string) *served {
	r.t.Helper()
	run := r.served(r.take(process), nil)
	run.begin()
	return run
}

// ageLists makes the sessions' lists older than a list stands, in their rows and in the session records.
func (r *rig) ageLists(sessions []string) {
	r.t.Helper()
	at := time.Now().Add(-absence).UnixNano()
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

// ageLists does the same in the running slice, which keeps its lists and rows in memory.
func (s *served) ageLists(r *rig, sessions []string) {
	r.t.Helper()
	r.ageLists(sessions)
	at, aged := time.Now().Add(-absence).UnixNano(), make(chan int, 1)
	s.core.r.queue.put(func() {
		var entries []route.ListEntry
		for _, name := range sessions {
			session := s.core.sessions[name]
			for i := range session.lists {
				session.lists[i].Entry.StoredAt = at
				entries = append(entries, session.lists[i].Entry)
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

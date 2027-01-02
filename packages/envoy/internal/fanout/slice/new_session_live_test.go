//go:build natslive && unix

package slice

import (
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAFirstListCountsFromTheFirstDirectMailThatWaited(t *testing.T) {
	rig := newRig(t)
	waiting, quiet, late := rig.name(0), rig.name(1), rig.name(2)
	rig.mail(late, "ended before the first list")
	begun := rig.mail(rig.foreign(), "the first message that stands")
	rig.endLogBelow(begun)
	dispatch, err := native.DispatchAgentSubject("ACME", waiting)
	if err != nil {
		t.Fatal(err)
	}
	mail := []string{jsonNumber(rig.mail(waiting, "one")), jsonNumber(rig.publish(dispatch, "two"))}
	rig.publish(topic, "on the topic, from before its first list")
	mail = append(mail, jsonNumber(rig.mail(waiting, "three")))
	counted := make(map[string]native.FanoutBehind)
	var mu sync.Mutex
	run := rig.served(rig.take("first"), nil)
	run.holds.beforeCompare = func(session string) {
		mark, _, err := rig.states.ReadBehind(rig.ctx, rig.slice, session)
		if err != nil {
			t.Error(err)
		}
		mu.Lock()
		defer mu.Unlock()
		counted[session] = mark
	}
	looked := make(chan string, 8)
	run.holds.afterCount = func(session string) { looked <- session }
	run.begin()
	want := map[string][]string{waiting: mail}
	sessions := []string{waiting, quiet, late}
	for _, session := range sessions {
		rig.list(session, topic)
		testwait.Receive(t, "the count of the mail that waits for "+session, looked)
	}
	for _, session := range sessions {
		want[session] = append(want[session], jsonNumber(rig.mail(session, "after its first list")))
	}
	for session, entries := range want {
		rig.untilEntries(session, entries...)
	}
	mu.Lock()
	defer mu.Unlock()
	mark, ok := counted[waiting]
	if len(counted) != 1 || !ok || mark.NewSession == nil {
		t.Fatalf("the counts were stored for %v, want one mark, of %s", counted, waiting)
	}
	if agent, dispatch := mark.NewSession.Counts[0], mark.NewSession.Counts[1]; agent.Count != 2 || dispatch.Count != 1 || mark.NewSession.LogFirst != begun {
		t.Errorf("the mark counts %+v and the log's first number %d, want 2 and 1 messages and %d", mark.NewSession.Counts, mark.NewSession.LogFirst, begun)
	}
}

func TestWaitingMailThatEndsBeforeItsTurnIsToldBeforeTheFirstCopy(t *testing.T) {
	for _, takeover := range []bool{false, true} {
		t.Run(fmt.Sprintf("takeover %v", takeover), func(t *testing.T) {
			rig := newRig(t)
			hurt, whole := rig.name(0), rig.name(1)
			ended := rig.mail(hurt, "ends before its turn")
			mail := map[string][]string{hurt: {jsonNumber(rig.mail(hurt, "stands"))}, whole: {jsonNumber(rig.mail(whole, "stands"))}}
			run := rig.served(rig.take("first"), nil)
			due, release := make(chan string, 8), make(chan struct{})
			var once sync.Once
			defer once.Do(func() { close(release) })
			run.holds.beforeCompare = func(session string) {
				due <- session
				<-release
			}
			run.begin()
			rig.list(hurt)
			rig.list(whole)
			testwait.Receive(t, "the first look at the waiting mail", due)
			testwait.Receive(t, "the second look at the waiting mail", due)
			passing := rig.mail(rig.foreign(), "passes both lists")
			rig.passed(passing)
			rig.endLogBelow(ended + 1)
			if takeover {
				run.passes()
				run.kill()
				once.Do(func() { close(release) })
				testwait.Receive(t, "the first owner to end", run.ended)
				run = rig.served(rig.take("second"), nil)
				run.begin()
			}
			once.Do(func() { close(release) })
			for session := range mail {
				mail[session] = append(mail[session], jsonNumber(rig.mail(session, "after the look")))
			}
			rig.untilEntries(hurt, slices.Insert(mail[hurt], 0, native.FanoutGapBeforeFirstCopy)...)
			rig.untilEntries(whole, mail[whole]...)
			if gaps := gapsOf(t, rig, hurt); len(gaps) != 1 || gaps[0].LastLostLogSeq != ended {
				t.Errorf("the gaps are %+v, want one that names message %d, below the first waiting copy", gaps, ended)
			}
		})
	}
}

func TestANewSessionSetAsideBeforeItsCountGetsTheMailThatWaited(t *testing.T) {
	const window = 8
	rig := newRig(t)
	name := rig.name(0)
	want := []string{jsonNumber(rig.mail(name, "before its first list"))}
	run := rig.served(rig.take("first"), func(cfg *Config, _ *Dependencies) { cfg.Window = window })
	counted, release := make(chan string, 1), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	run.holds.afterCount = func(session string) {
		counted <- session
		<-release
	}
	run.begin()
	list := rig.list(name)
	testwait.Receive(t, "the count of the waiting mail", counted)
	for range window {
		want = append(want, jsonNumber(rig.mail(name, "while its mail is counted")))
	}
	if mark := rig.markOf(name); mark.LogSeq <= list || mark.Reason != native.FanoutBehindCopiesInLine {
		t.Fatalf("with a full window the session is marked from %d for %s, want a number above its list %d", mark.LogSeq, mark.Reason, list)
	}
	run.kill()
	once.Do(func() { close(release) })
	testwait.Receive(t, "the first owner to end", run.ended)
	rig.begins("second")
	rig.untilEntries(name, append(want, jsonNumber(rig.mail(name, "after the takeover")))...)
}

func TestANewOwnerGoesOnWithTheMailThatWaits(t *testing.T) {
	for name, ends := range map[string]bool{"before_the_search_has_ended": false, "before_the_gap_is_stored": true} {
		t.Run(name, func(t *testing.T) {
			rig := newRig(t)
			session, busy := rig.name(0), rig.name(1)
			rig.mail(rig.foreign(), "the log's first, and where the mark stands at first")
			first := rig.mail(session, "the first that waits")
			rig.publish(topic, "on the topic, from before its first list")
			mail := []string{jsonNumber(rig.mail(session, "the next one"))}
			held := make(chan route.Copy, 8)
			run := rig.served(rig.take("first"), func(_ *Config, d *Dependencies) {
				d.Writer = heldWriter{Writer: d.Writer, held: held, holds: func(route.Copy) bool { return true }}
			})
			due, release := make(chan string, 1), make(chan struct{})
			run.holds.beforeCompare = func(session string) {
				due <- session
				<-release
			}
			run.begin()
			rig.list(busy)
			below := rig.mail(busy, "keeps the slice's place below the other list")
			testwait.Receive(t, "the copy that keeps the place", held)
			list := rig.list(session, topic)
			testwait.Receive(t, "the search for the waiting mail", due)
			if ends {
				rig.endLogBelow(first + 1)
				close(release)
				if gap := testwait.Receive(t, "the gap to be handed out", held); gap.Kind != native.SessionLiveGap {
					t.Fatalf("the first owner hands out %+v, want the gap", gap)
				}
			}
			run.passes()
			run.kill()
			if !ends {
				rig.endLogBelow(first)
				close(release)
			}
			testwait.Receive(t, "the first owner to end", run.ended)
			if place := rig.place(); place.LogSeq >= list {
				t.Fatalf("the place is at %d, want it below the list at %d, which the next owner reads again", place.LogSeq, list)
			}
			rig.begins("second")
			mail = append(mail, jsonNumber(rig.mail(session, "after the takeover")))
			if ends {
				rig.untilEntries(session, slices.Insert(mail, 0, native.FanoutGapBeforeFirstCopy)...)
			} else {
				rig.untilEntries(session, slices.Insert(mail, 0, jsonNumber(first))...)
			}
			rig.untilEntries(busy, jsonNumber(below))
		})
	}
}

func TestACountThatARecoveryOfTheLogCutIsTold(t *testing.T) {
	for name, cut := range map[string]bool{"the_log_has_all_that_it_covers": false, "it_goes_past_what_the_log_has_kept": true} {
		t.Run(name, func(t *testing.T) {
			rig := newRig(t)
			rig.servedOnce(0)
			session := rig.name(0)
			mail := []string{jsonNumber(rig.mail(session, "one")), jsonNumber(rig.mail(session, "two"))}
			list := rig.list(session)
			counted := rig.mail(session, "three")
			mail = append(mail, jsonNumber(counted))
			mark := rig.owedMark(session, list)
			mark.LogSeq, mark.ListCountFrom, mark.Reason = 1, 1, native.FanoutBehindMailWaited
			mark.NewSession = &native.FanoutNewSession{LogFirst: 1}
			last := counted
			for range 3 {
				last = rig.mail(rig.foreign(), "passes what was counted")
			}
			if cut {
				counted = last
			}
			for i := range mark.NewSession.Counts {
				mark.NewSession.Counts[i].LastSeq = counted
			}
			mark.NewSession.Counts[0].Count = 3
			rig.standsBehind(session, mark)
			var row native.FanoutRow
			state.ApplyList(&row, native.FanoutListEntry{LogSeq: list, WriteID: mark.ListWriteID, FirstSeq: list, StoredAt: rig.logTime(list), LogID: rig.logID, RecordsID: fanouttest.FixtureRecordsID})
			rig.put(rig.rowKey(session), row)
			rig.putPlace(rig.placeAt(last))
			rig.recovered(bus.Stream, last)
			rig.served(rig.taken("second"), nil).begin()
			if cut {
				mail = slices.Insert(mail, 0, native.FanoutGapStoodStill)
			}
			rig.untilEntries(session, append(mail, jsonNumber(rig.mail(session, "after the recovery")))...)
		})
	}
}

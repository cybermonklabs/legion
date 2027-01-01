//go:build natslive && unix

package slice

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAPlaceThatNobodyWroteForADayTellsEachSession(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(2)
	session, second := rig.name(0), rig.name(1)
	rig.otherWritten(time.Now().Add(-look.PlaceUnchecked + time.Minute))
	young := rig.owns("young", rig.mail(session, "while every place is young"))
	young.stop()
	if gaps := gapsOf(t, rig, session); len(gaps) != 0 {
		t.Fatalf("with every place written within the day, the session has the gaps %+v, want none", gaps)
	}

	written := time.Now().Add(-25 * time.Hour).Truncate(time.Millisecond).Add(400 * time.Microsecond)
	rig.otherWritten(written)
	run := rig.runner(rig.take("second"), readsAgesOften)
	run.begin()
	want := stoodSince(written.Add(-look.PlaceAgeSince), 0)
	rig.untilGaps(session, want)
	rig.untilGaps(second, want)
	rig.passed(rig.mail(session, "after the gap"))
	run.looksOn()
	for _, name := range []string{session, second} {
		if gaps := gapsOf(t, rig, name); !reflect.DeepEqual(gaps, []native.FanoutGap{want}) {
			t.Errorf("after further readings of the same times, %s has the gaps %+v, want the one %+v", name, gaps, want)
		}
	}
	older := written.Add(-time.Hour)
	rig.otherWritten(older)
	rig.untilGaps(session, want, stoodSince(older.Add(-look.PlaceAgeSince), 0))
}

func TestARunningSliceFindsAPlaceThatGrewOld(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(1)
	session := rig.name(0)
	run := rig.runner(rig.take("second"), readsAgesOften)
	run.begin()
	rig.passed(rig.mail(session, "while every place is young"))
	written := time.Now().Add(-look.PlaceUnchecked)
	rig.otherWritten(written)
	rig.untilGaps(session, stoodSince(written.Add(-look.PlaceAgeSince), 0))
	rig.passed(rig.mail(session, "after the gap"))
	rig.otherWritten(time.Now())
	run.looksOn()
	if gaps := gapsOf(t, rig, session); len(gaps) != 1 {
		t.Fatalf("the session has the gaps %+v, want the one", gaps)
	}
}

func TestNoPlaceIsWrittenBeforeEachSessionIsTold(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(1)
	session := rig.name(0)
	rig.otherWritten(time.Now().Add(-25 * time.Hour))
	stood := rig.place()
	held, release := make(chan struct{}, 4), make(chan struct{})
	run := rig.runner(rig.take("second"), nil)
	run.holds.beforeNewest = func(string) {
		held <- struct{}{}
		<-release
	}
	run.begin()
	testwait.Receive(t, "the read of the session's newest copy", held)
	last := rig.mail(rig.foreign(), "for another slice")
	run.reads(last)
	run.looksOn()
	if place := rig.place(); !reflect.DeepEqual(place, stood) {
		t.Errorf("the place moved to %+v while a session waited for its gap, want %+v", place, stood)
	}
	close(release)
	rig.passed(last)
	if gaps := gapsOf(t, rig, session); len(gaps) != 1 {
		t.Fatalf("the place passed message %d with the gaps %+v, want one", last, gaps)
	}
}

func TestARefusedGapStaysOwedUntilItIsAnswered(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(1)
	session := rig.name(0)
	written := time.Now().Add(-30 * time.Hour)
	since := stoodSince(written.Add(-look.PlaceAgeSince), 0)
	rig.otherWritten(written)
	rig.capMailboxes(int64(rig.lastOf(native.MailboxStream)))
	first := rig.runner(rig.take("second"), nil)
	first.begin()
	mark := testwait.Until(t, "the mark that keeps the debt", func() (native.FanoutBehind, bool) {
		if !rig.hasMark(session) {
			return native.FanoutBehind{}, false
		}
		mark := rig.markOf(session)
		return mark, mark.OwesSince != 0
	})
	if mark.OwesSince != since.Since {
		t.Fatalf("the mark owes a gap since %d, want %d", mark.OwesSince, since.Since)
	}
	rig.passed(rig.mail(rig.foreign(), "for another slice"))
	first.stop()
	rig.otherWritten(time.Now())
	owed := rig.mail(session, "while its mailbox is full")

	marks := make(<-chan marked)
	next := rig.runner(rig.take("third"), func(_ *Config, d *Dependencies) { marks = tellMarks(d) })
	next.begin()
	rig.passed(owed)
	if mark := rig.markOf(session); mark.OwesSince != since.Since {
		t.Errorf("under the next owner the mark owes a gap since %d, want still %d", mark.OwesSince, since.Since)
	}
	rig.capMailboxes(-1)
	rig.untilGaps(session, since)
	rig.giveOwed(next, testwait.Receive(t, "the mark to be told once the gap is answered", marks))
	testwait.Until(t, "the end of the mark", func() (bool, bool) {
		stands := rig.hasMark(session)
		return stands, !stands
	})
	if got := sourcesOf(rig.copies(session)); len(got) != 3 || !slices.Equal(got[1:], []uint64{0, owed}) {
		t.Fatalf("the session has copies of %v, want the gap before the owed message %d", got, owed)
	}
}

func TestNoPlaceIsWrittenOverOldMailInALeadsFirstMinute(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(1)
	stood := rig.place()
	log := rig.toldLog()
	log.leads("a", 30*time.Second, nil)
	start := log.take("second")
	start.LogTime = time.Now().Add(look.LookHolds + time.Minute)
	run := log.begin(start)
	for _, lead := range []string{"a", "b"} {
		last := rig.mail(rig.foreign(), "under "+lead)
		run.reads(last)
		run.looksOn()
		if place := rig.place(); !reflect.DeepEqual(place, stood) {
			t.Fatalf("in the first minute of lead %s the place went on over mail of half an hour to %+v, want %+v", lead, place, stood)
		}
		log.leads(lead, settled, nil)
		stood = rig.untilStart(last)
		log.leads("b", 30*time.Second, nil)
	}
}

func TestEndedMailIsToldFromTheStartOfTheLook(t *testing.T) {
	for _, c := range []struct {
		name  string
		lead  time.Duration
		above bool
	}{
		{"above_the_place", settled, true},
		{"between_the_start_and_the_place", 30 * time.Second, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newRig(t)
			told, other := rig.name(0), rig.name(1)
			log := rig.toldLog()
			log.leads("a", c.lead, nil)
			first := log.begin(log.take("first"))
			rig.list(told)
			rig.list(other)
			ended := rig.mail(told, "served and ended")
			rig.passed(ended)
			since := stoodSince(rig.storedAt(bus.Stream, ended).Add(-look.LossMargin), ended)
			if c.above {
				rig.untilStart(ended)
			}
			first.stop()
			written := time.Now().Add(-20 * time.Minute)
			rig.states.set.Store(rig.slice, written)
			if c.above {
				ended = rig.mail(told, "ended unread")
				since.LastLostLogSeq = ended
			} else {
				since = stoodSince(written.Add(-look.Kept), ended)
			}
			stood := rig.place()
			last := rig.mail(told, "stands")
			rig.endLogBelow(last)

			log.leads("a", 73*time.Hour, nil)
			held, release := make(chan struct{}, 4), make(chan struct{})
			start := log.take("second")
			start.LogTime = time.Now()
			second := rig.runner(start, func(_ *Config, d *Dependencies) { d.Look = log.look(rig.stores) })
			second.holds.beforeNewest = func(session string) {
				if session == other {
					held <- struct{}{}
					<-release
				}
			}
			second.begin()
			testwait.Receive(t, "the read of the other session's newest copy", held)
			rig.untilGaps(told, since)
			second.looksOn()
			if place := rig.place(); !reflect.DeepEqual(place, stood) {
				t.Errorf("the place went on to %+v while %s waited for its gap, want %+v", place, other, stood)
			}
			second.kill()
			close(release)
			testwait.Receive(t, "the second owner to end", second.ended)

			start = log.take("third")
			start.LogTime = time.Now()
			third := log.begin(start)
			rig.untilGaps(other, since)
			place := rig.untilStart(last)
			third.stop()
			if place.LogSeq != last {
				t.Errorf("the place is %+v, want it at message %d", place, last)
			}
			if gaps := gapsOf(t, rig, told); !reflect.DeepEqual(gaps, []native.FanoutGap{since}) {
				t.Errorf("the session that the owner before had told has the gaps %+v, want the one %+v", gaps, since)
			}
			if got := rig.copies(told); got[len(got)-1].header.LogSeq != last || got[len(got)-2].header.Kind != native.SessionLiveGap {
				t.Errorf("the session has copies of %v, want its gap right before message %d", sourcesOf(got), last)
			}
		})
	}
}

//go:build natslive && unix

package slice

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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
	above := rig.name(2)
	rig.list(above)
	start := rig.take("second")
	rig.otherWritten(time.Now())
	run := rig.runner(start, readsAgesOften)
	run.begin()
	want := stoodSince(written.Add(-look.PlaceAgeSince), 0)
	rig.untilGaps(session, want)
	rig.untilGaps(second, want)
	rig.untilGaps(above, want)
	rig.otherWritten(written)
	rig.passed(rig.mail(session, "after the gap"))
	run.looksOn()
	for _, name := range []string{session, second, above} {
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

func TestAPlaceThatStaysUnwrittenIsToldAgainAfterFortyHours(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(1)
	session := rig.name(0)
	written := time.Now().Add(-look.PlaceUnchecked)
	rig.otherWritten(written)
	const apart = 5 * time.Second
	first := stoodSince(written.Add(-look.PlaceAgeSince), 0)
	again := first
	again.Since--
	toldAt := time.Now()
	for _, c := range []struct {
		process string
		hours   time.Duration
		want    []native.FanoutGap
	}{
		{"hour-24", 0, []native.FanoutGap{first}},
		{"hour-65", look.GapSpares, []native.FanoutGap{first, again}},
		{"right-after-it", look.GapSpares, []native.FanoutGap{first, again}},
	} {
		start := rig.take(c.process)
		start.Taken, start.LogTime = time.Now(), toldAt.Add(c.hours)
		run := rig.runner(start, nil)
		run.begin()
		rig.passed(rig.mail(session, "under "+c.process))
		rig.passedCopies(session)
		run.stop()
		if gaps := gapsOf(t, rig, session); !slices.Equal(gaps, c.want) {
			t.Fatalf("beside a place that nobody writes, the owner %s leaves the gaps %+v, want %+v", c.process, gaps, c.want)
		}
		if c.hours == 0 {
			toldAt = rig.storedAt(native.MailboxStream, rig.newestGap(session))
			time.Sleep(time.Until(toldAt.Add(apart)))
		}
	}
}

func TestASliceThatGoesOnAfterASignReadsTheEightTimesAgain(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(1)
	session := rig.name(0)
	log := rig.toldLog()
	log.leads("a", settled, nil)
	run := log.begin(log.take("second"))
	last := rig.mail(session, "before the sign")
	rig.passed(last)
	log.leads("a", settled, map[uint64]time.Time{last: time.Now().Add(-time.Hour)})
	_, revision := rig.notedBefore(func() bool { return false })
	written := time.Now().Add(-look.PlaceUnchecked)
	rig.otherWritten(written)
	run.looksOn()
	log.leads("a", settled, nil)
	rig.endSign(rig.slice, revision)
	rig.untilGaps(session, stoodSince(written.Add(-look.PlaceAgeSince), 0))
	rig.passed(rig.mail(session, "after the sign"))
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
	older := time.Now().Add(-31 * time.Hour)
	since := stoodSince(older.Add(-look.PlaceAgeSince), 0)
	young := since
	young.LastLostLogSeq, young.Since = 1, since.Since+1
	rig.storedGap(session, rig.copies(session)[0].seq, young)
	rig.otherWritten(older)
	rig.capMailboxes(int64(rig.lastOf(native.MailboxStream)))
	first := rig.runner(rig.take("second"), readsAgesOften)
	first.begin()
	testwait.Until(t, "the mark for the refused gap", func() (bool, bool) { return false, rig.hasMark(session) })
	owes := func(when string) {
		t.Helper()
		if mark := rig.markOf(session); mark.OwesSince != since.Since {
			t.Fatalf("%s the mark owes a gap since %d, want %d", when, mark.OwesSince, since.Since)
		}
	}
	owes("after a refused gap")
	rig.otherWritten(older.Add(time.Hour))
	first.looksOn()
	first.looksOn()
	owes("after a second refused gap that begins later")
	last := rig.mail(rig.foreign(), "for another slice")
	rig.passed(last)
	first.stop()
	rig.otherWritten(time.Now())

	rig.recovered(bus.Stream, last)
	marks := make(<-chan marked)
	next := rig.runner(rig.taken("third"), func(_ *Config, d *Dependencies) { marks = tellMarks(d) })
	next.begin()
	owed := rig.mail(session, "while its mailbox is full")
	rig.passed(owed)
	owes("after a recovery under the next owner")
	rig.capMailboxes(-1)
	rig.untilGaps(session, young, since)
	rig.giveOwed(next, testwait.Receive(t, "the mark to be told once the gap is answered", marks))
	testwait.Until(t, "the end of the mark", func() (bool, bool) {
		stands := rig.hasMark(session)
		return stands, !stands
	})
	if got := sourcesOf(rig.copies(session)); len(got) != 4 || !slices.Equal(got[2:], []uint64{0, owed}) {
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

func TestNoPlaceNamesTheFirstMessageOfAnEmptiedLogBeforeAGoodLook(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.list(session)
	stood := rig.placeAt(rig.mail(rig.foreign(), "at the place"))
	stood.LogAt = time.Now().Add(-look.Ended - time.Hour).UnixNano()
	rig.mail(rig.foreign(), "ended unread")
	rig.putPlace(stood)
	rig.endLog()
	log := rig.toldLog()
	log.leads("a", 30*time.Second, nil)
	run := log.begin(log.take("second"))
	lost := rig.mail(session, "from the former leader")
	testwait.Eventually(t, "the copy of the message that the log then loses", func() bool { return rig.madeOf(session, lost) == 1 })
	run.looksOn()
	if place := rig.place(); !reflect.DeepEqual(place, stood) {
		t.Fatalf("every message above the place has ended, and before a good look it became %+v, want %+v", place, stood)
	}
	log.leads("b", settled, map[uint64]time.Time{lost: time.Now().Add(-time.Hour)})
	if note, _ := rig.notedBefore(func() bool { return rig.place().LogSeq >= lost }); note.Seq != lost {
		t.Fatalf("the log lost message %d and gave its number again, and the note is %+v, want that number", lost, note)
	}
}

func TestEndedMailIsToldFromTheStartOfTheLook(t *testing.T) {
	for _, c := range []struct {
		name   string
		lead   time.Duration
		above  bool
		beside time.Duration
	}{
		{"above_the_place", settled, true, 0},
		{"between_the_start_and_the_place", 30 * time.Second, false, 0},
		{"beside_an_old_place", settled, true, 25 * time.Hour},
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
			if c.beside != 0 {
				old := time.Now().Add(-c.beside)
				rig.otherWritten(old)
				since = stoodSince(old.Add(-look.PlaceAgeSince), ended)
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
			unread := int64(0)
			if c.above {
				unread = 1
			}
			if got := second.Counts().Ended; got != unread {
				t.Errorf("%d messages count as ended before they were read, want %d", got, unread)
			}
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

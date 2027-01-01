//go:build natslive && unix

package slice

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (r *rig) otherSlice() int { return (r.slice + 1) % native.FanoutSlices }

func (r *rig) otherWritten(at time.Time) { r.states.set.Store(r.otherSlice(), at) }

func stoodSince(at time.Time, last uint64) native.FanoutGap {
	return native.FanoutGap{Reason: native.FanoutGapStoodStill, LastLostLogSeq: last, Since: uint64(at.UnixMilli())}
}

func (r *rig) untilGaps(session string, want ...native.FanoutGap) {
	r.t.Helper()
	testwait.Until(r.t, "the gaps of "+session, func() ([]native.FanoutGap, bool) {
		gaps := gapsOf(r.t, r, session)
		if len(gaps) >= len(want) && !reflect.DeepEqual(gaps, want) {
			r.t.Fatalf("%s has the gaps %+v, want %+v", session, gaps, want)
		}
		return gaps, len(gaps) == len(want)
	})
}

func readsAgesOften(cfg *Config, _ *Dependencies) { cfg.AgesEvery = 40 * time.Millisecond }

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
	session := rig.name(0)
	log := rig.toldLog()
	log.leads("a", 30*time.Second, nil)
	start := log.take("second")
	start.next = time.Now().Add(-look.LookHolds - time.Minute).UnixNano()
	stood := rig.place()
	run := log.begin(start)
	first := rig.mail(session, "under the young lead")
	run.reads(first)
	run.looksOn()
	log.leads("a", settled, nil)
	rig.passed(first)
	if place := rig.place(); place.LookSeq <= stood.LookSeq {
		t.Fatalf("after a good look the place is %+v, want its start above %d", place, stood.LookSeq)
	}
}

func TestEndedMailIsToldFromTheStartOfTheLook(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	list := rig.list(session)
	log := rig.toldLog()
	log.leads("a", settled, nil)
	first := log.begin(log.take("first"))
	one := rig.mail(session, "one")
	rig.passed(one)
	first.stop()
	ended := rig.mail(session, "ended unread")
	at := time.Now().Add(-73 * time.Hour)
	place := rig.place()
	place.LookSum, place.LookSeq, place.LookAt = sumOf([]look.Known{{Seq: one, StoredAt: at.UnixNano()}}, one), list, at.UnixNano()
	place.LogAt = at.UnixNano()
	rig.putPlace(place)
	last := rig.mail(session, "stands")
	rig.endLogBelow(last)
	second := log.begin(log.take("second"))
	rig.untilGaps(session, stoodSince(at.Add(-look.LossMargin), ended))
	rig.passed(last)
	second.stop()
	if got := sourcesOf(rig.copies(session)); !slices.Equal(got, []uint64{one, 0, last}) {
		t.Fatalf("the session has copies of %v, want the gap before the message %d that stands", got, last)
	}
	if got := rig.place(); got.LogSeq < last || got.LookSeq <= ended {
		t.Errorf("the place is %+v, want its start above the ended message %d", got, ended)
	}
}

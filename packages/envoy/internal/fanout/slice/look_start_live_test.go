//go:build natslive && unix

package slice

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (r *rig) untilStart(at uint64) native.FanoutPlace {
	r.t.Helper()
	return testwait.Until(r.t, "the start of the look to come to its message", func() (native.FanoutPlace, bool) {
		place := r.place()
		return place, place.LookSum != "" && place.LookSeq >= at
	})
}

func (r *rig) stretchOf(from, through uint64, other map[uint64]time.Time) string {
	r.t.Helper()
	var above []look.Known
	for seq := from + 1; seq <= through; seq++ {
		at, told := other[seq]
		if !told {
			at = r.storedAt(bus.Stream, seq)
		}
		above = append(above, look.Known{Seq: seq, StoredAt: at.UnixNano()})
	}
	return sumOf(above, through)
}

func TestTheStartFollowsTheLogPlaceOnlyAfterAGoodLook(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	log := rig.toldLog()
	log.leads("a", 30*time.Second, nil)
	run := log.begin(log.take("first"))
	rig.list(session)
	rig.mail(session, "one")
	last := rig.mail(session, "two")
	rig.passed(last)
	run.looksOn()
	place := rig.place()
	if place.LookSeq != 0 || place.LookSum != rig.stretchOf(0, last, nil) {
		t.Fatalf("under a lead of half a minute the place is %+v, want its start at 0 and the sum %s of messages 1 to %d", place, rig.stretchOf(0, last, nil), last)
	}
	if newest := rig.copies(session)[1].seq; place.MailboxSeq >= newest {
		t.Errorf("the mailbox place is at %d while the start is below the message of copy %d, want it below that copy", place.MailboxSeq, newest)
	}
	log.leads("a", settled, nil)
	place = rig.untilStart(last)
	if at := rig.storedAt(bus.Stream, last).UnixNano(); place.LogSeq != last || place.LookSeq != last || place.LookAt != at || place.LookSum != sumOf(nil, 0) {
		t.Fatalf("after a good look without a new message the place is %+v, want its start at message %d of %d and the sum of none", place, last, at)
	}
	testwait.Until(t, "the mailbox place to follow the start", func() (uint64, bool) {
		at := rig.place().MailboxSeq
		return at, at >= rig.copies(session)[1].seq
	})
}

func TestATakeoverChecksTheStartThePlaceAndTheStretchBetween(t *testing.T) {
	rig := newRig(t)
	foreign := func() uint64 { return rig.mail(rig.foreign(), "for another slice") }
	start, lost, last := foreign(), foreign(), foreign()
	old := time.Now().Add(-time.Hour)
	took := map[uint64]time.Time{lost: old}
	stored := rig.placeAt(last)
	stored.LookSum, stored.LookSeq, stored.LookAt = rig.stretchOf(start, last, nil), start, rig.storedAt(bus.Stream, start).UnixNano()
	for _, c := range []struct {
		name   string
		change func(*native.FanoutPlace)
		want   native.FanoutSign
	}{
		{"start", func(p *native.FanoutPlace) { p.LookAt = old.UnixNano() }, native.FanoutSign{Seq: start, StoredAt: millis(old.UnixNano())}},
		{"place", func(p *native.FanoutPlace) { p.LogAt = old.UnixNano() }, native.FanoutSign{Seq: last, StoredAt: millis(old.UnixNano()), LookSum: stored.LookSum, LookSeq: start, LookAt: millis(stored.LookAt)}},
		{"stretch", func(p *native.FanoutPlace) { p.LookSum = rig.stretchOf(start, last, took) }, native.FanoutSign{Seq: last, StoredAt: millis(stored.LogAt), LookSum: rig.stretchOf(start, last, took), LookSeq: start, LookAt: millis(stored.LookAt)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig.in(t)
			place := stored
			c.change(&place)
			rig.putPlace(place)
			log := rig.toldLog()
			log.leads("a", settled, nil)
			d := rig.takeover(c.name)
			d.Look = log.look
			taken := rig.takingWith(d)
			go func() {
				if start, ok := <-taken; ok {
					log.begin(start)
				}
			}()
			above := foreign()
			note, revision := rig.notedBefore(func() bool { return rig.place().LogSeq >= above })
			c.want.Store, c.want.Bucket = rig.logID, note.Bucket
			if note != c.want {
				t.Fatalf("another message stands at a number of the %s, and the note is %+v, want %+v", c.name, note, c.want)
			}
			if now := rig.place(); now.LogSeq != last || now.LookSeq != start {
				t.Errorf("the place went on to %+v, want it at %d with its start at %d", now, last, start)
			}
			rig.endSign(rig.slice, revision)
		})
	}
}

func TestAMarkAboveTheStartGoesBackToIt(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.servedOnce(1)
	from := rig.place()
	start := lookStart(from)
	first := rig.owns("first", rig.mail(session, "served"))
	first.stop()
	owed := rig.mail(session, "owed")
	place := rig.placeAt(owed)
	place.LookSum, place.LookSeq, place.LookAt = rig.stretchOf(start.Seq, owed, nil), start.Seq, start.StoredAt
	rig.putPlace(place)
	rig.standsBehind(session, rig.owedMark(session, owed))
	marks := make(<-chan marked)
	second := rig.runner(rig.take("second"), func(_ *Config, d *Dependencies) { marks = tellMarks(d) })
	second.begin()
	told := testwait.Receive(t, "the mark to reach the old-log pass", marks)
	if told.mark.LogSeq != start.Seq+1 {
		t.Fatalf("the pass goes on at message %d, want %d, right above the start of the look", told.mark.LogSeq, start.Seq+1)
	}
	testwait.Until(t, "the stored mark to go back", func() (uint64, bool) {
		at := rig.markOf(session).LogSeq
		return at, at == start.Seq+1
	})
	rig.giveOwed(second, told)
	testwait.Until(t, "the end of the mark", func() (bool, bool) {
		stands := rig.hasMark(session)
		return stands, !stands
	})
	for _, c := range rig.copies(session) {
		if made := rig.madeOf(session, c.header.LogSeq); made != 1 {
			t.Errorf("message %d stands %d times, want once", c.header.LogSeq, made)
		}
	}
	if rig.madeOf(session, owed) != 1 {
		t.Fatalf("the owed message %d has no copy", owed)
	}
}

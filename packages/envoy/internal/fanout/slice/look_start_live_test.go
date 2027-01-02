//go:build natslive && unix

package slice

import (
	"bytes"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/oldlog"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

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
			above := foreign()
			note, revision := rig.notedBefore(func() bool {
				select {
				case start := <-taken:
					log.begin(start)
				default:
				}
				return rig.place().LogSeq >= above
			})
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

func TestAMissingRowOfAListAboveTheStartIsTold(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	log := rig.toldLog()
	log.leads("a", 30*time.Second, nil)
	first := log.begin(log.take("first"))
	rig.list(session)
	rig.passed(rig.mail(session, "served"))
	first.stop()
	if place := rig.place(); place.LookSeq != 0 {
		t.Fatalf("under a lead of half a minute the start went on to %d, want it below the session's list", place.LookSeq)
	}
	rig.forgetRow(session)
	log.leads("a", settled, nil)
	second := log.begin(log.take("second"))
	rig.passed(rig.mail(session, "after the row was lost"))
	second.stop()
	if gaps := gapsOf(t, rig, session); len(gaps) != 1 || gaps[0].Reason != native.FanoutGapRowLost {
		t.Fatalf("a session whose list stands between the start and the place has no row and the gaps %+v, want one row_lost", gaps)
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

func TestASumThatOnlyTheOwnersReadingMissesTakesTheSliceAgain(t *testing.T) {
	rig := newRig(t)
	foreign := func() uint64 { return rig.mail(rig.foreign(), "for another slice") }
	start, other, last := foreign(), foreign(), foreign()
	stands := rig.storedAt(bus.Stream, other)
	old := stands.Add(-time.Hour)
	stored := rig.placeAt(last)
	stored.LookSum, stored.LookSeq, stored.LookAt = rig.stretchOf(start, last, map[uint64]time.Time{other: old}), start, rig.storedAt(bus.Stream, start).UnixNano()
	rig.putPlace(stored)
	holds := rig.intercepted("holds", func(target string, req *nats.Msg) bool {
		if target != "$JS.API.STREAM.MSG.GET."+bus.Stream || string(req.Data) != fmt.Sprintf(`{"seq":%d}`, other) {
			return false
		}
		answer, err := rig.conn.RequestWithContext(rig.ctx, target, req.Data)
		if err != nil {
			return false
		}
		told := func(at time.Time) []byte { return []byte(at.UTC().Format(time.RFC3339Nano)) }
		_ = req.Respond(bytes.Replace(answer.Data, told(stands), told(old), 1))
		return true
	})
	run := rig.runner(rig.take("first"), func(_ *Config, d *Dependencies) { d.Log = holds })
	run.begin()
	if err := testwait.Receive(t, "the slice to end", run.ended); !errors.Is(err, ErrReadOtherwise) {
		t.Fatalf("the slice was given another message %d than the log holds, and ended with %v, want %v", other, err, ErrReadOtherwise)
	}
	if _, _, noted := rig.noted(); noted {
		t.Error("the slice noted a sign for a message that only its own reading missed")
	}
	if next := rig.take("second"); next.Place.LogSeq != last || next.Place.LookSeq != start || next.Place.LookSum != stored.LookSum {
		t.Errorf("the next owner takes the place %+v, want the one of before %+v", next.Place, stored)
	}
}

func TestTheSumIsComparedOnceTheStartsOwnMessageEnded(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.list(session)
	foreign := func() uint64 { return rig.mail(rig.foreign(), "for another slice") }
	start, lost, last := foreign(), foreign(), foreign()
	rig.endLogBelow(lost)
	stored := rig.placeAt(last)
	stored.LookSeq, stored.LookAt = start, time.Now().Add(-73*time.Hour).UnixNano()
	log := rig.toldLog()
	log.leads("a", settled, nil)
	for name, other := range map[string]map[uint64]time.Time{"nothing_lost": nil, "a_message_lost": {lost: time.Now().Add(-time.Hour)}} {
		t.Run(name, func(t *testing.T) {
			rig.in(t)
			stored.LookSum = rig.stretchOf(start, last, other)
			rig.putPlace(stored)
			run := log.begin(log.take(name))
			above := foreign()
			if other == nil {
				rig.untilStart(above)
				if gaps := gapsOf(t, rig, session); len(gaps) != 0 {
					t.Errorf("only the start's own message has ended, and the session has the gaps %+v, want none", gaps)
				}
				run.stop()
				return
			}
			note, revision := rig.notedBefore(func() bool { return rig.place().LogSeq >= above })
			if note.Seq != last || note.LookSum != stored.LookSum || note.LookSeq != start {
				t.Errorf("another message stands in the stretch above an ended start, and the note is %+v, want the sum %s from %d to %d", note, stored.LookSum, start, last)
			}
			run.stop()
			rig.endSign(rig.slice, revision)
		})
	}
}

// The session left its old path at one message, mail of it waits, and its first list stands behind that. A recovery of the
// log left all of it, and a row that names the list under the log of before. So a start between them knows that list by
// the number from which it counts alone. The first owner ends after the first row that it writes.
func TestAStartBelowAMovedSessionsFirstListStopsNoLaterStart(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	before := look.Identity{Stream: rig.stores.Log.Now.Stream, Loss: lossBefore}.String()
	left := rig.mail(rig.foreign(), "where the session left")
	between := rig.mail(rig.foreign(), "between")
	rig.mail(session, "waits for the list")
	list := rig.moved(session, 2, look.Known{LogID: before, Seq: left})
	rig.identities(0, list)
	rig.put(rig.rowKey(session), native.FanoutRow{LogID: rig.logID, FromChange: 2, FromListLogSeq: list, List: &native.FanoutListEntry{
		LogSeq: list, WriteID: writeID(1), FirstSeq: list, StoredAt: rig.storedAt(bus.Stream, list).UnixNano(), LogID: before, RecordsID: fanouttest.FixtureRecordsID,
	}})
	rig.putPlace(rig.placeAt(between))
	take := func(process string) Start {
		t.Helper()
		takeover := rig.takeover(process)
		takeover.History = oldlog.NewWalker(rigStores{rig})
		var start Start
		took := make(chan error, 1)
		go func() {
			var err error
			start, err = Take(t.Context(), Config{Slice: rig.slice, RecordsID: fanouttest.FixtureRecordsID, RetryEvery: 20 * time.Millisecond}, takeover)
			took <- err
		}()
		if note, _ := rig.notedBefore(func() bool { return len(took) > 0 }); note.Seq != 0 {
			t.Fatalf("the %s owner notes message %d as lost, and the log lost nothing", process, note.Seq)
		}
		if err := <-took; err != nil {
			t.Fatalf("the %s owner does not take the slice: %v", process, err)
		}
		return start
	}
	var rows atomic.Int64
	later := func(name string, _ native.FanoutRow) bool { return name == session && rows.Add(1) > 1 }
	first := rig.runner(take("first"), func(_ *Config, d *Dependencies) {
		d.State = heldRows{State: d.State, holds: later, held: make(chan struct{}, 1)}
	})
	first.begin()
	named := testwait.Until(t, "the session's row to name its list under the log of now", func() (native.FanoutListEntry, bool) {
		row, _ := rig.row(session)
		return *row.List, row.List.LogID == rig.logID
	})
	first.stop()
	if named.LogSeq != list {
		t.Errorf("the row names a list at message %d, want %d", named.LogSeq, list)
	}
	take("second")
}

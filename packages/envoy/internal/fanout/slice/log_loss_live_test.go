//go:build natslive && unix

package slice

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/state"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type lostNumber struct {
	look.Known
	past func() bool
}

func TestTheNextLookFindsEachNumberThatAnotherMessageTook(t *testing.T) {
	rig := newRig(t)
	old := time.Now().Add(-time.Hour)
	foreign := func() uint64 { return rig.mail(rig.foreign(), "for another slice") }
	placePasses := func(seq uint64) func() bool { return func() bool { return rig.place().LogSeq >= seq } }
	rowNames := func(session string, entry uint64) func() bool {
		return func() bool {
			row, _ := rig.row(session)
			return row.Copy >= entry
		}
	}
	read := func(seq uint64, past func() bool) lostNumber {
		return lostNumber{look.Known{Seq: seq, StoredAt: rig.storedAt(bus.Stream, seq).UnixNano()}, past}
	}
	named := func(seq uint64, past func() bool) lostNumber {
		return lostNumber{look.Known{Seq: seq, StoredAt: old.UnixNano()}, past}
	}
	cases := []struct {
		name string
		play func(log *toldLog, session string) lostNumber
	}{
		{"read_under_the_lead_before", func(log *toldLog, _ string) lostNumber {
			log.leads("a", settled, nil)
			run := log.begin(log.take("reader"))
			rig.passed(foreign())
			refused := log.silence()
			foreign()
			testwait.Receive(t, "a look that gets no answer", refused)
			lost, last := foreign(), foreign()
			run.reads(last)
			log.leads("b", settled, map[uint64]time.Time{lost: old})
			return read(lost, placePasses(last))
		}},
		{"read_while_a_look_waits_for_the_lead", func(log *toldLog, _ string) lostNumber {
			log.leads("a", settled, nil)
			run := log.begin(log.take("reader"))
			rig.passed(foreign())
			testwait.Receive(t, "a look that asks for the lead", log.hold())
			lost, last := foreign(), foreign()
			run.reads(last)
			log.leads("b", settled, map[uint64]time.Time{lost: old})
			return read(lost, placePasses(last))
		}},
		{"read_in_a_leads_first_minute", func(log *toldLog, _ string) lostNumber {
			log.leads("a", settled, nil)
			log.begin(log.take("reader"))
			rig.passed(foreign())
			log.leads("b", 0, nil)
			lost := foreign()
			rig.passed(foreign())
			log.leads("b", settled, map[uint64]time.Time{lost: old})
			return read(lost, placePasses(foreign()))
		}},
		{"found_right_at_the_takeover", func(log *toldLog, session string) lostNumber {
			lost := foreign()
			rig.namedAs(session, lost, old)
			log.leads("a", settled, map[uint64]time.Time{lost: old})
			start := log.take("reader")
			log.leads("b", settled, nil)
			last := foreign()
			log.begin(start)
			return named(lost, placePasses(last))
		}},
		{"found_right_in_a_leads_first_minute", func(log *toldLog, session string) lostNumber {
			lost := foreign()
			rig.namedAs(session, lost, old)
			log.leads("a", 0, map[uint64]time.Time{lost: old})
			start := log.take("reader")
			log.leads("a", settled, nil)
			last := foreign()
			log.begin(start)
			return named(lost, placePasses(last))
		}},
		{"read_below_a_number_found_right", func(log *toldLog, session string) lostNumber {
			lost, right := foreign(), foreign()
			rig.namedAs(session, right, rig.storedAt(bus.Stream, right))
			log.leads("a", settled, map[uint64]time.Time{lost: old})
			start := log.take("reader")
			log.silence()
			log.begin(start).reads(right)
			log.leads("a", settled, map[uint64]time.Time{lost: old})
			return read(lost, placePasses(right))
		}},
		{"read_at_the_number_found_right", func(log *toldLog, session string) lostNumber {
			lost := foreign()
			rig.namedAs(session, lost, old)
			log.leads("a", settled, map[uint64]time.Time{lost: old})
			log.begin(log.take("reader"))
			return read(lost, placePasses(foreign()))
		}},
		{"read_by_the_pass_alone", func(log *toldLog, _ string) lostNumber {
			log.leads("a", settled, nil)
			run := log.begin(log.take("reader"))
			rig.passed(foreign())
			refused := log.silence()
			foreign()
			testwait.Receive(t, "a look that gets no answer", refused)
			lost, last := foreign(), foreign()
			run.reads(last)
			run.Read(route.Message{LogID: rig.logID, Seq: lost, StoredAt: old.UnixNano()})
			log.leads("b", settled, nil)
			return named(lost, placePasses(last))
		}},
		{"named_by_a_late_copy", func(log *toldLog, session string) lostNumber {
			log.leads("a", settled, nil)
			log.begin(log.take("reader"))
			lost := foreign()
			rig.passed(lost)
			return named(lost, rowNames(session, rig.namedAs(session, lost, old)))
		}},
		{"named_by_a_late_copy_found_right", func(log *toldLog, session string) lostNumber {
			log.leads("a", settled, nil)
			run := log.begin(log.take("reader"))
			before := foreign()
			rig.passed(before)
			log.leads("a", settled, map[uint64]time.Time{before + 1: old})
			entry := rig.namedAs(session, before+1, old)
			testwait.Until(t, "the row of the late copy", func() (bool, bool) { return false, rowNames(session, entry)() })
			log.silence()
			lost, last := foreign(), foreign()
			run.reads(last)
			log.leads("b", settled, nil)
			return named(lost, placePasses(last))
		}},
		{"named_by_a_late_copy_beside_a_newer_note", func(log *toldLog, session string) lostNumber {
			log.leads("a", settled, nil)
			run := log.begin(log.take("reader"))
			lost := foreign()
			rig.passed(lost)
			other := rig.otherSign(rig.slice+1, native.FanoutSign{Store: rig.logID, Seq: lost + 1, PublicationDigest: messageID, StoredAt: uint64(time.Now().UnixMilli())})
			t.Cleanup(func() { rig.endSign(rig.slice+1, other) })
			rig.stoppedFor(native.FanoutStopSignNote)
			run.looksOn()
			return named(lost, rowNames(session, rig.namedAs(session, lost, old)))
		}},
	}
	rig.servedOnce(len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rig.in(t)
			standing := rig.lastOf(native.MailboxStream)
			rig.putPlace(rig.placeAt(foreign()))
			log := rig.toldLog()
			lost := c.play(log, rig.name(i))
			note, revision := rig.notedBefore(lost.past)
			if note.Store != rig.logID || note.Seq != lost.Seq || note.StoredAt != millis(lost.StoredAt) {
				t.Fatalf("the slice went on over message %d, stored at %d, whose number another message took: the place is at %d and the note is %+v", lost.Seq, lost.StoredAt, rig.place().LogSeq, note)
			}
			log.run.stop()
			rig.endSign(rig.slice, revision)
			for seq := rig.lastOf(native.MailboxStream); seq > standing; seq-- {
				rig.drop(native.MailboxStream, seq)
			}
		})
	}
}

func (r *rig) loseSince(snap testnats.StreamSnapshot) {
	r.t.Helper()
	members := make([]*nats.Conn, len(r.cluster.Servers))
	for i, server := range r.cluster.Servers {
		members[i] = testnats.Connect(r.t, server.URL())
		defer members[i].Close()
	}
	if err := r.raw.DeleteStream(bus.Stream, nats.Context(r.ctx)); err != nil {
		r.t.Fatal(err)
	}
	if err := testnats.RestoreStream(r.ctx, r.conn, bus.Stream, snap, members...); err != nil {
		r.t.Fatal(err)
	}
}

func TestALogThatLosesItsEndStopsTheRunningSliceAndEachNewOwner(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.servedOnce(1)
	kept := rig.place()
	snap, err := testnats.SnapshotStream(rig.ctx, rig.conn, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	running := rig.runner(rig.take("running"), nil)
	running.begin()
	lost := rig.mail(session, "the lost one")
	rig.passed(lost)
	at := millis(rig.storedAt(bus.Stream, lost).UnixNano())
	rig.loseSince(snap)
	for taken := uint64(0); taken < lost+1; {
		taken = rig.mail(rig.foreign(), "takes a lost number")
	}
	note, revision := rig.notedBefore(func() bool { return rig.place().LogSeq > lost })
	if note.Seq != lost || note.StoredAt != at || rig.place().LogSeq != lost {
		t.Fatalf("the running slice noted %+v with its place at %d, want message %d stored at %d noted and the place at it", note, rig.place().LogSeq, lost, at)
	}
	running.stop()
	rig.endSign(rig.slice, revision)
	rig.forgetRow(session)
	rig.putPlace(kept)
	taken := rig.taking("new")
	if note, _ := rig.notedBefore(func() bool { return len(taken) > 0 }); note.Seq != lost || note.StoredAt != at {
		t.Fatalf("a new owner that has only the lost message's copy noted %+v, want message %d stored at %d", note, lost, at)
	}
}

func TestNewMailboxesDoNotHideWhatTheLogLost(t *testing.T) {
	const place, newestCopy, lossValue = "the_place", "the_newest_copy_alone", "the_loss_value_alone"
	for _, names := range []string{place, newestCopy, lossValue} {
		t.Run(names, func(t *testing.T) {
			rig := newRig(t)
			rig.servedOnce(1)
			kept := rig.place()
			snap, err := testnats.SnapshotStream(rig.ctx, rig.conn, bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			running := rig.runner(rig.take("running"), nil)
			running.begin()
			to := rig.foreign()
			if names == newestCopy {
				to = rig.name(0)
			}
			lost := rig.mail(to, "the lost one")
			rig.passed(lost)
			running.stop()
			log, revision := rig.loss(native.FanoutLossStoreLog)
			if names != place {
				rig.putPlace(kept)
			}
			if names == lossValue {
				log.Through, log.At = lost, millis(rig.storedAt(bus.Stream, lost).UnixNano())
				if answer, err := rig.states.WriteLoss(rig.ctx, native.FanoutLossStoreLog, log, revision); err != nil || answer.Outcome != state.Stored {
					t.Fatalf("the loss value that proves message %d: %+v %v", lost, answer, err)
				}
			}
			rig.loseSince(snap)
			rig.recovered(native.MailboxStream, rig.lastOf(native.MailboxStream))
			taken := rig.taking("new")
			note, _ := rig.notedBefore(func() bool { return len(taken) > 0 })
			if kept, _ := rig.loss(native.FanoutLossStoreLog); note.Store != rig.logID || note.Seq != lost || kept != log {
				t.Fatalf("the log lost message %d and the new owner leaves the note %+v and the loss value %+v, want a note under %s and still %+v", lost, note, kept, rig.logID, log)
			}
			rig.recovered(bus.Stream, rig.lastOf(bus.Stream))
			if start := testwait.Receive(t, "the new owner to go on", taken); start.Stores.Log.Now.Stream == log.StreamID || start.Stores.Log.LossThrough >= lost {
				t.Errorf("the new owner goes on under %+v, want a new identity that counts below message %d", start.Stores.Log, lost)
			}
		})
	}
}

func TestNewMailboxesAloneCompareEachNumberByItself(t *testing.T) {
	type named struct {
		rig              *rig
		kept, lost, took uint64
		at               time.Time
	}
	copied := func(n named) { n.rig.namedAs(n.rig.name(0), n.lost, n.at) }
	for _, c := range []struct {
		name  string
		names func(named)
	}{
		{"a_place_below_a_copy_of_the_message_that_took_its_number", func(n named) {
			n.rig.namedAs(n.rig.foreign(), n.took, n.rig.storedAt(bus.Stream, n.took))
		}},
		{"a_place_below_a_copy_of_a_later_message", func(n named) {
			later := n.rig.mail(n.rig.foreign(), "one more")
			n.rig.namedAs(n.rig.foreign(), later, n.rig.storedAt(bus.Stream, later))
		}},
		{"a_copy_below_a_gap", func(n named) {
			copied(n)
			n.rig.storedGap(n.rig.foreign(), 0, native.FanoutGap{Reason: native.FanoutGapStoodStill, LastLostLogSeq: n.kept, Since: 1})
		}},
		{"a_copy_below_a_word", func(n named) {
			copied(n)
			n.rig.storedKind(native.SessionMailCopyKindProjectRemoved, n.rig.foreign(), 0, n.kept, fmt.Sprintf("%064x", 7))
		}},
		{"a_copy_below_one_of_an_earlier_message", func(n named) {
			copied(n)
			n.rig.namedAs(n.rig.foreign(), n.kept, n.rig.storedAt(bus.Stream, n.kept))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newRig(t)
			rig.servedOnce(1)
			n := named{rig: rig, kept: rig.mail(rig.foreign(), "kept")}
			place := rig.placeAt(n.kept)
			snap, err := testnats.SnapshotStream(rig.ctx, rig.conn, bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			n.lost = rig.mail(rig.foreign(), "the lost one")
			n.at = rig.storedAt(bus.Stream, n.lost)
			if strings.HasPrefix(c.name, "a_place") {
				place = rig.placeAt(n.lost)
			}
			rig.putPlace(place)
			rig.loseSince(snap)
			testwait.Until(t, "another message to take the lost one's number in a later millisecond", func() (uint64, bool) {
				return 0, time.Since(n.at) > 2*time.Millisecond
			})
			n.took = rig.mail(rig.foreign(), "takes the lost number")
			c.names(n)
			rig.recovered(native.MailboxStream, rig.lastOf(native.MailboxStream))
			taken := rig.taking("new")
			if note, _ := rig.notedBefore(func() bool { return len(taken) > 0 }); note.Store != rig.logID || note.Seq != n.lost || note.StoredAt != millis(n.at.UnixNano()) {
				t.Fatalf("message %d took the number of the lost message %d of %v, and the new owner leaves the note %+v", n.took, n.lost, n.at, note)
			}
		})
	}
}

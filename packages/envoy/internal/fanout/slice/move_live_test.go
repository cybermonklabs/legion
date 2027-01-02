//go:build natslive && unix

package slice

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAMoveStartsAtItsRecordedNumberUnderEachIdentity(t *testing.T) {
	rig := newRig(t)
	names := make([]string, 9)
	for i := range names {
		names[i] = rig.name(i)
	}
	filler := func() uint64 { return rig.mail(rig.foreign(), "between two rounds") }
	bounds := []uint64{filler()}
	mail := make(map[string][]string)
	for round := range 3 {
		for _, name := range names {
			mail[name] = append(mail[name], jsonNumber(rig.mail(name, fmt.Sprintf("before its list, round %d", round))))
		}
		bounds = append(bounds, filler())
	}
	first := func(name string) uint64 {
		seq, err := strconv.ParseUint(mail[name][0], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return seq
	}
	now := rig.identities(first(names[8]), bounds[2])
	stream := rig.stores.Log.Now.Stream
	id := func(stream, loss string) string { return look.Identity{Stream: stream, Loss: loss}.String() }
	run := rig.served(rig.take("first"), nil)
	run.begin()
	for i, row := range []struct {
		name  string
		from  look.Known
		gap   bool
		after int
	}{
		{"this log", look.Known{LogID: now, Seq: bounds[2]}, false, 2},
		{"the loss value before", look.Known{LogID: id(stream, lossBefore), Seq: bounds[3]}, false, 2},
		{"the stream before", look.Known{LogID: id(streamBefore, lossNow), Seq: bounds[3]}, false, 1},
		{"both before", look.Known{LogID: id(streamBefore, lossBefore), Seq: bounds[3]}, false, 1},
		{"both before at a low number", look.Known{LogID: id(streamBefore, lossBefore), Seq: bounds[0]}, false, 0},
		{"an unknown stream", look.Known{LogID: id("another", lossNow), Seq: bounds[3]}, true, 0},
		{"an unknown loss value", look.Known{LogID: id(stream, "another"), Seq: bounds[3]}, true, 0},
		{"one of its own messages", look.Known{LogID: now, Seq: first(names[7])}, false, 1},
		{"capped at one of its own messages", look.Known{LogID: id(streamBefore, lossNow), Seq: bounds[3]}, false, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			name := names[i]
			list := rig.moved(name, 2, row.from)
			live := rig.mail(name, "after its list")
			want := slices.Concat(mail[name][row.after:], []string{jsonNumber(live)})
			if row.gap {
				want = slices.Insert(want, 0, native.FanoutGapBeforeFirstCopy)
			}
			rig.untilEntries(name, want...)
			if stored, _ := rig.row(name); stored.FromChange != 2 || stored.FromListLogSeq != list {
				t.Errorf("the row notes the start of stay %d by list %d, want stay 2 by list %d", stored.FromChange, stored.FromListLogSeq, list)
			}
		})
	}
}

type beforeMark struct {
	State
	marks func(session string)
}

func (b beforeMark) WriteBehind(ctx context.Context, slice int, session string, mark native.FanoutBehind, owner state.Owner) (state.Answer, error) {
	b.marks(session)
	return b.State.WriteBehind(ctx, slice, session, mark, owner)
}

func TestAMoveMissesOnlyMailThatEndedAfterItsStart(t *testing.T) {
	rig := newRig(t)
	names := []string{rig.name(0), rig.name(1), rig.name(2)}
	now := rig.identities(0, 0)
	stood := make(chan int, 64)
	run := rig.served(rig.take("first"), func(_ *Config, d *Dependencies) {
		d.State = beforeMark{d.State, func(session string) {
			if session == names[2] {
				stood <- len(rig.copies(session))
			}
		}}
	})
	run.begin()
	whole := rig.mail(names[0], "the log's first message")
	rig.moved(names[0], 2, look.Known{LogID: now})
	rig.untilEntries(names[0], jsonNumber(whole))
	left := rig.mail(rig.foreign(), "where the second session left")
	kept := []uint64{rig.mail(names[1], "the first that still stands"), rig.mail(names[2], "after it")}
	rig.passed(kept[1])
	rig.endLogBelow(kept[0])
	rig.moved(names[1], 2, look.Known{LogID: now, Seq: left})
	rig.moved(names[2], 2, look.Known{LogID: now, Seq: left - 1})
	rig.untilEntries(names[1], jsonNumber(kept[0]))
	if entries := testwait.Receive(t, "the mark of the third session", stood); entries != 1 {
		t.Fatalf("the mark of a moved session is written over %d entries of its mailbox, want its gap to stand first", entries)
	}
	rig.untilEntries(names[2], native.FanoutGapBeforeFirstCopy, jsonNumber(kept[1]))
}

func TestATakenMoveDoesNotStartAgain(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	now := rig.identities(0, 0)
	run := rig.served(rig.take("first"), nil)
	run.begin()
	list := rig.list(session)
	first := rig.mail(session, "in the first stay")
	from := look.Known{LogID: now, Seq: rig.mail(rig.foreign(), "where the session left")}
	rig.passed(from.Seq)
	early := rig.publish(topic, "before the session follows the topic")
	rig.moved(session, 2, from)
	taken := func(moves int64) {
		t.Helper()
		testwait.Until(t, "the mark of the move to end", func() (int64, bool) {
			ended := run.Counts().MarksEnded
			return ended, ended >= moves
		})
	}
	unmarked := func() {
		t.Helper()
		testwait.Until(t, "no mark to stand", func() (bool, bool) {
			stands := rig.hasMark(session)
			return stands, !stands
		})
	}
	taken(1)
	noted, _ := rig.row(session)
	follows := rig.moved(session, 2, from, topic)
	rig.passed(follows)
	unmarked()
	if row, _ := rig.row(session); row.FromListLogSeq == 0 || row.FromListLogSeq != noted.FromListLogSeq {
		t.Fatalf("a start that was taken was taken again: after a later list of the stay the row notes the start by list %d, want still %d", row.FromListLogSeq, noted.FromListLogSeq)
	}
	rig.moved(session, 3, look.Known{LogID: now, Seq: follows}, topic)
	taken(2)
	rig.moved(session, 3, look.Known{LogID: now, Seq: follows}, topic)
	busy := rig.publish(topic, "after two moves without mail")
	rig.passed(busy)
	run.stop()
	again := rig.served(rig.take("second"), nil)
	again.begin()
	last := rig.mail(session, "after the takeover")
	rig.passed(last)
	unmarked()
	got := sourcesOf(rig.copies(session))
	if slices.Contains(got, early) {
		t.Fatalf("a start that was taken was taken again: mail %d from before the follow was copied, copies of %v", early, got)
	}
	want := []uint64{first, busy, last}
	if !slices.Equal(got, want) {
		t.Fatalf("after two moves the session, first listed at %d, has copies of %v, want %v", list, got, want)
	}
}

func TestTheNextOwnerCopiesNoMailOfAnEarlierStayAgain(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	now := rig.identities(0, 0)
	owned := rig.take("first")
	first := rig.served(owned, nil)
	first.begin()
	early := rig.passed(rig.list(session))
	one := rig.mail(session, "in the first stay")
	left := rig.mail(rig.foreign(), "where the session left")
	rig.passed(left)
	rig.moved(session, 2, look.Known{LogID: now, Seq: left})
	two := rig.mail(session, "in the second stay")
	rig.passed(two)
	testwait.Until(t, "the second stay's copy and the end of its mark", func() ([]uint64, bool) {
		got := sourcesOf(rig.copies(session))
		return got, len(got) == 2 && first.Counts().MarksEnded == 1
	})
	first.stop()
	if answer, err := rig.states.WritePlace(rig.ctx, rig.slice, early, owned.Owner); err != nil || answer.Outcome != state.Stored {
		t.Fatalf("the place from before the first mail: %+v %v", answer, err)
	}
	second := rig.served(rig.take("second"), nil)
	second.begin()
	last := rig.mail(session, "after the takeover")
	rig.passed(last)
	if got, want := sourcesOf(rig.copies(session)), []uint64{one, two, last}; !slices.Equal(got, want) {
		t.Fatalf("an owner whose place lay below the end of the first stay left copies of %v, want %v", got, want)
	}
}

func TestAStopWithinAMovesStartLosesNothingAndAppliesNoLaterFollow(t *testing.T) {
	for _, stop := range []struct {
		name string
		hold func(*rig, *running, chan struct{})
	}{
		{"before the mark", func(rig *rig, run *running, held chan struct{}) {
			run.d.State = heldMarks{State: rig.states, held: held}
		}},
		{"between the mark and the note", func(rig *rig, run *running, held chan struct{}) {
			run.d.State = heldRows{State: rig.states, held: held, holds: func(_ string, row native.FanoutRow) bool { return row.FromChange == 2 }}
		}},
	} {
		t.Run(stop.name, func(t *testing.T) {
			rig := newRig(t)
			session := rig.name(0)
			now := rig.identities(0, 0)
			start := rig.mail(rig.foreign(), "where the session left")
			owed := []uint64{rig.mail(session, "owed one"), rig.mail(session, "owed two")}
			early := rig.publish(topic, "before the session follows the topic")
			first := rig.runner(rig.take("first"), nil)
			held := make(chan struct{}, 1)
			stop.hold(rig, first, held)
			first.Runner = New(first.cfg, first.d)
			first.begin()
			from := look.Known{LogID: now, Seq: start}
			rig.moved(session, 2, from)
			testwait.Receive(t, "the held write of the start", held)
			follows := rig.moved(session, 2, from, topic)
			first.stop()
			if place := rig.place(); place.LogSeq >= follows {
				t.Fatalf("the place passed the list at %d to %d before the start was noted", follows, place.LogSeq)
			}

			second := rig.served(rig.take("second"), nil)
			second.begin()
			last := rig.publish(topic, "after the follow")
			rig.passed(last)
			testwait.Until(t, "the owed mail and the live mail", func() ([]uint64, bool) {
				got := sourcesOf(rig.copies(session))
				return got, slices.Contains(got, last)
			})
			got := sourcesOf(rig.copies(session))
			if slices.Contains(got, early) {
				t.Fatalf("a later follow applied to the older owed mail: message %d is among the copies of %v", early, got)
			}
			if want := append(owed, last); !slices.Equal(got, want) {
				t.Fatalf("a stop %s left copies of %v, want %v", stop.name, got, want)
			}
		})
	}
}

func TestARowsListOfAnEarlierLogIsNoSign(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session := rig.name(0)
	rig.mail(rig.foreign(), "the last message that both logs hold")
	now := rig.identities(0, 1)
	list := rig.list(session)
	rig.passed(rig.settled(list))
	rig.put(rig.rowKey(session), native.FanoutRow{LogID: rig.logID, List: &native.FanoutListEntry{
		LogSeq: list + 1, WriteID: writeID(40), FirstSeq: list + 1, StoredAt: time.Now().Add(-time.Hour).UnixNano(),
		LogID: look.Identity{Stream: rig.stores.Log.Now.Stream, Loss: lossBefore}.String(), RecordsID: fanouttest.FixtureRecordsID,
	}})
	rig.mail(rig.foreign(), "under the lost list's number, in the log "+now)
	start, err := rig.takeWith("second", rig)
	if err != nil {
		t.Fatalf("a row that names a list of an earlier log identity ended the takeover with %v, want no sign", err)
	}
	run := rig.served(start, nil)
	run.begin()
	next := rig.mail(session, "by the list that stands")
	rig.untilEntries(session, jsonNumber(next))
}

func TestASessionThatWasMovedBackGetsTheMailThatWaitedOnceItMovesAgain(t *testing.T) {
	for _, c := range []struct {
		name string
		ends bool
	}{{"its_end_stands", false}, {"its_end_has_ended_by_its_age", true}} {
		t.Run(c.name, func(t *testing.T) {
			rig := newRig(t)
			session := rig.name(0)
			now := rig.identities(0, 0)
			run := rig.served(rig.take("first"), nil)
			run.begin()
			rig.list(session)
			first := rig.mail(session, "in the first stay")
			rig.untilEntries(session, jsonNumber(first))
			rig.entry(fanouttest.FixtureListEntry{Session: session, Kind: route.EntryMoveBackEnd, Change: 2}, nil)
			left := rig.mail(rig.foreign(), "the last number that is settled on the old path")
			rig.passed(left)
			if c.ends {
				run.stop()
				start := rig.take("second")
				for i := range start.Lists {
					start.Lists[i].Entry.StoredAt = time.Now().Add(-73 * time.Hour).UnixNano()
				}
				run = rig.served(start, nil)
				run.begin()
			}
			one, two := rig.mail(session, "while it sleeps"), rig.mail(session, "and once more")
			rig.passed(two)
			if got := sourcesOf(rig.copies(session)); !slices.Equal(got, []uint64{first}) {
				t.Fatalf("a session on the old path has copies of %v, want only %d of its first stay", got, first)
			}
			rig.moved(session, 3, look.Known{LogID: now, Seq: left})
			last := rig.mail(session, "after the new move")
			rig.untilEntries(session, jsonNumber(first), jsonNumber(one), jsonNumber(two), jsonNumber(last))
		})
	}
}

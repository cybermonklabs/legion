//go:build natslive && unix

package slice

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestOneOwnerTellsABrokenChainBeforeTheNewListsCopies(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	broken, back, other := rig.name(0), rig.name(1), rig.name(2)
	for _, session := range []string{broken, back, other} {
		rig.list(session)
	}
	run := rig.runner(rig.take("first"), nil)
	run.begin()
	before := rig.mail(broken, "by the first list")
	rig.passed(before)
	rig.loseList(broken)
	rig.list(broken, topic)
	after := rig.publish(topic, "by the third list")
	rig.passed(after)
	want := []string{jsonNumber(before), native.FanoutGapListChainBroken, jsonNumber(after)}
	if got := rig.entriesOf(broken); !slices.Equal(got, want) {
		t.Errorf("a list that names a lost one before it gave the mailbox %v, want %v", got, want)
	}
	rig.writeBack(rig.newest(back), nil)
	next := rig.mail(back, "after the same list was written back")
	rig.passed(next)
	if got, want := rig.entriesOf(back), []string{jsonNumber(next)}; !slices.Equal(got, want) {
		t.Errorf("the same list written back gave the mailbox %v, want %v", got, want)
	}
	last := rig.mail(other, "last")
	rig.passed(last)
	if got := rig.entriesOf(broken); !slices.Equal(got, want) {
		t.Errorf("one broken chain was told as %v, want %v", got, want)
	}
}

func TestThePlaceWaitsForTheGapOfABrokenChain(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	broken, other := rig.name(0), rig.name(1)
	rig.list(broken)
	rig.list(other)
	first := rig.runner(rig.take("first"), nil)
	held := make(chan route.Copy, 8)
	first.d.Writer = heldWriter{Writer: first.d.Writer, held: held, holds: func(c route.Copy) bool { return c.Kind == native.SessionLiveGap }}
	first.Runner = New(first.cfg, first.d)
	first.begin()
	rig.passed(rig.mail(broken, "by the first list"))
	rig.loseList(broken)
	list := rig.list(broken)
	testwait.Receive(t, "the gap to be under way", held)
	passing := rig.mail(other, "passes the held gap")
	testwait.Until(t, "the other session's row", func() (uint64, bool) {
		row, _ := rig.row(other)
		return row.LogSeq, row.LogSeq == passing
	})
	ticks := first.Counts().Read
	rig.mail(rig.foreign(), "one more message")
	testwait.Until(t, "one more message to be read", func() (int64, bool) {
		read := first.Counts().Read
		return read, read > ticks
	})
	time.Sleep(5 * first.cfg.PlaceEvery)
	first.stop()
	if place := rig.place(); place.LogSeq >= list {
		t.Errorf("the place passed the list at %d to %d before its gap was stored", list, place.LogSeq)
	}
	second := rig.runner(rig.take("second"), nil)
	second.begin()
	last := rig.mail(broken, "after the takeover")
	rig.passed(last)
	if got := reasonsOf(t, rig, broken); !slices.Equal(got, []string{native.FanoutGapListChainBroken}) {
		t.Fatalf("the new owner told %v, want the gap that the former owner had not stored", got)
	}
}

func TestTheNextOwnerFindsWhatStandsBelowALateWord(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session := rig.name(0)
	rig.list(session)
	first := rig.runner(rig.take("first"), nil)
	first.d.State = heldRows{State: rig.states, held: make(chan struct{}, 1), holds: func(_ string, row native.FanoutRow) bool { return row.Copy > 1 }}
	first.Runner = New(first.cfg, first.d)
	first.begin()
	one := rig.mail(session, "one")
	rig.passed(one)
	two := rig.mail(session, "two")
	rig.loseList(session)
	list := rig.list(session)
	gap := testwait.Until(t, "the gap of the broken chain", func() (storedCopy, bool) {
		copies := rig.copies(session)
		newest := copies[len(copies)-1]
		return newest, newest.header.Kind == native.SessionLiveGap
	})
	first.stop()
	word := rig.storedKind(native.SessionMailCopyKindProjectRemoved, session, gap.seq, one, strings.Repeat("ab", 32))

	second := rig.runner(rig.take("second"), nil)
	reading := make(chan struct{})
	defer close(reading)
	second.holds.beforeMail = func(uint64) { <-reading }
	second.begin()
	rig.passed(list)
	if made := rig.madeOf(session, two); made != 1 {
		t.Errorf("a word that was written late is the newest entry, and the next owner left %d copies of the message below it, want one", made)
	}
	if got := reasonsOf(t, rig, session); !slices.Equal(got, []string{native.FanoutGapListChainBroken}) {
		t.Errorf("a word that was written late is the newest entry, and the mailbox tells %v, want the gap below it once", got)
	}
	if row, _ := rig.row(session); row.Copy != word || row.LogSeq != two {
		t.Fatalf("the row is at entry %d with message %d, want the word's entry %d with message %d", row.Copy, row.LogSeq, word, two)
	}
}

func TestALostRowThatStandsBelowAWordOrAnotherGapIsToldOnce(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	names := []string{rig.name(0), rig.name(1)}
	for _, name := range names {
		rig.list(name)
	}
	first := rig.runner(rig.take("first"), nil)
	first.begin()
	one := []uint64{rig.mail(names[0], "one"), rig.mail(names[1], "one")}
	rig.passed(one[1])
	first.stop()
	for _, name := range names {
		rig.forgetRow(name)
	}
	last := []uint64{rig.mail(names[0], "two"), rig.mail(names[1], "two")}
	second := rig.runner(rig.take("second"), nil)
	held := make(chan route.Copy, len(names))
	second.d.Writer = heldWriter{Writer: second.d.Writer, held: held, holds: func(c route.Copy) bool { return c.Kind != native.SessionLiveGap }}
	second.d.State = heldRows{State: rig.states, held: make(chan struct{}, 1), holds: func(string, native.FanoutRow) bool { return true }}
	second.Runner = New(second.cfg, second.d)
	second.begin()
	for range names {
		testwait.Receive(t, "the copy behind the gap to be under way", held)
	}
	second.stop()
	rig.storedKind(native.SessionMailCopyKindProjectRemoved, names[0], rig.copies(names[0])[1].seq, one[0], strings.Repeat("ab", 32))
	rig.storedGap(names[1], rig.copies(names[1])[1].seq, native.FanoutGap{Reason: native.FanoutGapListMissing, LastLostLogSeq: one[1], Since: 1})

	third := rig.runner(rig.take("third"), nil)
	third.begin()
	rig.passed(last[1])
	want := [][]string{{native.FanoutGapRowLost}, {native.FanoutGapRowLost, native.FanoutGapListMissing}}
	for i, above := range []string{"a word", "a gap with a number"} {
		if got := reasonsOf(t, rig, names[i]); !slices.Equal(got, want[i]) || rig.madeOf(names[i], last[i]) != 1 {
			t.Fatalf("the former owner told the lost row below %s, and the mailbox tells %v with %d copies of the next message, want %v and one copy", above, got, rig.madeOf(names[i], last[i]), want[i])
		}
	}
}

type recordWithout struct {
	*rig
	lost func(StoredList, uint64) bool
}

func (r recordWithout) Entries(_ context.Context, _ int, _ string, place uint64) ([]StoredList, error) {
	return entriesFrom(slices.DeleteFunc(r.entriesNow(), func(list StoredList) bool { return r.lost(list, place) }), place), nil
}

func TestThePlaceWaitsForTheRowThatNamesAList(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session, other := rig.name(0), rig.name(1)
	rig.list(session, topic)
	rig.list(other)
	first := rig.runner(rig.take("first"), nil)
	ending := make(chan struct{}, 1)
	first.d.State = heldRows{State: rig.states, held: ending, holds: func(name string, row native.FanoutRow) bool {
		return name == session && row.List != nil && row.List.WriteID == writeID(2)
	}}
	first.Runner = New(first.cfg, first.d)
	first.begin()
	rig.passed(rig.publish(topic, "by the first list"))
	ended := rig.list(session)
	testwait.Receive(t, "the row that names the second list to be under way", ending)
	passing := rig.mail(other, "passes the held row")
	testwait.Until(t, "the other session's row", func() (uint64, bool) {
		row, _ := rig.row(other)
		return row.LogSeq, row.LogSeq == passing
	})
	time.Sleep(5 * first.cfg.PlaceEvery)
	first.stop()
	start, err := rig.takeWith("second", recordWithout{rig, func(list StoredList, place uint64) bool {
		return list.Entry.Seq == ended && place >= ended
	}})
	if err != nil {
		t.Fatal(err)
	}
	second := rig.runner(start, nil)
	second.begin()
	late := rig.publish(topic, "after the topic ended")
	rig.passed(late)
	if got := sourcesOf(rig.copies(session)); slices.Contains(got, late) {
		t.Fatalf("the topic that the list at %d ended was copied after a takeover: copies of %v", ended, got)
	}
}

func TestARowsListThatNobodyHoldsStopsTheTakeover(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session := rig.name(0)
	rig.list(session)
	first := rig.runner(rig.take("first"), nil)
	first.begin()
	list := rig.list(session, topic)
	rig.passed(rig.mail(session, "by the second list"))
	first.stop()
	lost := recordWithout{rig, func(entry StoredList, _ uint64) bool { return entry.Entry.Seq == list }}
	start, err := rig.takeWith("reads the log", lost)
	if err != nil {
		t.Fatalf("a list that only the log holds ended the takeover with %v", err)
	}
	reads := rig.runner(start, nil)
	reads.begin()
	owed := rig.publish(topic, "on the second list's topic")
	rig.passed(owed)
	reads.stop()
	if rig.madeOf(session, owed) != 1 {
		t.Fatalf("a start went on without the list %d that its row names and only the log holds: no copy of message %d on its topic", list, owed)
	}
	row, _ := rig.row(session)
	stood := row.List.StoredAt
	row.List.StoredAt -= 1e6
	rig.put(rig.rowKey(session), row)
	ctx, cancel := context.WithCancel(rig.ctx)
	defer cancel()
	takeover := rig.takeover("second")
	takeover.Entries = lost
	ended := make(chan error, 1)
	go func() {
		_, err := Take(ctx, Config{Slice: rig.slice, RecordsID: fanouttest.FixtureRecordsID, RetryEvery: 20 * time.Millisecond}, takeover)
		ended <- err
	}()
	testwait.Until(t, "the place to say "+native.FanoutStopSignNote, func() (native.FanoutPlace, bool) {
		select {
		case err := <-ended:
			t.Fatalf("a takeover with a row whose list neither the record nor the log holds ended with %v, want it to wait for a note", err)
		default:
		}
		place := rig.place()
		return place, place.Stopped != nil && place.Stopped.Cause == native.FanoutStopSignNote
	})
	note, revision, err := rig.states.ReadSign(rig.ctx, rig.slice)
	if err != nil || note.Store != rig.logID || note.Seq != list || note.WriteID != row.List.WriteID || note.StoredAt != millis(row.List.StoredAt) {
		t.Fatalf("a row whose list neither the record nor the log holds left the note %+v (%v), want the list at %d that was stored at %d, not at %d", note, err, list, row.List.StoredAt, stood)
	}
	cancel()
	if err := testwait.Receive(t, "the waiting take to end", ended); !errors.Is(err, ErrLossSign) {
		t.Fatalf("a take that waited for the note ended with %v, want %v", err, ErrLossSign)
	}
	rig.endSign(rig.slice, revision)
	row.List.StoredAt = time.Now().Add(-71*time.Hour - time.Minute).UnixNano()
	rig.put(rig.rowKey(session), row)
	rig.endLogBelow(rig.place().LogSeq)
	if _, err := rig.takeWith("third", lost); err != nil {
		t.Fatalf("a row whose list ended by its age gave %v, want no sign", err)
	}
}

func TestAListWrittenBackCountsFromItsNewNumber(t *testing.T) {
	rig := newRig(t)
	session, late := rig.name(0), rig.name(1)
	place := native.FanoutPlace{LogID: rig.logID, MailboxID: rig.mailboxID, Began: &native.FanoutBegan{LogID: strings.Repeat("0", 32)}}
	rows := make(map[string]Row)
	for _, name := range []string{session, late} {
		rows[name] = rig.store(name, native.FanoutRow{LogID: rig.logID, List: &native.FanoutListEntry{
			LogSeq: 20, WriteID: writeID(9), FirstSeq: 10, StoredAt: time.Now().UnixNano(), LogID: strings.Repeat("0", 32), RecordsID: fanouttest.FixtureRecordsID,
		}})
	}
	start := rig.start("first")
	start.Place, start.Rows = place, rows
	run := rig.served(start, nil)
	run.begin()
	header := nats.Header{fanouttest.FixtureListWriteHeader: {writeID(9)}, firstWriteHeader: {writeID(8)}}
	list := rig.entry(fanouttest.FixtureListEntry{Session: session, Kind: route.EntryList, Topics: []string{topic}, Change: 1}, header)
	mail := rig.publish(topic, "by the list written back")
	rig.passed(mail)
	row, _ := rig.row(session)
	if row.List == nil || row.List.LogSeq != list || row.List.FirstSeq != list {
		t.Fatalf("the row names %+v, want the list at %d with that number as its first-writing number too", row.List, list)
	}
	if got := sourcesOf(rig.copies(session)); !slices.Equal(got, []uint64{mail}) {
		t.Errorf("the list written back at %d gave copies of %v, want %d", list, got, mail)
	}

	rig.capMailboxes(1)
	behind := rig.entry(fanouttest.FixtureListEntry{Session: late, Kind: route.EntryList, Topics: []string{topic}, Change: 1}, header)
	owed := rig.publish(topic, "while the mailbox refuses")
	mark := testwait.Until(t, "the mark of the refused copy", func() (native.FanoutBehind, bool) {
		mark, _, err := rig.states.ReadBehind(rig.ctx, rig.slice, late)
		return mark, err == nil
	})
	if mark.ListLogSeq != behind || mark.ListCountFrom != behind {
		t.Errorf("the mark's list is at %d and counts from %d, want %d for both", mark.ListLogSeq, mark.ListCountFrom, behind)
	}
	rig.capMailboxes(-1)
	testwait.Until(t, "the owed copy", func() ([]uint64, bool) {
		got := sourcesOf(rig.copies(late))
		return got, slices.Contains(got, owed)
	})
}

func TestAReplacementOlderByItsFirstWritingLeadsOn(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	a, b, c := rig.name(0), rig.name(1), rig.name(2)
	for _, session := range []string{a, b, c} {
		rig.list(session)
	}
	first := rig.handover(a, b, nil)
	handed := rig.newest(a)
	rig.handover(b, c, nil)
	run := rig.runner(rig.take("first"), nil)
	run.begin()
	rig.writeBack(handed, nats.Header{firstSeqHeader: {jsonNumber(first)}})
	mail := rig.mail(a, "to a session replaced twice")
	rig.passed(mail)
	if got := sourcesOf(rig.copies(c)); !slices.Equal(got, []uint64{mail}) {
		t.Errorf("mail of a session whose replacement was written back reached the end of its chain as %v, want %d", got, mail)
	}
	if got := sourcesOf(rig.copies(a)); len(got) != 0 {
		t.Errorf("mail of a replaced session went into its own mailbox: %v", got)
	}
}

func TestALostPlaceStillTellsWhatALostListAndEarlySubagentMailMean(t *testing.T) {
	rig := newRig(t)
	rests, parent := rig.name(0), rig.name(1)
	rig.mail(rig.foreign(), "ended by its age")
	begun := rig.mail(rig.foreign(), "the first message that stands")
	rig.endLogBelow(begun)
	rig.publish(childOf(parent), "before the parent's list")
	above := rig.entry(fanouttest.FixtureListEntry{Session: rests, Kind: route.EntryList, Change: 1}, nats.Header{restsOnHeader: {"1"}})
	rig.list(parent)
	toRests, toParent := rig.mail(rests, "after its list"), rig.mail(parent, "after its list")
	run := rig.runner(rig.take("first"), nil)
	run.begin()
	rig.passed(toParent)
	for session, want := range map[string][]string{
		rests:  {native.FanoutGapStoodStill, native.FanoutGapListMissing, jsonNumber(toRests)},
		parent: {native.FanoutGapStoodStill, native.FanoutGapSubagentMailBeforeList, jsonNumber(toParent)},
	} {
		if got := rig.entriesOf(session); !slices.Equal(got, want) {
			t.Errorf("a slice that lost its place gave %s the mailbox %v, want %v", session, got, want)
		}
	}
	if gaps := gapsOf(t, rig, rests); len(gaps) == 2 && gaps[1].LastLostLogSeq != above-1 {
		t.Errorf("the missing list is told through %d, want %d", gaps[1].LastLostLogSeq, above-1)
	}
}

type unreadLists struct {
	*rig
	sessions []string
}

func (r unreadLists) Entries(ctx context.Context, slice int, logID string, place uint64) ([]StoredList, error) {
	lists, err := r.rig.Entries(ctx, slice, logID, place)
	return lists, errors.Join(err, notRead(r.sessions))
}

type notRead []string

func (n notRead) Error() string { return "an earlier list is not readable" }

func (n notRead) Unread() []string { return n }

func TestAChainThatCannotBeReadIsToldAtTheStart(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	unread, other := rig.name(0), rig.name(1)
	rig.list(unread)
	rig.list(other)
	rig.settled(rig.mail(other, "before the takeover"))
	start, err := rig.takeWith("second", unreadLists{rig, []string{unread}})
	if err != nil {
		t.Fatalf("an unreadable chain of one session ended the takeover with %v", err)
	}
	run := rig.runner(start, nil)
	run.begin()
	mail := rig.mail(unread, "after the start")
	rig.passed(mail)
	if got, want := rig.entriesOf(unread), []string{native.FanoutGapChainNotReadable, jsonNumber(mail)}; !slices.Equal(got, want) {
		t.Errorf("the session with the unreadable chain has %v, want %v", got, want)
	}
	if got := reasonsOf(t, rig, other); len(got) != 0 {
		t.Errorf("another session was told %v", got)
	}
}

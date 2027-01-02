//go:build natslive && unix

package slice

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/oldlog"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// recordBefore gives what the records say while that of a session still lacks its handover, and while nothing leads
// the unnamed ones to a session of the slice. Once the slice runs, the names that the damaged ones replaced and the
// lists of the unlisted ones cannot be read, and the record of a session names the ones that taken gives it already.
type recordBefore struct {
	*rig
	handover                   uint64
	unnamed, damaged, unlisted []string
	taken                      map[string][]string
}

func (r recordBefore) Entries(_ context.Context, _ int, _ string, place uint64) ([]StoredList, error) {
	return entriesFrom(slices.DeleteFunc(r.entriesNow(), func(list StoredList) bool {
		return list.Entry.Seq == r.handover || slices.Contains(r.unnamed, list.Entry.Session)
	}), place), nil
}

func (r *rig) runFromRecords(process string, records recordBefore) *chainReads {
	r.t.Helper()
	takeover, history := r.takeover(process), &chainReads{rig: r}
	history.History = oldlog.NewWalker(chainStores{rigStores: rigStores{r}, records: records, read: &history.sessions})
	takeover.Entries, takeover.History = records, oldlog.NewWalker(chainStores{rigStores: rigStores{r}})
	start, err := Take(r.ctx, Config{Slice: r.slice, RecordsID: fanouttest.FixtureRecordsID, RetryEvery: 20 * time.Millisecond}, takeover)
	if err != nil {
		r.t.Fatal(err)
	}
	r.runner(start, func(_ *Config, d *Dependencies) { d.History = history }).begin()
	return history
}

// chainStores gives the names that a session has replaced as its record does: only those whose handovers lead to it.
type chainStores struct {
	rigStores
	records recordBefore
	read    *atomic.Int64
}

func (s chainStores) Recorded(ctx context.Context, session string, log look.Ancestry) ([]oldlog.Listed, error) {
	if s.read != nil {
		s.read.Add(1)
	}
	if slices.Contains(s.records.unlisted, session) {
		return nil, fmt.Errorf("%w: the lists of %s", oldlog.ErrListUnreadable, session)
	}
	return s.rigStores.Recorded(ctx, session, log)
}

func (s chainStores) Leads(_ context.Context, session string) ([]string, error) {
	if slices.Contains(s.records.damaged, session) {
		return nil, fmt.Errorf("%w: the names that %s replaced", oldlog.ErrListUnreadable, session)
	}
	names := append([]string{session}, s.records.taken[session]...)
	for i := 0; i < len(names); i++ {
		for _, list := range s.r.entriesNow() {
			if e := list.Entry; e.Kind == route.EntryHandover && e.Successor == names[i] && !slices.Contains(names, e.Session) {
				names = append(names, e.Session)
			}
		}
	}
	return names[1:], nil
}

// chainReads counts the reads of chains and those of a session's lists, and refuses a limit over all requests of one
// chain beside that of the test, since a slice would wait for good at a chain that takes longer.
type chainReads struct {
	History
	rig             *rig
	reads, sessions atomic.Int64
}

func (h *chainReads) At(ctx context.Context, session string, mark native.FanoutBehind) ([]route.ListEntry, error) {
	h.reads.Add(1)
	test, _ := h.rig.ctx.Deadline()
	if end, limited := ctx.Deadline(); limited && !end.Equal(test) {
		h.rig.t.Error("the lists behind a handover are read under one limit for all of them")
	}
	return h.History.At(ctx, session, mark)
}

func TestATakeoverFollowsAHandoverThatOnlyTheRowNames(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session, next := rig.name(0), rig.foreign()
	rig.list(session)
	rig.list(next)
	rig.entry(fanouttest.FixtureListEntry{Session: next, Kind: route.EntryMoveBackEnd, Change: 1}, nil)
	handover := rig.handover(session, next, nil)
	before := rig.settled(rig.mail(session, "before the takeover"))

	rig.runFromRecords("second", recordBefore{rig: rig, handover: handover, unnamed: []string{next}})
	after := rig.mail(session, "after the takeover")
	rig.passed(after)
	if got, want := rig.entriesOf(session), []string{jsonNumber(before), jsonNumber(after)}; !slices.Equal(got, want) {
		t.Errorf("a session whose successor is back on the old path has %v in its mailbox, want %v", got, want)
	}
}

func TestAStartTakesEachListThatARowNamesFromTheLog(t *testing.T) {
	rig := newRig(t)
	old, middle, next := rig.name(0), rig.name(1), rig.name(2)
	rig.list(middle)
	rig.handover(old, middle, nil)
	rig.list(next)
	rig.handover(middle, next, nil)
	sessions := []string{old, middle, next}
	for _, session := range sessions {
		list := rig.newest(session).Entry
		rig.put(rig.rowKey(session), native.FanoutRow{LogID: rig.logID, List: &native.FanoutListEntry{
			LogSeq: list.Seq, WriteID: list.WriteID, FirstSeq: list.Seq, StoredAt: list.StoredAt, LogID: rig.logID, RecordsID: fanouttest.FixtureRecordsID,
		}})
	}
	rig.putPlace(rig.placeAt(rig.mail(rig.foreign(), "behind every list")))
	takeover := rig.takeover("the owner")
	takeover.Entries, takeover.History = recordBefore{rig: rig, unnamed: sessions}, oldlog.NewWalker(rigStores{rig})
	start, err := Take(rig.ctx, Config{Slice: rig.slice, RecordsID: fanouttest.FixtureRecordsID, RetryEvery: 20 * time.Millisecond}, takeover)
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range sessions {
		var held []StoredList
		for _, list := range start.Lists {
			if list.Entry.Session == session {
				held = append(held, list)
			}
		}
		if len(held) != 1 || held[0].Raw == nil {
			t.Errorf("the start holds the lists %+v of %s, want the one that its row names once, with its stored text, which a mark needs", held, session)
		}
	}
}

func TestAHandoverThatIsReadLiveFollowsTheListsBelowTheStart(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	direct, through, middle, next := rig.name(0), rig.name(1), rig.named(1, false), rig.foreign()
	for _, session := range []string{direct, through, middle, next} {
		rig.list(session)
	}
	rig.entry(fanouttest.FixtureListEntry{Session: next, Kind: route.EntryMoveBackEnd, Change: 1}, nil)
	directBefore := rig.mail(direct, "before the takeover")
	throughBefore := rig.settled(rig.mail(through, "before the takeover"))
	rig.runFromRecords("second", recordBefore{rig: rig, unnamed: []string{next}})

	rig.handover(direct, next, nil)
	toDirect := rig.mail(direct, "for a session whose successor is back on the old path")
	rig.handover(through, middle, nil)
	rig.handover(middle, next, nil)
	toThrough := rig.mail(through, "for one whose chain ends there")
	rig.passed(toThrough)
	for session, want := range map[string][]string{direct: {jsonNumber(directBefore), jsonNumber(toDirect)}, through: {jsonNumber(throughBefore), jsonNumber(toThrough)}} {
		if got := rig.entriesOf(session); !slices.Equal(got, want) {
			t.Errorf("%s has %v in its mailbox, want %v", session, got, want)
		}
	}
}

// The chains old, middle, next: the first handover is below the slice's start, and the second is read live. In the other
// chain one more name leads to middle before that.
func TestAHandoverToASessionOfTheSliceBringsTheNamesBehindIt(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	type chain struct{ old, middle, next string }
	alone, joined := chain{rig.named(0, false), rig.named(1, false), rig.name(0)}, chain{rig.named(2, false), rig.named(3, false), rig.name(1)}
	other := rig.named(4, false)
	for _, session := range []string{alone.old, alone.middle, alone.next, joined.old, joined.middle, joined.next, other} {
		rig.list(session)
	}
	rig.handover(alone.old, alone.middle, nil)
	rig.handover(joined.old, joined.middle, nil)
	rig.settled(rig.mail(rig.name(2), "before the takeover"))
	rig.runFromRecords("second", recordBefore{rig: rig, unnamed: []string{alone.old, alone.middle, joined.old, joined.middle, other}})

	rig.handover(other, joined.middle, nil)
	rig.handover(alone.middle, alone.next, nil)
	rig.handover(joined.middle, joined.next, nil)
	want := map[string][]string{}
	for _, c := range []chain{alone, joined} {
		for _, session := range []string{c.old, c.middle, c.next} {
			want[c.next] = append(want[c.next], jsonNumber(rig.mail(session, "after both handovers")))
		}
	}
	rig.passed(rig.mail(rig.name(2), "the last"))
	for session, want := range want {
		if got := rig.entriesOf(session); !slices.Equal(got, want) {
			t.Errorf("the newest session of a chain has %v in its mailbox, want %v: the mail of each name of the chain", got, want)
		}
	}
}

// The names behind two sessions that hand over cannot be read, so the newest session of each chain can lose mail. The
// second one's handover is written again, and since its first writing its successor has handed over too. A third session
// hands over to one whose lists cannot be read, and nobody else can be told of that.
func TestAHandoverBehindWhichAListCannotBeReadIsTold(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	direct, further, handing := rig.name(0), rig.name(1), rig.name(3)
	middle, through, other, unlisted := rig.named(0, false), rig.named(1, false), rig.named(2, false), rig.named(3, false)
	for _, session := range []string{direct, further, handing, middle, through, other, unlisted} {
		rig.list(session)
	}
	first := rig.handover(other, through, nil)
	rig.handover(through, further, nil)
	rig.settled(rig.mail(rig.name(2), "before the takeover"))
	rig.runFromRecords("second", recordBefore{rig: rig, unnamed: []string{middle, through, other, unlisted}, damaged: []string{middle, other}, unlisted: []string{unlisted}})

	rig.handover(middle, direct, nil)
	rig.handover(other, through, nats.Header{firstSeqHeader: {strconv.FormatUint(first, 10)}})
	rig.handover(handing, unlisted, nil)
	want := map[string][]string{handing: {native.FanoutGapChainNotReadable}}
	for _, session := range []string{direct, further} {
		want[session] = []string{native.FanoutGapChainNotReadable, jsonNumber(rig.mail(session, "after the handover"))}
	}
	rig.passed(rig.mail(rig.name(2), "the last"))
	for session, want := range want {
		if got := rig.entriesOf(session); !slices.Equal(got, want) {
			t.Errorf("%s has %v in its mailbox after a handover behind which a list cannot be read, want %v", session, got, want)
		}
	}
}

// A session that takes over many at once has all their names in its record before the first of them hands over.
func TestHandoversOfManySessionsToOneReadTheListsOfEachOnce(t *testing.T) {
	const many = 12
	rig := newRig(t)
	rig.begun()
	next, old := rig.name(0), make([]string, many)
	rig.list(next)
	for i := range old {
		old[i] = rig.named(i, false)
		rig.list(old[i])
	}
	rig.settled(rig.mail(rig.name(1), "before the takeover"))
	history := rig.runFromRecords("second", recordBefore{rig: rig, unnamed: old, taken: map[string][]string{next: old}})

	for _, session := range old {
		rig.handover(session, next, nil)
	}
	var want []string
	for _, session := range old {
		want = append(want, jsonNumber(rig.mail(session, "after all handovers")))
	}
	rig.passed(rig.mail(rig.name(1), "the last"))
	if got := rig.entriesOf(next); !slices.Equal(got, want) {
		t.Errorf("the session that took over has %v in its mailbox, want %v", got, want)
	}
	if got := history.sessions.Load(); got > 2*many {
		t.Errorf("%d handovers to one session read the lists of %d sessions, want those of each and of their successor", many, got)
	}
}

// The read service writes each handover again once a day, and a session can have replaced a thousand others.
func TestAHandoverThatIsWrittenAgainReadsNoNamesAgain(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	next, old := rig.name(0), rig.named(0, false)
	rig.list(next)
	rig.list(old)
	rig.settled(rig.mail(rig.name(1), "before the takeover"))
	history := rig.runFromRecords("second", recordBefore{rig: rig, unnamed: []string{old}})

	var want []string
	for range 3 {
		rig.handover(old, next, nil)
		want = append(want, jsonNumber(rig.mail(old, "after a writing of the handover")))
	}
	rig.passed(rig.mail(rig.name(1), "the last"))
	if got := rig.entriesOf(next); !slices.Equal(got, want) {
		t.Errorf("the newest session has %v in its mailbox, want %v", got, want)
	}
	if got := history.reads.Load(); got != 1 {
		t.Errorf("three writings of one handover had the names behind it read %d times, want once", got)
	}
}

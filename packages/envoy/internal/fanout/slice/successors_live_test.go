//go:build natslive && unix

package slice

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/oldlog"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// recordBefore gives what the records say while that of a session still lacks its handover, and while nothing leads
// the unnamed ones to a session of the slice. The records of the damaged ones cannot be read once the slice runs.
type recordBefore struct {
	*rig
	handover         uint64
	unnamed, damaged []string
}

func (r recordBefore) Entries(_ context.Context, _ int, _ string, place uint64) ([]StoredList, error) {
	return entriesFrom(slices.DeleteFunc(r.entriesNow(), func(list StoredList) bool {
		return list.Entry.Seq == r.handover || slices.Contains(r.unnamed, list.Entry.Session)
	}), place), nil
}

func (r *rig) runFromRecords(process string, records recordBefore) *chainReads {
	r.t.Helper()
	takeover, history := r.takeover(process), &chainReads{History: oldlog.NewWalker(chainStores{rigStores{r}, records.damaged}), rig: r}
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
	damaged []string
}

func (s chainStores) Leads(_ context.Context, session string) ([]string, error) {
	if slices.Contains(s.damaged, session) {
		return nil, fmt.Errorf("%w: the names that %s replaced", oldlog.ErrListUnreadable, session)
	}
	names := []string{session}
	for i := 0; i < len(names); i++ {
		for _, list := range s.r.entriesNow() {
			if e := list.Entry; e.Kind == route.EntryHandover && e.Successor == names[i] && !slices.Contains(names, e.Session) {
				names = append(names, e.Session)
			}
		}
	}
	return names[1:], nil
}

// chainReads counts the reads of chains, and refuses a limit over all requests of one beside that of the test, since a
// slice would wait for good at a chain that takes longer.
type chainReads struct {
	History
	rig   *rig
	reads atomic.Int64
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

// The mail of the oldest name is lost in both chains. The second one's handover leads to a name that had handed over
// below the slice's start.
func TestAHandoverBehindWhichANameCannotBeReadTellsTheNewestSession(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	direct, further := rig.name(0), rig.name(1)
	middle, through, other := rig.named(0, false), rig.named(1, false), rig.named(2, false)
	for _, session := range []string{direct, further, middle, through, other} {
		rig.list(session)
	}
	rig.handover(through, further, nil)
	rig.settled(rig.mail(rig.name(2), "before the takeover"))
	rig.runFromRecords("second", recordBefore{rig: rig, unnamed: []string{middle, through, other}, damaged: []string{direct, through}})

	rig.handover(middle, direct, nil)
	rig.handover(other, through, nil)
	want := map[string][]string{}
	for _, session := range []string{direct, further} {
		want[session] = []string{native.FanoutGapChainNotReadable, jsonNumber(rig.mail(session, "after the handover"))}
	}
	rig.passed(rig.mail(rig.name(2), "the last"))
	for session, want := range want {
		if got := rig.entriesOf(session); !slices.Equal(got, want) {
			t.Errorf("the newest session of a chain with a name that cannot be read has %v in its mailbox, want %v", got, want)
		}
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

//go:build natslive && unix

package slice

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/oldlog"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// recordBefore gives what the records say while that of a session still lacks its handover, and while nothing leads
// the unnamed ones to a session of the slice.
type recordBefore struct {
	*rig
	handover uint64
	unnamed  []string
}

func (r recordBefore) Entries(_ context.Context, _ int, _ string, place uint64) ([]StoredList, error) {
	return entriesFrom(slices.DeleteFunc(r.entriesNow(), func(list StoredList) bool {
		return list.Entry.Seq == r.handover || slices.Contains(r.unnamed, list.Entry.Session)
	}), place), nil
}

func (r *rig) runFromRecords(process string, records recordBefore) {
	r.t.Helper()
	takeover, history := r.takeover(process), unlimited{oldlog.NewWalker(rigStores{r}), r.t}
	takeover.Entries, takeover.History = records, history
	start, err := Take(r.ctx, Config{Slice: r.slice, RecordsID: fanouttest.FixtureRecordsID, RetryEvery: 20 * time.Millisecond}, takeover)
	if err != nil {
		r.t.Fatal(err)
	}
	r.runner(start, func(_ *Config, d *Dependencies) { d.History = history }).begin()
}

// unlimited refuses a limit over all reads of a chain, since a slice would wait for good at a chain that takes longer.
type unlimited struct {
	History
	t *testing.T
}

func (h unlimited) At(ctx context.Context, session string, mark native.FanoutBehind) ([]route.ListEntry, error) {
	if _, limited := ctx.Deadline(); limited {
		h.t.Error("the lists behind a handover are read under one limit for all of them")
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

	rig.runFromRecords("second", recordBefore{rig, handover, []string{next}})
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

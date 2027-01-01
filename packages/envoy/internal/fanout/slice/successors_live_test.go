//go:build natslive && unix

package slice

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/oldlog"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// recordBefore gives what the records say while that of a session still lacks its handover.
type recordBefore struct {
	*rig
	handover uint64
	next     string
}

func (r recordBefore) Entries(_ context.Context, _ int, _ string, place uint64) ([]StoredList, error) {
	return entriesFrom(slices.DeleteFunc(r.entriesNow(), func(list StoredList) bool {
		return list.Entry.Seq == r.handover || list.Entry.Session == r.next
	}), place), nil
}

func (r *rig) runFromRecords(process string, records recordBefore) {
	r.t.Helper()
	takeover, history := r.takeover(process), oldlog.NewWalker(rigStores{r})
	takeover.Entries, takeover.History = records, history
	start, err := Take(r.ctx, Config{Slice: r.slice, RecordsID: fanouttest.FixtureRecordsID, RetryEvery: 20 * time.Millisecond}, takeover)
	if err != nil {
		r.t.Fatal(err)
	}
	r.runner(start, func(_ *Config, d *Dependencies) { d.History = history }).begin()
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

	rig.runFromRecords("second", recordBefore{rig, handover, next})
	after := rig.mail(session, "after the takeover")
	rig.passed(after)
	if got, want := rig.entriesOf(session), []string{jsonNumber(before), jsonNumber(after)}; !slices.Equal(got, want) {
		t.Errorf("a session whose successor is back on the old path has %v in its mailbox, want %v", got, want)
	}
}

func TestAHandoverThatIsReadLiveFollowsTheListsBelowTheStart(t *testing.T) {
	rig := newRig(t)
	direct, through, middle, next := rig.name(0), rig.name(1), rig.named(1, false), rig.foreign()
	for _, session := range []string{direct, through, middle, next} {
		rig.list(session)
	}
	passed := rig.entry(fanouttest.FixtureListEntry{Session: next, Kind: route.EntryMoveBackEnd, Change: 1}, nil)
	rig.putPlace(native.FanoutPlace{
		LogID: rig.logID, LogSeq: passed, LogAt: rig.storedAt(bus.Stream, passed).UnixNano(), MailboxID: rig.mailboxID, Began: &native.FanoutBegan{LogID: rig.logID},
	})
	rig.runFromRecords("first", recordBefore{rig: rig, next: next})

	rig.handover(direct, next, nil)
	toDirect := rig.mail(direct, "for a session whose successor is back on the old path")
	rig.handover(through, middle, nil)
	rig.handover(middle, next, nil)
	toThrough := rig.mail(through, "for one whose chain ends there")
	rig.passed(toThrough)
	for session, mail := range map[string]uint64{direct: toDirect, through: toThrough} {
		if got, want := rig.entriesOf(session), []string{jsonNumber(mail)}; !slices.Equal(got, want) {
			t.Errorf("%s has %v in its mailbox, want %v", session, got, want)
		}
	}
}

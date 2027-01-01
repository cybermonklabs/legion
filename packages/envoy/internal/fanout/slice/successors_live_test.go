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

func TestATakeoverFollowsAHandoverThatOnlyTheRowNames(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session, next := rig.name(0), rig.foreign()
	rig.list(session)
	rig.list(next)
	rig.entry(fanouttest.FixtureListEntry{Session: next, Kind: route.EntryMoveBackEnd, Change: 1}, nil)
	handover := rig.handover(session, next, nil)
	before := rig.settled(rig.mail(session, "before the takeover"))

	takeover := rig.takeover("second")
	takeover.Entries, takeover.History = recordBefore{rig, handover, next}, oldlog.NewWalker(rigStores{rig})
	start, err := Take(rig.ctx, Config{Slice: rig.slice, RecordsID: fanouttest.FixtureRecordsID, RetryEvery: 20 * time.Millisecond}, takeover)
	if err != nil {
		t.Fatal(err)
	}
	run := rig.runner(start, nil)
	run.begin()
	after := rig.mail(session, "after the takeover")
	rig.passed(after)
	if got, want := rig.entriesOf(session), []string{jsonNumber(before), jsonNumber(after)}; !slices.Equal(got, want) {
		t.Errorf("a session whose successor is back on the old path has %v in its mailbox, want %v", got, want)
	}
}

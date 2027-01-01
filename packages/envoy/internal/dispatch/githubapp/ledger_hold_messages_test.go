package githubapp

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A hold Dispatch writes to its ledger (ratelimit.Store.Record) and reports as the writer of the
// ledger does (limitstate.HoldOf into the Accumulator its github_rate messages are taken from) is
// in the next message, as main's TestEachHoldCarriesItsCauseScopeAndWhatItStops held (main
// internal/dispatch/redeliver/holds_test.go:201-233, whose sweep rows moved with the sweep to the
// listener, internal/redeliver/holds_test.go):
//
//   - a hold of twenty seconds that has ended, and is no longer in force in the ledger, before the
//     next message is still in it;
//   - a hold whose end has passed by the clock of the process that takes the message as well is
//     still in it, since the message says what held the calls since the last one;
//   - 50 writes of one live hold of installation 10 for one cause, each moving its end later by the
//     milliseconds between them, are one hold in the next message, under the id of its first
//     start, from that start to the last end.
func TestAHoldDispatchWroteIsInTheNextMessageAsOneHoldEvenOnceEnded(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	limits := ratelimit.New(database.Pool)
	limits.SetBy = "dispatch-holds/1"
	holds := githubrate.NewAccumulator()
	ctx := context.Background()

	// record writes a limit on installation id and reports its hold as the writer of the ledger
	// does (limitstate.HoldOf; githubapp.Client's own report of each limit it records).
	record := func(id int64, wait time.Duration) limitstate.Limit {
		t.Helper()
		limit, err := limits.Record(ctx, InstallationScope(id), wait, githubrate.CausePrimaryLimit)
		if err != nil {
			t.Fatalf("record a limit on installation %d: %v", id, err)
		}
		key := strconv.FormatInt(id, 10)
		holds.AddHold(key, limitstate.HoldOf(limit, limitstate.Held{Key: key, Kind: githubrate.ScopeInstallation, ID: key, Stops: githubrate.StopsAll}, 0))
		return limit
	}

	// A hold of twenty seconds, set and ended between two messages, is in the next one.
	record(9, 20*time.Second)
	ratelimittest.PassLimits(t, database) // the limits are judged by the database's clock
	if _, found, err := limits.InForce(ctx, InstallationScope(9)); err != nil || found {
		t.Fatalf("installation 9's limit is still in force after it passed (%t, %v)", found, err)
	}
	if _, got := holds.Take("9"); len(got) != 1 || got[0].Cause != githubrate.CausePrimaryLimit || got[0].ScopeID != "9" {
		t.Fatalf("the message after installation 9's twenty-second hold ended carries %+v, want that hold", got)
	}

	// A hold of a fifth of a second, whose end has passed by this process's clock too before the
	// next message is taken, is in it.
	short := record(11, 200*time.Millisecond)
	testwait.Until(t, "installation 11's hold to end by this process's clock", func() (time.Time, bool) {
		return short.Until, time.Now().After(short.Until)
	})
	if _, got := holds.Take("11"); len(got) != 1 || got[0].ScopeID != "11" || !got[0].Until.Before(time.Now()) {
		t.Fatalf("the message after installation 11's hold ended by this process's clock carries %+v, want that hold, ended", got)
	}

	// 50 writes of one live hold for one cause, each a little later than the last, are one hold.
	for range 50 {
		record(10, time.Minute)
	}
	last, first, _, _ := ratelimittest.RecordedHold(t, database, InstallationScope(10))
	_, got := holds.Take("10")
	if len(got) != 1 || got[0].HoldID != githubrate.HoldID(InstallationScope(10), first) ||
		!got[0].StartedAt.Equal(first) || !got[0].Until.Equal(last) || !last.After(first.Add(time.Minute)) {
		t.Fatalf("installation 10's message after 50 writes of one hold carries %d holds %+v; want one, %s, from %s to the last end %s",
			len(got), got, githubrate.HoldID(InstallationScope(10), first), first, last)
	}
}

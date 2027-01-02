package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/bootwork"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// Seed-finish polls the count of projects without term statistics totals every 2 s until it is 0,
// after the boot work wait and before it deletes the seed's idempotency keys.
func TestSeedFinishWaitsForEveryProjectsTermTotalsAfterTheBootWorkAndBeforeTheKeys(t *testing.T) {
	t.Parallel()
	var logged logtest.Buffer
	f, clock := fakeFinisher(15*time.Minute, &logged)
	start := *clock
	db := &fakeSeedDB{keyed: true, termTotals: true, counts: map[string][]int64{
		sqlUnpublishedEvents: {0}, sqlSearchTermTotalsOwed: {3, 1, 0}, sqlRequestKeysCount: {0},
	}}
	if err := f.finish(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if waited := clock.Sub(start); waited != 2*seedFinishPoll {
		t.Errorf("waited %s, want two polls of 2 s", waited)
	}
	if n := count(db.ran, sqlSearchTermTotalsOwed); n != 3 {
		t.Errorf("read the count of projects without totals %d times, want 3", n)
	}
	totals := slices.Index(db.ran, sqlSearchTermTotalsOwed)
	last := bootwork.Works[len(bootwork.Works)-1].Name
	if at, skipped := strings.Index(logged.String(), "no "+last+" "), strings.Index(logged.String(), "term statistics"); at < 0 || at > skipped {
		t.Errorf("the boot work's last Work, %s, was read at %d of the log, want it before the term totals wait at %d", last, at, skipped)
	}
	if keys := slices.Index(db.ran, sqlRequestKeysDel); keys < totals {
		t.Errorf("the idempotency keys were deleted at %d, want it after the term totals wait at %d", keys, totals)
	}
	if !strings.Contains(logged.String(), "term statistics") {
		t.Errorf("the log lacks the term totals wait:\n%s", logged.String())
	}
}

// A build older than migration 0139 has no search_term_totals, so seed-finish reads the table
// check and no count of it.
func TestSeedFinishSkipsTheTermTotalsWaitOnABuildWithoutTheirTable(t *testing.T) {
	t.Parallel()
	var logged logtest.Buffer
	f, _ := fakeFinisher(15*time.Minute, &logged)
	db := &fakeSeedDB{counts: map[string][]int64{sqlUnpublishedEvents: {0}}}
	if err := f.finish(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if count(db.ran, sqlSearchTermTotalsTable) != 1 || count(db.ran, sqlSearchTermTotalsOwed) != 0 {
		t.Fatalf("statements run %q: want the table check and no count", db.ran)
	}
	if !strings.Contains(logged.String(), "no search_term_totals table") {
		t.Errorf("the log lacks the skip line:\n%s", logged.String())
	}
}

// Once it has waited -timeout and projects still lack their totals, seed-finish fails with how
// many, and nothing after the wait runs.
func TestSeedFinishRefusesProjectsWithoutTermTotalsAfterTheBound(t *testing.T) {
	t.Parallel()
	var logged logtest.Buffer
	f, clock := fakeFinisher(10*time.Second, &logged)
	start := *clock
	db := &fakeSeedDB{keyed: true, termTotals: true, counts: map[string][]int64{sqlUnpublishedEvents: {0}, sqlSearchTermTotalsOwed: {2}}}
	err := f.finish(context.Background(), db)
	const want = "the term statistics totals (search_term_totals) still miss 2 of the projects after 10 s"
	if err == nil || err.Error() != want {
		t.Fatalf("error %v, want %q", err, want)
	}
	if waited := clock.Sub(start); waited != 10*time.Second {
		t.Errorf("failed after %s of waiting, want 10 s", waited)
	}
	if n := count(db.ran, sqlSearchTermTotalsOwed); n != 6 {
		t.Errorf("read the count %d times, want 6", n)
	}
	if count(db.ran, sqlRequestKeysDel)+count(db.ran, sqlVacuumAnalyze)+count(db.ran, commitTriggerSQL) != 0 {
		t.Errorf("a step after the wait ran: %q", db.ran)
	}
}

// On Postgres, projects with no totals row owe the wait until the server's refresh pass
// (api.RefreshEverySearchTermStats, which api.RunSearchTermStatsRefresh runs at boot) has run;
// then every project holds its row and the wait returns.
func TestSeedFinishWaitsUntilTheServersTermRefreshCoversEveryProject(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee)
		values ('TRMA', 'Terms A', 'alice'), ('TRMB', 'Terms B', 'alice')`); err != nil {
		t.Fatal(err)
	}
	var owed int64
	if err := database.Pool.QueryRow(ctx, sqlSearchTermTotalsOwed).Scan(&owed); err != nil || owed < 2 {
		t.Fatalf("%d projects owe their totals (%v), want at least the two this test wrote", owed, err)
	}
	var logged logtest.Buffer
	f, clock := fakeFinisher(10*time.Second, &logged)
	start, waits := *clock, 0
	f.sleep = func(ctx context.Context, d time.Duration) bool {
		waits++
		*clock = clock.Add(d)
		if waits == 2 {
			search.RefreshEverySearchTermStats(ctx, database.Pool, &search.SearchTermStatsSkip{})
		}
		return true
	}
	if err := f.waitSearchTermTotals(ctx, database.Pool); err != nil {
		t.Fatal(err)
	}
	if waited := clock.Sub(start); waited != 2*seedFinishPoll {
		t.Fatalf("returned after %s, want the two polls before the refresh ran", waited)
	}
}

// On Postgres, a project the refresh pass has not reached owes its row, and the wait refuses at its
// bound with the count of such projects.
func TestSeedFinishRefusesAProjectTheTermRefreshHasNotReached(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee)
		values ('TRMA', 'Terms A', 'alice'), ('TRMB', 'Terms B', 'alice')`); err != nil {
		t.Fatal(err)
	}
	search.RefreshEverySearchTermStats(ctx, database.Pool, &search.SearchTermStatsSkip{})
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('TRMC', 'Terms C', 'alice')`); err != nil {
		t.Fatal(err)
	}
	var logged logtest.Buffer
	f, _ := fakeFinisher(10*time.Second, &logged)
	err := f.waitSearchTermTotals(ctx, database.Pool)
	const want = "the term statistics totals (search_term_totals) still miss 1 of the projects after 10 s"
	if err == nil || err.Error() != want {
		t.Fatalf("error %v, want %q", err, want)
	}
}

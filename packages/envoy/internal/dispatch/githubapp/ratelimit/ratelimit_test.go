package ratelimit

import (
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

const scope = "redelivery"

func quiet(t *testing.T, store *Store, age time.Duration) {
	t.Helper()
	tag, err := store.pool.Exec(t.Context(), `
		update github_rate_limits
		set struck_at = now() - make_interval(secs => $2), updated_at = now() - make_interval(secs => $2)
		where scope = $1
	`, scope, age.Seconds())
	if err != nil {
		t.Fatalf("age the row of %s: %v", scope, err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("aged %d rows of %s, want 1", tag.RowsAffected(), scope)
	}
}

func strikeNow(t *testing.T, store *Store) Limit {
	t.Helper()
	limit, err := store.Strike(t.Context(), scope, 0)
	if err != nil {
		t.Fatalf("strike %s: %v", scope, err)
	}
	return limit
}

func TestStrikesDoubleTheWaitWhileTheyKeepComing(t *testing.T) {
	store := New(storetest.Open(t).Pool)
	waits := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute}
	for i, want := range waits {
		limit := strikeNow(t, store)
		if limit.Strikes != i+1 {
			t.Fatalf("strike %d recorded %d strikes, want %d", i+1, limit.Strikes, i+1)
		}
		if limit.Wait < want-5*time.Second || limit.Wait > want+5*time.Second {
			t.Fatalf("strike %d waits %s, want about %s", i+1, limit.Wait, want)
		}
	}
}

func TestTheLedgerDoesNotWrapTheLargestWait(t *testing.T) {
	store := New(storetest.Open(t).Pool)
	const largest = time.Duration(1<<63 - 1)
	limit, err := store.Strike(t.Context(), scope, largest)
	if err != nil {
		t.Fatal(err)
	}
	if got := limit.Wait; got < largest-time.Microsecond {
		t.Errorf("the recorded wait is %s, want %s within the database's precision", got, largest)
	}
}

func TestAStrikeAfterAnHourOfQuietStartsTheCountAgain(t *testing.T) {
	store := New(storetest.Open(t).Pool)
	for range 7 {
		strikeNow(t, store)
	}
	at64 := strikeNow(t, store)
	if at64.Strikes != 8 || at64.Wait < 63*time.Minute {
		t.Fatalf("eight strikes recorded %d strikes waiting %s, want 8 at the 64-minute ceiling", at64.Strikes, at64.Wait)
	}

	quiet(t, store, StrikeReset+time.Minute)
	if _, err := store.pool.Exec(t.Context(), `update github_rate_limits set until = now() - interval '1 minute' where scope = $1`, scope); err != nil {
		t.Fatalf("let the last limit pass: %v", err)
	}

	again := strikeNow(t, store)
	if again.Strikes != 1 {
		t.Fatalf("the strike after %s of quiet recorded %d strikes, want 1", StrikeReset+time.Minute, again.Strikes)
	}
	if again.Wait < 55*time.Second || again.Wait > 65*time.Second {
		t.Fatalf("the strike after %s of quiet waits %s, want about a minute", StrikeReset+time.Minute, again.Wait)
	}
}

func TestAStrikeInsideTheHourKeepsTheCountGoing(t *testing.T) {
	store := New(storetest.Open(t).Pool)
	strikeNow(t, store)
	strikeNow(t, store)
	quiet(t, store, StrikeReset-time.Minute)

	third := strikeNow(t, store)
	if third.Strikes != 3 {
		t.Fatalf("the strike %s after the last recorded %d strikes, want 3", StrikeReset-time.Minute, third.Strikes)
	}
	if third.Wait < 3*time.Minute+55*time.Second || third.Wait > 4*time.Minute+5*time.Second {
		t.Fatalf("the third strike waits %s, want about four minutes", third.Wait)
	}
}

func TestARecordedLimitDoesNotKeepTheStrikeCountGoing(t *testing.T) {
	store := New(storetest.Open(t).Pool)
	strikeNow(t, store)
	quiet(t, store, StrikeReset+time.Minute)
	if err := store.Record(t.Context(), scope, time.Minute); err != nil {
		t.Fatalf("record a limit of %s: %v", scope, err)
	}

	again := strikeNow(t, store)
	if again.Strikes != 1 {
		t.Fatalf("the strike after %s of strike quiet recorded %d strikes, want 1: the limit recorded in between is no strike",
			StrikeReset+time.Minute, again.Strikes)
	}
	if again.Wait < 55*time.Second || again.Wait > 65*time.Second {
		t.Fatalf("that strike waits %s, want about the minute a run's first strike takes", again.Wait)
	}
}

func TestTheResetNeverShortensALimitStillInForce(t *testing.T) {
	store := New(storetest.Open(t).Pool)
	if _, err := store.Strike(t.Context(), scope, 2*time.Hour); err != nil {
		t.Fatalf("strike %s: %v", scope, err)
	}
	quiet(t, store, StrikeReset+time.Minute)

	again := strikeNow(t, store)
	if again.Strikes != 1 {
		t.Fatalf("the strike after the quiet hour recorded %d strikes, want 1", again.Strikes)
	}
	if again.Wait < 50*time.Minute {
		t.Fatalf("the strike shortened a limit still in force to %s, want the hour or so it had left", again.Wait)
	}
}

func TestPreviewStrikeReadsTheResetAndWritesNothing(t *testing.T) {
	store := New(storetest.Open(t).Pool)
	strikeNow(t, store)
	strikeNow(t, store)
	quiet(t, store, StrikeReset+time.Minute)

	preview, err := store.PreviewStrike(t.Context(), scope, 0)
	if err != nil {
		t.Fatalf("preview a strike of %s: %v", scope, err)
	}
	if preview.Strikes != 1 {
		t.Fatalf("the preview says %d strikes, want the 1 the reset gives", preview.Strikes)
	}
	stored, found, err := store.Get(t.Context(), scope)
	if err != nil || !found {
		t.Fatalf("read %s back: found=%v err=%v", scope, found, err)
	}
	if stored.Strikes != 2 {
		t.Fatalf("the preview wrote the row: it holds %d strikes, want the 2 it held before", stored.Strikes)
	}
}

func TestSharedWaitLeavesOutOnlyTheRESTPrimaryPartOfAHold(t *testing.T) {
	const installation = "installation:7"
	type write = func(*testing.T, *Store, *store.Store)
	primary := func(t *testing.T, limits *Store, _ *store.Store) {
		if err := limits.RecordRESTPrimary(t.Context(), installation, time.Hour); err != nil {
			t.Fatalf("record a REST primary limit of %s: %v", installation, err)
		}
	}
	recorded := func(t *testing.T, limits *Store, _ *store.Store) {
		if err := limits.Record(t.Context(), installation, 10*time.Minute); err != nil {
			t.Fatalf("record a limit of %s: %v", installation, err)
		}
	}
	struck := func(t *testing.T, limits *Store, _ *store.Store) {
		if _, err := limits.Strike(t.Context(), installation, 10*time.Minute); err != nil {
			t.Fatalf("strike %s: %v", installation, err)
		}
	}
	earlier := func(t *testing.T, _ *Store, database *store.Store) {
		ratelimittest.RecordAsTheEarlierRelease(t, database.Pool, installation, 10*time.Minute)
	}
	earlierStruck := func(t *testing.T, _ *Store, database *store.Store) {
		ratelimittest.StrikeAsTheEarlierRelease(t, database.Pool, installation, 10*time.Minute)
	}
	recordedLonger := func(t *testing.T, limits *Store, _ *store.Store) {
		if err := limits.Record(t.Context(), installation, 2*time.Hour); err != nil {
			t.Fatalf("record a limit of %s: %v", installation, err)
		}
	}
	struckLonger := func(t *testing.T, limits *Store, _ *store.Store) {
		if _, err := limits.Strike(t.Context(), installation, 2*time.Hour); err != nil {
			t.Fatalf("strike %s: %v", installation, err)
		}
	}
	passed := func(t *testing.T, _ *Store, database *store.Store) {
		ratelimittest.PassLimits(t, database)
	}
	held := func(t *testing.T, _ *Store, database *store.Store) {
		ratelimittest.HoldLimits(t, database, 3*time.Hour)
	}
	for _, row := range []struct {
		name                   string
		writes                 []write
		wait, shared           time.Duration
		exactWait, exactShared bool
	}{
		{name: "a REST primary limit", writes: []write{primary}, wait: time.Hour, exactWait: true},
		{name: "two REST primary limits", writes: []write{primary, primary}, wait: time.Hour, exactWait: true},
		{name: "a REST primary limit, then a recorded limit", writes: []write{primary, recorded}, wait: time.Hour, shared: 10 * time.Minute, exactShared: true},
		{name: "a REST primary limit, then a strike", writes: []write{primary, struck}, wait: time.Hour, shared: 10 * time.Minute, exactShared: true},
		{name: "a recorded limit, then a REST primary limit", writes: []write{recorded, primary}, wait: time.Hour, shared: 10 * time.Minute, exactWait: true},
		{name: "a strike, then a REST primary limit", writes: []write{struck, primary}, wait: time.Hour, shared: 10 * time.Minute, exactWait: true},
		{name: "a recorded limit", writes: []write{recorded}, wait: 10 * time.Minute, shared: 10 * time.Minute, exactWait: true, exactShared: true},
		{name: "a limit the earlier release recorded", writes: []write{earlier}, wait: 10 * time.Minute, shared: 10 * time.Minute, exactWait: true, exactShared: true},
		{name: "a limit the earlier release recorded, then a REST primary limit", writes: []write{earlier, primary}, wait: time.Hour, shared: 10 * time.Minute, exactWait: true},
		{name: "a REST primary limit, then a limit the earlier release recorded", writes: []write{primary, earlier}, wait: time.Hour, shared: time.Hour},
		{name: "a limit the earlier release recorded, then a strike", writes: []write{earlier, struck}, wait: 10 * time.Minute, shared: 10 * time.Minute, exactWait: true, exactShared: true},
		{name: "a limit the earlier release recorded, then a recorded limit", writes: []write{earlier, recorded}, wait: 10 * time.Minute, shared: 10 * time.Minute, exactWait: true, exactShared: true},
		{name: "a limit the earlier release recorded that passed, then a REST primary limit", writes: []write{earlier, passed, primary}, wait: time.Hour, exactWait: true},
		{name: "a strike of the earlier release", writes: []write{earlierStruck}, wait: 10 * time.Minute, shared: 10 * time.Minute, exactWait: true, exactShared: true},
		{name: "a REST primary limit, then a strike of the earlier release", writes: []write{primary, earlierStruck}, wait: time.Hour, shared: time.Hour},
		{name: "a strike of the earlier release, then a REST primary limit", writes: []write{earlierStruck, primary}, wait: time.Hour, shared: 10 * time.Minute, exactWait: true},
		{name: "a strike of the earlier release that passed, then a REST primary limit", writes: []write{earlierStruck, passed, primary}, wait: time.Hour, exactWait: true},
		{name: "a REST primary limit, then a longer recorded limit", writes: []write{primary, recordedLonger}, wait: 2 * time.Hour, shared: 2 * time.Hour, exactWait: true, exactShared: true},
		{name: "a REST primary limit, then a longer strike", writes: []write{primary, struckLonger}, wait: 2 * time.Hour, shared: 2 * time.Hour, exactWait: true, exactShared: true},
		{name: "a longer recorded limit, then a REST primary limit", writes: []write{recordedLonger, primary}, wait: 2 * time.Hour, shared: 2 * time.Hour},
		{name: "a recorded limit that passed, then a REST primary limit", writes: []write{recorded, passed, primary}, wait: time.Hour, exactWait: true},
		{name: "a REST primary limit and a recorded limit, held on by the test helper", writes: []write{primary, recorded, held}, wait: 3 * time.Hour, shared: 3 * time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			limits := New(database.Pool)
			for _, write := range row.writes {
				write(t, limits, database)
			}
			if recorded := ratelimittest.RecordedWait(t, database, installation); row.exactWait && recorded != row.wait {
				t.Errorf("the end of %s was recorded with a wait of %s; want exactly %s", installation, recorded, row.wait)
			}
			if recorded := ratelimittest.RecordedSharedWait(t, database, installation); row.exactShared && recorded != row.shared {
				t.Errorf("the shared end of %s was recorded with a wait of %s; want exactly %s", installation, recorded, row.shared)
			}
			wait, _, err := limits.Wait(t.Context(), installation)
			if err != nil || !within(wait, row.wait) {
				t.Errorf("Wait(%s) = %s, %v; want %s", installation, wait, err, row.wait)
			}
			if earlier := ratelimittest.WaitAsTheEarlierRelease(t, database, installation); !within(earlier, row.wait) {
				t.Errorf("the earlier release reads a wait of %s on %s; want %s", earlier, installation, row.wait)
			}
			shared, _, err := limits.SharedWait(t.Context(), installation)
			if err != nil || !within(shared, row.shared) {
				t.Errorf("SharedWait(%s) = %s, %v; want %s", installation, shared, err, row.shared)
			}
			limit, found, err := limits.SharedInForce(t.Context(), installation)
			if err != nil || found != (row.shared > 0) || found && !within(limit.Wait, row.shared) {
				t.Errorf("SharedInForce(%s) = %+v, %v, %v; want a limit of %s", installation, limit, found, err, row.shared)
			}
		})
	}
}

func TestClearLeavesAWriteMadeAfterItsReadInTheSameMicrosecond(t *testing.T) {
	for _, row := range []struct {
		name  string
		after func(t *testing.T, tx pgx.Tx)
	}{{
		name: "a strike of this release",
		after: func(t *testing.T, tx pgx.Tx) {
			if _, err := tx.Exec(t.Context(), strike, scope, 0, StrikeReset.Seconds()); err != nil {
				t.Fatalf("strike %s again: %v", scope, err)
			}
		},
	}, {
		name: "a strike of the earlier release",
		after: func(t *testing.T, tx pgx.Tx) {
			ratelimittest.StrikeAsTheEarlierRelease(t, tx, scope, 0)
		},
	}, {
		name: "a strike after the row was deleted",
		after: func(t *testing.T, tx pgx.Tx) {
			if _, err := tx.Exec(t.Context(), `delete from github_rate_limits where scope = $1`, scope); err != nil {
				t.Fatalf("delete %s: %v", scope, err)
			}
			if _, err := tx.Exec(t.Context(), strike, scope, 0, StrikeReset.Seconds()); err != nil {
				t.Fatalf("strike %s again: %v", scope, err)
			}
		},
	}} {
		t.Run(row.name, func(t *testing.T) {
			store := New(storetest.Open(t).Pool)
			tx, err := store.pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(t.Context())
			read, err := scan(tx.QueryRow(t.Context(), strike, scope, 0, StrikeReset.Seconds()))
			if err != nil {
				t.Fatalf("strike %s: %v", scope, err)
			}
			row.after(t, tx)
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatalf("commit: %v", err)
			}
			newer, found, err := store.Get(t.Context(), scope)
			if err != nil || !found || !newer.updatedAt.Equal(read.updatedAt) {
				t.Fatalf("the later write of %s reads %+v (found %t, %v); want it written in the read's microsecond, %s", scope, newer, found, err, read.updatedAt)
			}

			if err := store.Clear(t.Context(), read); err != nil {
				t.Fatalf("clear %s: %v", scope, err)
			}
			if _, found, err := store.Get(t.Context(), scope); err != nil || !found {
				t.Fatalf("after Clear of the row as first read, %s is found %t, %v; want the later write, which Clear never read", scope, found, err)
			}
			if err := store.Clear(t.Context(), newer); err != nil {
				t.Fatalf("clear %s: %v", scope, err)
			}
			if _, found, err := store.Get(t.Context(), scope); err != nil || found {
				t.Fatalf("after Clear of the row as last read, %s is found %t, %v; want it deleted", scope, found, err)
			}
		})
	}
}

func within(got, want time.Duration) bool {
	if want == 0 {
		return got == 0
	}
	return got <= want && got > want-time.Minute
}

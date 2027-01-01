package ratelimit

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

// scope is the one scope these tests strike: the webhook redelivery sweep's own, which its
// doubling backoff strikes.
const scope = "redelivery"

// quiet moves a scope's last strike back by age, which is how these tests reach an hour ago
// without waiting an hour. It writes struck_at and updated_at, exactly as a strike of that age
// and nothing since would have left them, and leaves until where it is.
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

// strikeNow is one strike with no wait of GitHub's own, so the wait the row carries is the
// doubling alone.
func strikeNow(t *testing.T, store *Store) Limit {
	t.Helper()
	limit, err := store.Strike(t.Context(), scope, 0, githubrate.CauseOwnBackoff)
	if err != nil {
		t.Fatalf("strike %s: %v", scope, err)
	}
	return limit
}

// The backoff doubles while the strikes keep coming: a minute, two, four. This is the behaviour
// the reset below must leave alone, and it is written out here because nothing else held it.
func TestStrikesDoubleTheWaitWhileTheyKeepComing(t *testing.T) {
	store := New(storetest.Open(t).Pool)
	// The wait each strike leaves: a minute, doubled by every strike before it.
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
	limit, err := store.Strike(t.Context(), scope, largest, githubrate.CauseOwnBackoff)
	if err != nil {
		t.Fatal(err)
	}
	if got := limit.Wait; got < largest-time.Microsecond {
		t.Errorf("the recorded wait is %s, want %s within the database's precision", got, largest)
	}
}

// A limit is recorded for the request whose GitHub call met it, so the Legion fence's step can
// refuse it, and it is none of that request's own work, so it leaves the request's key uncommitted.
// No route that the fence covers sends a GraphQL query, so no request of a Legion daemon strikes.
func TestEachRecordOfALimitTakesTheFencesStepAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	limits := New(database.Pool)
	refusal := errors.New("the fence refuses this transaction")
	for name, record := range map[string]func(ctx context.Context, scope string) (Limit, error){
		"record": func(ctx context.Context, scope string) (Limit, error) {
			return limits.Record(ctx, scope, time.Minute, githubrate.CauseSecondaryLimit)
		},
		"REST primary": func(ctx context.Context, scope string) (Limit, error) {
			return limits.RecordRESTPrimary(ctx, scope, time.Minute, githubrate.CausePrimaryLimit)
		},
		"strike": func(ctx context.Context, scope string) (Limit, error) {
			return limits.Strike(ctx, scope, time.Minute, githubrate.CauseSecondaryLimit)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var answer error
			fenced, marked := 0, 0
			ctx := store.WithFenceStep(t.Context(), func(context.Context, pgx.Tx) error { fenced++; return answer })
			ctx = store.WithBeforeRequestWriteCommit(ctx, func(context.Context, pgx.Tx) error { marked++; return nil })
			for _, answer = range []error{refusal, nil} {
				_, err := record(ctx, name)
				if !errors.Is(err, answer) {
					t.Errorf("where the fence answers %v the write answers %v", answer, err)
				}
				if _, found, err := limits.Get(t.Context(), name); err != nil || found != (answer == nil) {
					t.Errorf("where the fence answers %v a row is stored: %t (%v)", answer, found, err)
				}
			}
			if fenced != 2 || marked != 0 {
				t.Errorf("two writes ran the fence's step %d times and the request's own %d times, want 2 and 0", fenced, marked)
			}
		})
	}
}

// A strike after an hour of quiet starts the run again: one strike, one minute. Without the
// reset the count only ever rose -- Clear is reached only by a sweep that found GitHub willing
// again within the pass that was already backing off -- so a scope struck seven times over a
// month met its next limit, unrelated to any of them, with a 64-minute wait: an hour of webhook
// redeliveries not made because of a limit weeks old.
func TestAStrikeAfterAnHourOfQuietStartsTheCountAgain(t *testing.T) {
	store := New(storetest.Open(t).Pool)
	for range 7 {
		strikeNow(t, store)
	}
	at64 := strikeNow(t, store)
	if at64.Strikes != 8 || at64.Wait < 63*time.Minute || at64.Wait > 64*time.Minute {
		t.Fatalf("eight strikes recorded %d strikes waiting %s, want 8 at the 64-minute ceiling", at64.Strikes, at64.Wait)
	}

	// An hour and a minute with no strike, and the limit this run left ended a minute ago.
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

// A strike just inside the hour keeps the run going: the reset is a quiet hour, not a timer that
// forgives a scope being struck every few minutes.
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

// The reset is an hour with no strike, not an hour with no write of any kind: a limit Record
// wrote on the scope meanwhile does not keep the run of strikes going. One scope takes both
// writes -- an installation's, where a secondary limit its queries meet is struck because
// GitHub shares that limit with its REST calls, and where every ordinary REST limit of that
// installation is recorded -- so a busy installation's REST limits would have held its run open
// for ever, and a secondary limit days later would have waited the full 64 minutes for limits
// unrelated to it.
func TestARecordedLimitDoesNotKeepTheStrikeCountGoing(t *testing.T) {
	store := New(storetest.Open(t).Pool)
	strikeNow(t, store)
	quiet(t, store, StrikeReset+time.Minute)
	// An ordinary REST limit of that scope, recorded an hour after the strike and a moment
	// before the next one.
	if _, err := store.Record(t.Context(), scope, time.Minute, githubrate.CausePrimaryLimit); err != nil {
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

// A limit still in force outlives the reset: a strike after a quiet hour never shortens a limit
// GitHub has already given, because the wait the row carries is the later of the two.
func TestTheResetNeverShortensALimitStillInForce(t *testing.T) {
	store := New(storetest.Open(t).Pool)
	// A limit of two hours, which is longer than the quiet hour that follows it.
	if _, err := store.Strike(t.Context(), scope, 2*time.Hour, githubrate.CauseOwnBackoff); err != nil {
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

// PreviewStrike answers what Strike would write and writes nothing, the reset included: the
// sweep reads it to log the wait it would take without taking it.
func TestPreviewStrikeReadsTheResetAndWritesNothing(t *testing.T) {
	store := New(storetest.Open(t).Pool)
	strikeNow(t, store)
	strikeNow(t, store)
	quiet(t, store, StrikeReset+time.Minute)

	preview, err := store.PreviewStrike(t.Context(), scope, 0, githubrate.CauseOwnBackoff)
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

// rowHeldBy reads the cause and the process the row of scope names.
func rowHeldBy(t *testing.T, store *Store) (cause, setBy string) {
	t.Helper()
	var c, s *string
	if err := store.pool.QueryRow(t.Context(), `select cause, set_by from github_rate_limits where scope = $1`, scope).Scan(&c, &s); err != nil {
		t.Fatalf("read the cause and the process of %s: %v", scope, err)
	}
	if c == nil || s == nil {
		return "<null>", "<null>"
	}
	return *c, *s
}

// The row names the hold in force and the process that set it: a write whose end is the one the
// row holds after it, Record's or Strike's, writes its cause and its process, and a write that
// leaves an end already recorded later leaves both as they were. A row an older build wrote, which
// names neither, takes the first write's however short its end.
func TestTheRowNamesTheCauseAndTheProcessOfTheHoldInForce(t *testing.T) {
	database := storetest.Open(t)
	a := New(database.Pool)
	a.SetBy = "dispatch-a/1"
	b := New(database.Pool)
	b.SetBy = "dispatch-b/1"
	if _, err := a.Record(t.Context(), scope, time.Hour, githubrate.CausePrimaryLimit); err != nil {
		t.Fatalf("A's record: %v", err)
	}
	if _, err := b.Strike(t.Context(), scope, 0, githubrate.CauseSecondaryLimit); err != nil {
		t.Fatalf("B's strike: %v", err)
	}
	if cause, setBy := rowHeldBy(t, a); cause != string(githubrate.CausePrimaryLimit) || setBy != "dispatch-a/1" {
		t.Fatalf("after a strike that leaves A's later end the row names %s set by %s, want A's primary_limit", cause, setBy)
	}
	if _, err := b.Strike(t.Context(), scope, 2*time.Hour, githubrate.CauseSecondaryLimit); err != nil {
		t.Fatalf("B's longer strike: %v", err)
	}
	if cause, setBy := rowHeldBy(t, a); cause != string(githubrate.CauseSecondaryLimit) || setBy != "dispatch-b/1" {
		t.Fatalf("after a strike that sets the row's end the row names %s set by %s, want B's secondary_limit", cause, setBy)
	}
	if _, err := a.Record(t.Context(), scope, time.Minute, githubrate.CausePrimaryLimit); err != nil {
		t.Fatalf("A's shorter record: %v", err)
	}
	if cause, setBy := rowHeldBy(t, a); cause != string(githubrate.CauseSecondaryLimit) || setBy != "dispatch-b/1" {
		t.Fatalf("after a record that leaves B's later end the row names %s set by %s, want B's secondary_limit", cause, setBy)
	}

	if _, err := database.Pool.Exec(t.Context(), `update github_rate_limits set cause = null, set_by = null where scope = $1`, scope); err != nil {
		t.Fatalf("make the row an older build's: %v", err)
	}
	if _, err := a.Record(t.Context(), scope, time.Minute, githubrate.CausePrimaryLimit); err != nil {
		t.Fatalf("A's record on an older build's row: %v", err)
	}
	if cause, setBy := rowHeldBy(t, a); cause != string(githubrate.CausePrimaryLimit) || setBy != "dispatch-a/1" {
		t.Fatalf("an older build's row after A's shorter record names %s set by %s, want A's primary_limit", cause, setBy)
	}
}

// A hold keeps its start while it lasts, so one continuous hold has one id (githubrate.HoldID)
// whichever process extends it: A's record sets the row's start, and B's later end of the same
// cause, and A's shorter one, keep it, each write answering the same start. A write of another
// cause that sets the end starts a new hold, as does a write on a row whose hold has ended; a row
// an older build wrote, with no start, takes the start of the first write of this build.
func TestALiveHoldKeepsItsStartWhileItsCauseExtendsIt(t *testing.T) {
	database := storetest.Open(t)
	a := New(database.Pool)
	a.SetBy = "dispatch-a/1"
	b := New(database.Pool)
	b.SetBy = "dispatch-b/1"
	record := func(store *Store, wait time.Duration) Limit {
		t.Helper()
		if _, err := store.Record(t.Context(), scope, wait, githubrate.CausePrimaryLimit); err != nil {
			t.Fatalf("record %s: %v", wait, err)
		}
		limit, found, err := store.Get(t.Context(), scope)
		if err != nil || !found {
			t.Fatalf("read %s after the record: found %t, %v", scope, found, err)
		}
		return limit
	}
	first := record(a, time.Hour)
	if first.StartedAt.IsZero() {
		t.Fatal("A's record left the row no start")
	}
	for _, write := range []struct {
		name  string
		store *Store
		wait  time.Duration
	}{{"B's later end of the same cause", b, 2 * time.Hour}, {"A's shorter end of the same cause", a, time.Minute}} {
		if got := record(write.store, write.wait); !got.StartedAt.Equal(first.StartedAt) {
			t.Fatalf("after %s the row starts at %s, want the hold's first start %s", write.name, got.StartedAt, first.StartedAt)
		}
	}

	struck, err := b.Strike(t.Context(), scope, 3*time.Hour, githubrate.CauseSecondaryLimit)
	if err != nil {
		t.Fatalf("B's strike of another cause: %v", err)
	}
	if !struck.StartedAt.After(first.StartedAt) {
		t.Fatalf("a write of another cause that sets the end starts at %s, want a new start after %s", struck.StartedAt, first.StartedAt)
	}
	if _, err := database.Pool.Exec(t.Context(), `update github_rate_limits set until = now() - interval '1 second' where scope = $1`, scope); err != nil {
		t.Fatalf("end the hold: %v", err)
	}
	if _, err := b.Strike(t.Context(), scope, time.Hour, githubrate.CauseSecondaryLimit); err != nil {
		t.Fatalf("B's strike after the hold ended: %v", err)
	}
	again, found, err := b.Get(t.Context(), scope)
	if err != nil || !found || !again.StartedAt.After(struck.StartedAt) {
		t.Fatalf("a write of the same cause after the hold ended starts at %s (found %t, %v), want a new start after %s", again.StartedAt, found, err, struck.StartedAt)
	}

	if _, err := database.Pool.Exec(t.Context(), `update github_rate_limits set cause = null, set_by = null, started_at = null where scope = $1`, scope); err != nil {
		t.Fatalf("make the row an older build's: %v", err)
	}
	if older := record(a, time.Minute); !older.StartedAt.After(again.StartedAt) {
		t.Fatalf("an older build's row after A's record starts at %s, want the record's own start after %s", older.StartedAt, again.StartedAt)
	}
}

// The hold a write left is named by its row's scope and start and runs to the row's end, with the
// row's cause and what its writer says it stops (HoldOf), and a strike's detail names its run of
// strikes. A previewed strike writes no row, so its writer has no hold of it to report.
func TestTheHoldAWriteLeftIsNamedByItsRowsScopeAndStart(t *testing.T) {
	store := New(storetest.Open(t).Pool)
	backoff := Held{Key: githubrate.AppKey("4242"), Kind: githubrate.ScopeApp, ID: "4242", Stops: githubrate.StopsCaller, StopsName: "webhook_redelivery"}
	if _, err := store.PreviewStrike(t.Context(), scope, 0, githubrate.CauseOwnBackoff); err != nil {
		t.Fatalf("preview a strike of %s: %v", scope, err)
	}
	if _, found, err := store.Get(t.Context(), scope); err != nil || found {
		t.Fatalf("a previewed strike of %s left a row (%t, %v), want none", scope, found, err)
	}
	struck := strikeNow(t, store)
	hold := HoldOf(struck, backoff, struck.Strikes)
	if hold.HoldID != githubrate.HoldID(scope, struck.StartedAt) || !hold.StartedAt.Equal(struck.StartedAt) || !hold.Until.Equal(struck.Until) ||
		hold.Cause != githubrate.CauseOwnBackoff || hold.ScopeKind != githubrate.ScopeApp || hold.ScopeID != "4242" ||
		hold.Stops != githubrate.StopsCaller || hold.StopsName != "webhook_redelivery" || hold.Detail != detail(githubrate.CauseOwnBackoff, struck.Strikes) {
		t.Fatalf("the hold of the strike of %s is %+v; want id %s from %s until %s, own_backoff on App 4242's webhook_redelivery calls",
			scope, hold, githubrate.HoldID(scope, struck.StartedAt), struck.StartedAt, struck.Until)
	}
}

// A GraphQL query waits for the part of a scope's hold that holds every transport (SharedWait),
// and a REST call for the whole of it (Wait). A REST primary limit, which GitHub counts apart from
// GraphQL points, is the only part a query does not wait for: a secondary limit holds a query for
// its own wait, however long a REST primary limit beside it lasts, and a limit the release before
// this one recorded or struck holds a query as long as the whole row does, since nothing says
// which it is. Once such a limit has passed, a REST primary limit after it holds no query.
func TestSharedWaitLeavesOutOnlyTheRESTPrimaryPartOfAHold(t *testing.T) {
	const installation = "installation:7"
	type write = func(*testing.T, *Store, *store.Store)
	primary := func(t *testing.T, limits *Store, _ *store.Store) {
		if _, err := limits.RecordRESTPrimary(t.Context(), installation, time.Hour, githubrate.CausePrimaryLimit); err != nil {
			t.Fatalf("record a REST primary limit of %s: %v", installation, err)
		}
	}
	recorded := func(t *testing.T, limits *Store, _ *store.Store) {
		if _, err := limits.Record(t.Context(), installation, 10*time.Minute, githubrate.CauseSecondaryLimit); err != nil {
			t.Fatalf("record a limit of %s: %v", installation, err)
		}
	}
	struck := func(t *testing.T, limits *Store, _ *store.Store) {
		if _, err := limits.Strike(t.Context(), installation, 10*time.Minute, githubrate.CauseSecondaryLimit); err != nil {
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
		if _, err := limits.Record(t.Context(), installation, 2*time.Hour, githubrate.CauseSecondaryLimit); err != nil {
			t.Fatalf("record a limit of %s: %v", installation, err)
		}
	}
	struckLonger := func(t *testing.T, limits *Store, _ *store.Store) {
		if _, err := limits.Strike(t.Context(), installation, 2*time.Hour, githubrate.CauseSecondaryLimit); err != nil {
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
		name   string
		writes []write
		// wait is what Wait and the earlier release's read answer, and shared what SharedWait
		// answers, each within a minute below.
		wait, shared time.Duration
		// exactWait and exactShared say the last write set that end, which RecordedWait or
		// RecordedSharedWait then reads exactly.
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

// Each of a row's two holds keeps its own cause and start: the hold a REST call's primary limit
// set, which holds the scope's REST calls alone (until), and the hold that holds every transport
// (shared_until). A's REST primary limit of an hour, then B's secondary strike of a minute and B's
// secondary record of three minutes: the strike and the record each answer the hold they set or
// extend, B's secondary limit from the strike's own start to its own end, and the row's REST hold
// stays A's primary limit, set by A, from A's start to A's end. A record that then holds past the
// REST hold makes the row one hold, which keeps the secondary limit's start: one continuous hold
// has one id (githubrate.HoldID).
func TestEachHoldOfARowKeepsItsOwnCauseAndStart(t *testing.T) {
	const installation = "installation:7"
	database := storetest.Open(t)
	a := New(database.Pool)
	a.SetBy = "dispatch-a/1"
	b := New(database.Pool)
	b.SetBy = "dispatch-b/1"
	rest, err := a.RecordRESTPrimary(t.Context(), installation, time.Hour, githubrate.CausePrimaryLimit)
	if err != nil {
		t.Fatalf("A's REST primary limit: %v", err)
	}
	struck, err := b.Strike(t.Context(), installation, time.Minute, githubrate.CauseSecondaryLimit)
	if err != nil {
		t.Fatalf("B's strike: %v", err)
	}
	if struck.Cause != githubrate.CauseSecondaryLimit || !struck.StartedAt.After(rest.StartedAt) || !within(struck.Wait, time.Minute) {
		t.Errorf("B's strike under A's REST primary limit answers %s from %s, waiting %s; want its own secondary_limit from a start after A's %s, waiting about a minute",
			struck.Cause, struck.StartedAt, struck.Wait, rest.StartedAt)
	}
	recorded, err := b.Record(t.Context(), installation, 3*time.Minute, githubrate.CauseSecondaryLimit)
	if err != nil {
		t.Fatalf("B's record: %v", err)
	}
	if recorded.Cause != githubrate.CauseSecondaryLimit || !recorded.StartedAt.Equal(struck.StartedAt) || !within(recorded.Wait, 3*time.Minute) {
		t.Errorf("B's record of the same secondary limit answers %s from %s, waiting %s; want secondary_limit from the strike's start %s, waiting about three minutes",
			recorded.Cause, recorded.StartedAt, recorded.Wait, struck.StartedAt)
	}
	held, found, err := a.Get(t.Context(), installation)
	if err != nil || !found {
		t.Fatalf("read %s: found %t, %v", installation, found, err)
	}
	if held.Cause != githubrate.CausePrimaryLimit || !held.StartedAt.Equal(rest.StartedAt) || !within(held.Wait, time.Hour) {
		t.Errorf("the REST hold of %s reads %s from %s, waiting %s; want A's primary_limit from %s, waiting about an hour",
			installation, held.Cause, held.StartedAt, held.Wait, rest.StartedAt)
	}
	var restBy string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(set_by, '<null>') from github_rate_limits where scope = $1`, installation).Scan(&restBy); err != nil {
		t.Fatalf("read the process of %s: %v", installation, err)
	}
	if restBy != "dispatch-a/1" {
		t.Errorf("the row of %s names %s as the process of its REST hold, want dispatch-a/1", installation, restBy)
	}
	longer, err := b.Record(t.Context(), installation, 2*time.Hour, githubrate.CauseSecondaryLimit)
	if err != nil {
		t.Fatalf("B's longer record: %v", err)
	}
	if longer.Cause != githubrate.CauseSecondaryLimit || !longer.StartedAt.Equal(struck.StartedAt) || !within(longer.Wait, 2*time.Hour) {
		t.Errorf("B's record past A's REST hold answers %s from %s, waiting %s; want the same secondary_limit from %s, waiting about two hours",
			longer.Cause, longer.StartedAt, longer.Wait, struck.StartedAt)
	}
	if one, _, err := a.Get(t.Context(), installation); err != nil || one.Cause != githubrate.CauseSecondaryLimit || !one.StartedAt.Equal(struck.StartedAt) {
		t.Errorf("after B's record past A's REST hold the row reads %+v, %v; want one secondary_limit hold from %s", one, err, struck.StartedAt)
	}
}

// A shared hold that a build before shared_started_at started inside a REST-only hold has no start
// of its own: that build moves shared_until and counts the write (shared_until_writes), as its
// strike of a secondary limit shorter than the REST hold does, and writes no start. The next write
// of this build that extends it starts a hold of its own at that write's time, rather than take
// the REST hold's start, which names A's primary limit; the write after it keeps that start.
func TestASharedHoldWithNoStartOfItsOwnStartsAtTheNextWrite(t *testing.T) {
	const installation = "installation:7"
	database := storetest.Open(t)
	a := New(database.Pool)
	a.SetBy = "dispatch-a/1"
	b := New(database.Pool)
	b.SetBy = "dispatch-b/1"
	rest, err := a.RecordRESTPrimary(t.Context(), installation, time.Hour, githubrate.CausePrimaryLimit)
	if err != nil {
		t.Fatalf("A's REST primary limit: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		update github_rate_limits
		set shared_until = now() + interval '1 minute', shared_until_writes = shared_until_writes + 1,
			strikes = 1, struck_at = now(), updated_at = now()
		where scope = $1
	`, installation); err != nil {
		t.Fatalf("strike %s as the build before shared_started_at: %v", installation, err)
	}
	recorded, err := b.Record(t.Context(), installation, 3*time.Minute, githubrate.CauseSecondaryLimit)
	if err != nil {
		t.Fatalf("B's record: %v", err)
	}
	if recorded.Cause != githubrate.CauseSecondaryLimit || !recorded.StartedAt.After(rest.StartedAt) || !within(recorded.Wait, 3*time.Minute) {
		t.Errorf("B's record of the shared hold with no start answers %s from %s, waiting %s; want secondary_limit from its own start after A's %s, waiting about three minutes",
			recorded.Cause, recorded.StartedAt, recorded.Wait, rest.StartedAt)
	}
	again, err := b.Record(t.Context(), installation, 4*time.Minute, githubrate.CauseSecondaryLimit)
	if err != nil {
		t.Fatalf("B's second record: %v", err)
	}
	if !again.StartedAt.Equal(recorded.StartedAt) {
		t.Errorf("B's second record of the same secondary limit starts at %s, want the start its first record gave it, %s", again.StartedAt, recorded.StartedAt)
	}
}

// Clear deletes a row only as it was read. Two writes in one transaction share its now(), and so
// one updated_at, which is how each row here makes the write after the read land in the read's
// microsecond: a strike of this release, a strike of the release before, which counts no writes,
// and a strike after the row was deleted, which starts the row again. Each stands. Clear of the
// row as last read deletes it.
func TestClearLeavesAWriteMadeAfterItsReadInTheSameMicrosecond(t *testing.T) {
	for _, row := range []struct {
		name  string
		after func(t *testing.T, tx pgx.Tx)
	}{{
		name: "a strike of this release",
		after: func(t *testing.T, tx pgx.Tx) {
			if _, err := tx.Exec(t.Context(), strike, scope, 0, StrikeReset.Seconds(), githubrate.CauseOwnBackoff, githubrate.ProcessName()); err != nil {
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
			if _, err := tx.Exec(t.Context(), strike, scope, 0, StrikeReset.Seconds(), githubrate.CauseOwnBackoff, githubrate.ProcessName()); err != nil {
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
			read, err := scan(tx.QueryRow(t.Context(), strike, scope, 0, StrikeReset.Seconds(), githubrate.CauseOwnBackoff, store.SetBy))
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

// within is whether got, a wait read after it was recorded with want, is want less at most the
// minute a slow machine can take between the two; a want of zero is no wait at all.
func within(got, want time.Duration) bool {
	if want == 0 {
		return got == 0
	}
	return got <= want && got > want-time.Minute
}

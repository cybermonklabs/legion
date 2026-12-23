package ratelimit

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

// scope is the one scope these tests strike. It is the webhook redelivery sweep's own name,
// since that is the only caller Strike has.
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
// doubling alone. It answers the row as the strike left it.
func strikeNow(t *testing.T, store *Store) limitstate.Limit {
	t.Helper()
	strike, err := store.Strike(t.Context(), scope, 0)
	if err != nil {
		t.Fatalf("strike %s: %v", scope, err)
	}
	limit, found, err := store.Get(t.Context(), scope)
	if err != nil || !found {
		t.Fatalf("read %s back: found=%v err=%v", scope, found, err)
	}
	if strike.Wait < limit.Wait-5*time.Second || strike.Wait > limit.Wait+5*time.Second {
		t.Fatalf("the strike of %s answered a wait of %s, and the row it wrote holds %s", scope, strike.Wait, limit.Wait)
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
	strike, err := store.Strike(t.Context(), scope, largest)
	if err != nil {
		t.Fatal(err)
	}
	if strike.Wait < largest-time.Microsecond {
		t.Errorf("the recorded wait is %s, want %s within the database's precision", strike.Wait, largest)
	}
}

func TestRecordReturnsTheRowThatEndsLater(t *testing.T) {
	db := storetest.Open(t)
	a := New(db.Pool)
	b := New(storetest.SecondProcess(t, db).Pool)
	ctx := t.Context()
	long, err := a.Record(ctx, scope, 2*time.Hour)
	if err != nil || long.Scope != scope || long.Wait != 2*time.Hour ||
		!long.Until.Equal(long.Recorded().Add(2*time.Hour)) {
		t.Fatalf("first Record = %+v, %v; want a two-hour row", long, err)
	}
	short, err := b.Record(ctx, scope, time.Minute)
	if err != nil || short.Scope != scope || !short.Until.Equal(long.Until) ||
		(short.Wait-short.Until.Sub(short.Recorded())).Abs() > time.Microsecond || short.Wait < 119*time.Minute {
		t.Fatalf("second Record = %+v, %v; want the first deadline with its remaining wait", short, err)
	}
	row, found, err := a.Get(ctx, scope)
	if err != nil || !found || !row.Until.Equal(long.Until) {
		t.Fatalf("Get = %+v, %t, %v; want the first deadline", row, found, err)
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
	if at64.Strikes != 8 || at64.Wait < 63*time.Minute {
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
	if _, err := store.Record(t.Context(), scope, time.Minute); err != nil {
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

// Dispatch carries the listener's webhook redelivery hold into the sweep's backoff here (Carry,
// cmd/dispatch's holdCarry). A carry never shortens a limit, takes the strikes of whichever strike
// is later, and writes nothing it does not change, so updated_at stays where it was and a Clear of
// the row as read before it still deletes it. Here a strike of ten minutes takes a carry of a
// shorter hold from a later strike: the row keeps its ten minutes and takes the later strike's
// count and time. The same carry again writes nothing. A hold already past writes no row.
func TestACarryShortensNoLimitAndWritesNothingItDoesNotChange(t *testing.T) {
	store := New(storetest.Open(t).Pool)
	if _, err := store.Strike(t.Context(), scope, 10*time.Minute); err != nil {
		t.Fatalf("strike %s: %v", scope, err)
	}
	struck, found, err := store.Get(t.Context(), scope)
	if err != nil || !found {
		t.Fatalf("read %s back: found=%v err=%v", scope, found, err)
	}
	later, shorter := struck.StruckAt.Add(time.Second), struck.Until.Add(-9*time.Minute)
	wrote, err := store.Carry(t.Context(), scope, shorter, 4, later)
	if err != nil || !wrote {
		t.Fatalf("the carry of a later strike wrote %v (%v), want the row written", wrote, err)
	}
	carried, _, err := store.Get(t.Context(), scope)
	if err != nil {
		t.Fatalf("read %s back: %v", scope, err)
	}
	if !carried.Until.Equal(struck.Until) || carried.Strikes != 4 || !carried.StruckAt.Equal(later) {
		t.Fatalf("the carry left until %s, %d strikes, struck at %s; want the strike's until %s, and the carried 4 strikes at %s",
			carried.Until, carried.Strikes, carried.StruckAt, struck.Until, later)
	}
	wrote, err = store.Carry(t.Context(), scope, shorter, 4, later)
	if err != nil || wrote {
		t.Fatalf("the same carry again wrote %v (%v), want nothing written", wrote, err)
	}
	if again, _, err := store.Get(t.Context(), scope); err != nil || !again.Recorded().Equal(carried.Recorded()) {
		t.Fatalf("the same carry again moved updated_at from %s to %s (%v)", carried.Recorded(), again.Recorded(), err)
	}

	const ended = "redelivery.ended"
	past := time.Now().Add(-time.Minute)
	if wrote, err := store.Carry(t.Context(), ended, past, 2, past.Add(-time.Minute)); err != nil || wrote {
		t.Fatalf("the carry of a hold that ended wrote %v (%v), want nothing written", wrote, err)
	}
	if limit, found, err := store.Get(t.Context(), ended); err != nil || found {
		t.Fatalf("the carry of a hold that ended left the row %+v (%v)", limit, err)
	}
}

// windowScope is githubapp.WindowScope's form, installation:<id>/<resource>/<reset epoch>, which
// this package cannot import (githubapp imports it).
func windowScope(installation int, reset time.Time) string {
	return "installation:" + strconv.Itoa(installation) + "/core/" + strconv.FormatInt(reset.Unix(), 10)
}

// heldScopes is the scope of each limit Held answers for scope, in its order.
func heldScopes(t *testing.T, store *Store, scope string) []string {
	t.Helper()
	limits, err := store.Held(t.Context(), scope)
	if err != nil {
		t.Fatalf("Held(%s): %v", scope, err)
	}
	scopes := []string{}
	for _, limit := range limits {
		if limit.Recorded().IsZero() || limit.Wait <= 0 {
			t.Fatalf("Held(%s) answered %+v, recorded at %s; want a limit in force with the time it was recorded", scope, limit, limit.Recorded())
		}
		scopes = append(scopes, limit.Scope)
	}
	return scopes
}

// A window row is a row of its own scope (I5): Held answers the limits in force on a scope and on
// its windows, the latest-ending first, and nothing of another scope that merely starts with the
// same letters (installation:77, the cancel App's app:<id>). A window row ends at its own end, and
// a Record of any scope deletes the window rows that ended a day ago, and no other row.
func TestAWindowHoldEndsAtItsResetAndIsPrunedADayLater(t *testing.T) {
	database := storetest.Open(t)
	store := New(database.Pool)
	ctx := t.Context()
	reset := time.Now().Add(30 * time.Minute)
	window, other := windowScope(7, reset), windowScope(77, reset)
	record := func(scope string, wait time.Duration) {
		t.Helper()
		if _, err := store.Record(ctx, scope, wait); err != nil {
			t.Fatalf("record %s: %v", scope, err)
		}
	}
	want := func(scope string, want ...string) {
		t.Helper()
		if got := heldScopes(t, store, scope); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("Held(%s) = %v, want %v", scope, got, want)
		}
	}
	until := func(scope, at string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `update github_rate_limits set until = now() - `+at+` where scope = $1`, scope); err != nil {
			t.Fatalf("move the end of %s: %v", scope, err)
		}
	}

	record(window, time.Minute)
	record(other, time.Minute)
	want("installation:7", window)
	want("installation:77", other)
	record("app:5341240", time.Minute)
	want("app")

	record("installation:7", 2*time.Minute)
	want("installation:7", "installation:7", window)

	until(window, "interval '1 minute'")
	want("installation:7", "installation:7")

	until(window, "interval '2 days'")
	until("app:5341240", "interval '2 days'")
	record("redelivery", time.Minute)
	if _, found, err := store.Get(ctx, window); err != nil || found {
		t.Fatalf("the window row that ended two days ago is still there after a Record: found=%v err=%v", found, err)
	}
	if _, found, err := store.Get(ctx, "app:5341240"); err != nil || !found {
		t.Fatalf("a row of a scope that is no window, ended two days ago, was deleted: found=%v err=%v", found, err)
	}
	if _, found, err := store.Get(ctx, other); err != nil || !found {
		t.Fatalf("a window row still in force was deleted: found=%v err=%v", found, err)
	}
}

// The deletion of window rows that ended a day ago is no part of recording a limit: a deletion
// that fails, as one waiting behind another process's identical deletion past its bound does,
// leaves the limit recorded and is only logged. A trigger refuses every deletion from the table,
// and one window row ended two days ago, so the cleanup has a row to delete and fails.
func TestAFailedCleanupOfEndedWindowRowsStillRecordsTheLimit(t *testing.T) {
	database := storetest.Open(t)
	store := New(database.Pool)
	ctx := t.Context()
	ended := windowScope(9, time.Now().Add(-48*time.Hour))
	if _, err := store.Record(ctx, ended, time.Minute); err != nil {
		t.Fatalf("record %s: %v", ended, err)
	}
	if _, err := database.Pool.Exec(ctx, `update github_rate_limits set until = now() - interval '2 days' where scope = $1`, ended); err != nil {
		t.Fatalf("end %s two days ago: %v", ended, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		create function refuse_rate_limit_delete() returns trigger language plpgsql as $$
		begin raise exception 'this test refuses every deletion of a GitHub rate limit'; end $$;
		create trigger refuse_rate_limit_delete before delete on github_rate_limits
		for each row execute function refuse_rate_limit_delete();
	`); err != nil {
		t.Fatalf("make deletions from github_rate_limits fail: %v", err)
	}

	if _, err := store.Record(ctx, "installation:9", time.Minute); err != nil {
		t.Fatalf("Record failed with its cleanup: %v; want the limit recorded and the cleanup's failure logged", err)
	}

	if limit, found, err := store.Get(ctx, "installation:9"); err != nil || !found || limit.Wait <= 0 {
		t.Fatalf("the limit whose cleanup failed reads as %+v, found=%v, err=%v; want it recorded and in force", limit, found, err)
	}
	if _, found, err := store.Get(ctx, ended); err != nil || !found {
		t.Fatalf("the ended window row reads found=%v, err=%v; want it kept, its deletion refused", found, err)
	}
}

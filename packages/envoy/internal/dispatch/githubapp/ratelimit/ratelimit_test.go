package ratelimit

import (
	"os"
	"testing"
	"time"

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
func strikeNow(t *testing.T, store *Store) Limit {
	t.Helper()
	wait, err := store.Strike(t.Context(), scope, 0)
	if err != nil {
		t.Fatalf("strike %s: %v", scope, err)
	}
	limit, found, err := store.Get(t.Context(), scope)
	if err != nil || !found {
		t.Fatalf("read %s back: found=%v err=%v", scope, found, err)
	}
	if wait < limit.Wait-5*time.Second || wait > limit.Wait+5*time.Second {
		t.Fatalf("the strike of %s answered a wait of %s, and the row it wrote holds %s", scope, wait, limit.Wait)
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
	wait, err := store.Strike(t.Context(), scope, largest)
	if err != nil {
		t.Fatal(err)
	}
	if wait < largest-time.Microsecond {
		t.Errorf("the recorded wait is %s, want %s within the database's precision", wait, largest)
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
	if again, _, err := store.Get(t.Context(), scope); err != nil || !again.updatedAt.Equal(carried.updatedAt) {
		t.Fatalf("the same carry again moved updated_at from %s to %s (%v)", carried.updatedAt, again.updatedAt, err)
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

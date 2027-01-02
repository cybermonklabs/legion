//go:build testhooks

package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A writer in line for an owner, where neither its process nor its request limits the wait, lifts
// the role's default statement_timeout for the wait alone: it stands in one statement past that
// default, the same backend and the same start of its query all the while, and gets its turn once
// the holder lets go.
//
//nolint:paralleltest // the wait has to outlast the 200 ms role default it gives its database (lockWaitRoleDefault), a wall-clock bound parallel tests' load could push a statement around the wait past.
func TestAWriterInLineWithNoLimitWaitsPastTheRolesDefault(t *testing.T) {
	s, owners := openOwnerLockStore(t)
	setLockWaitRoleDefault(t, s, lockWaitRoleDefault)
	process := newTurnProcess(t, s, "turn-lifted", TurnLimits{Places: defaultTurnLimits.Places})
	release := holdOutside(t, s, owners.issueA)
	writer := process.start(turnBackground(t), "the writer", lockEach(owners.issueA))
	process.awaitCounts("the writer in line", turnCounts{inLine: 1})
	standing := func() (int32, time.Time) {
		t.Helper()
		var pid int32
		var began time.Time
		if err := s.Pool.QueryRow(context.Background(), `select pid, query_start from pg_stat_activity
			where datname = current_database() and query = $1 and wait_event_type = 'Lock'`, OwnerLockStatement).Scan(&pid, &began); err != nil {
			t.Fatalf("find the writer's wait at the owner keys: %v", err)
		}
		return pid, began
	}
	pid, began := standing()
	testwait.Span(t, lockWaitPastTheDefault, lockWaitSpanWhy)
	if stillPID, stillBegan := standing(); stillPID != pid || !stillBegan.Equal(began) {
		t.Fatalf("the writer's wait moved from backend %d at %s to backend %d at %s, want one statement past the role's default", pid, began, stillPID, stillBegan)
	}
	release()
	requireTurnCommit(t, process.granted(writer, "the writer"))
	process.requireNobodyLeft()
}

// A writer in line for several owners in one call, refused at its limit, names the owner that was
// busy: the one its wait listed right after those it was granted, not the first it asked for.
func TestAWriterInLineForSeveralOwnersNamesTheBusyOne(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	limits := defaultTurnLimits
	limits.Wait = time.Second
	process := newTurnProcess(t, database, "turn-busy-one", limits)
	holdOutside(t, database, issues[1])
	got := testwait.Receive(t, "the writer to be refused", process.start(turnRequestContext(t), "the writer of both issues", func(ctx context.Context, tx pgx.Tx) error {
		return LockOwners(ctx, tx, issues[0], issues[1])
	}))
	var refusal *TurnRefusedError
	if !errors.As(got.err, &refusal) || refusal.Owner != issues[1] {
		t.Fatalf("the writer got %v, want a refusal that names the busy %s", got.err, issues[1].Key)
	}
	process.requireNobodyLeft()
}

// A writer in line for one owner whose key another session holds, refused at its limit while its
// context is live, found the owner busy: it does not fail.
func TestAWriterInLineForOneHeldOwnerIsRefusedAsBusyAtItsLimit(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	limits := defaultTurnLimits
	limits.Wait = time.Second
	process := newTurnProcess(t, database, "turn-one-held", limits)
	holdOutside(t, database, issues[0])
	got := testwait.Receive(t, "the writer to be refused", process.start(turnRequestContext(t), "the writer", lockEach(issues[0])))
	var refusal *TurnRefusedError
	if !errors.As(got.err, &refusal) || refusal.Owner != issues[0] {
		t.Fatalf("the writer got %v, want a refusal that names the busy %s", got.err, issues[0].Key)
	}
	process.requireNobodyLeft()
}

// A writer in line for two owners, the first of whose keys in the wait's order another session
// holds, is refused at its limit naming that owner, though it asked for the other first: the wait
// lists every key before it takes one, and was granted none.
func TestAWriterInLineBehindItsFirstKeyNamesItsOwner(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	var ordered bool
	if err := database.Pool.QueryRow(t.Context(), `select hashtext($1) < hashtext($2)`, issues[0].LockKey(), issues[1].LockKey()).Scan(&ordered); err != nil {
		t.Fatalf("compare the owners' hashes: %v", err)
	}
	if !ordered {
		issues[0], issues[1] = issues[1], issues[0]
	}
	limits := defaultTurnLimits
	limits.Wait = time.Second
	process := newTurnProcess(t, database, "turn-first-held", limits)
	holdOutside(t, database, issues[0])
	got := testwait.Receive(t, "the writer to be refused", process.start(turnRequestContext(t), "the writer of both issues", func(ctx context.Context, tx pgx.Tx) error {
		return LockOwners(ctx, tx, issues[1], issues[0])
	}))
	var refusal *TurnRefusedError
	if !errors.As(got.err, &refusal) || refusal.Owner != issues[0] {
		t.Fatalf("the writer got %v, want a refusal that names the busy %s", got.err, issues[0].Key)
	}
	process.requireNobodyLeft()
}

// A wait over several owners' keys that its limit ended names as busy the owner of the key it listed
// right after those it was granted, and the first owner it wanted where it listed no key past them,
// as when the limit ended it before it listed a key; it reads no list past its end.
func TestAnOwnerWaitNamesTheOwnerOfTheFirstKeyItListedAndWasNotGranted(t *testing.T) {
	t.Parallel()
	issues := turnIssues(3)
	wants := []turnWant{{lock: turnLock{owner: issues[0]}}, {lock: turnLock{owner: issues[1]}}, {lock: turnLock{owner: issues[2]}}}
	of := []int{0, 1, 2}
	for _, c := range []struct {
		name            string
		listed, granted []int
		want            Owner
	}{
		{"nothing listed", nil, nil, issues[0]},
		{"every listed key granted", []int{2}, []int{2}, issues[0]},
		{"a key listed past those granted", []int{2, 1, 0}, []int{2}, issues[1]},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if read := recover(); read != nil {
					t.Errorf("naming the busy owner panicked: %v", read)
				}
			}()
			if got := busyOwnerAt(wants, of, c.listed, c.granted); got.owner != c.want {
				t.Errorf("the busy owner is %s, want %s", got.owner.Key, c.want.Key)
			}
		})
	}
}

// A request whose limit leaves its wait for two owners a millisecond is refused as one that found
// them busy, not failed, whether the bound ends the wait before it lists a key or after: a refusal
// that names an owner names the first it asked for, whose key the wait would take first.
func TestAWaitForSeveralOwnersThatItsLimitEndsUnlistedIsRefused(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	var ordered bool
	if err := database.Pool.QueryRow(t.Context(), `select hashtext($1) < hashtext($2)`, issues[0].LockKey(), issues[1].LockKey()).Scan(&ordered); err != nil {
		t.Fatalf("compare the owners' hashes: %v", err)
	}
	if !ordered {
		issues[0], issues[1] = issues[1], issues[0]
	}
	holdOutside(t, database, issues...)
	const wait = time.Second
	process := newTurnProcess(t, database, "turn-unlisted", TurnLimits{Wait: wait, Places: defaultTurnLimits.Places})
	request := WithTurnRequest(turnBackground(t))
	turnRequestOf(request).noteWait(wait - time.Millisecond)
	got := testwait.Receive(t, "the request to be refused", process.start(request, "the request", func(ctx context.Context, tx pgx.Tx) error {
		return LockOwners(ctx, tx, issues[0], issues[1])
	}))
	var refusal *TurnRefusedError
	if !errors.As(got.err, &refusal) || refusal.Owner != issues[0] && refusal.Owner != (Owner{}) {
		t.Fatalf("the request got %v, want a refusal that names %s or no owner", got.err, issues[0].Key)
	}
	process.requireNobodyLeft()
}

// A writer in line for two owners shared, both held, named in the reverse of the order of their
// hashes, stands for the owner its wait takes first: once the other owner is free, a writer that
// shares it goes by, and a writer of the busy one waits in memory behind the one in line. The writer
// in line keeps its places for an hour, so only its stand lets the other writer go by.
func TestAWriterInLineForTwoSharedOwnersStandsForTheOneItsWaitTakesFirst(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	var ordered bool
	if err := database.Pool.QueryRow(t.Context(), `select hashtext($1) < hashtext($2)`, issues[0].LockKey(), issues[1].LockKey()).Scan(&ordered); err != nil {
		t.Fatalf("compare the owners' hashes: %v", err)
	}
	first, second := issues[0], issues[1]
	if !ordered {
		first, second = second, first
	}
	limits := releasingAfter(time.Hour)
	limits.GiveWay, limits.Round, limits.Partial = time.Hour, time.Hour, time.Hour
	process := newTurnProcess(t, database, "turn-shared-owners", limits)
	start := func(what string, owners ...Owner) <-chan turnWriteResult {
		return process.start(turnRequestContext(t), what, func(ctx context.Context, tx pgx.Tx) error { return LockOwnersShared(ctx, tx, owners...) })
	}
	releaseFirst, releaseSecond := holdOutside(t, database, first), holdOutside(t, database, second)
	both := start("the writer of both", second, first)
	process.awaitCounts("the writer of both in line", turnCounts{inLine: 1})
	releaseSecond()
	requireTurnCommit(t, process.granted(start("a writer of the second", second), "the writer of the free owner"))
	waits := start("a writer of the first", first)
	process.awaitCounts("the writer of the busy owner behind the one in line", turnCounts{inLine: 1, inMemory: 1})
	releaseFirst()
	commitEach(t, process, []<-chan turnWriteResult{both, waits})
	process.requireNobodyLeft()
}

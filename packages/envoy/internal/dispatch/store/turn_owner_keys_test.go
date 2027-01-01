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

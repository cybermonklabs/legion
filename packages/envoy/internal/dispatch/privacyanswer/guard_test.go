package privacyanswer

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

const (
	makePrivate   = `update projects set visibility = 'private' where key = 'FIRST'`
	takeTheirLock = `select pg_advisory_xact_lock(hashtext('dispatch-privacy-answer'), 0)`
)

type guardRig struct {
	db *store.Store
	// gated is db behind gate, which holds or answers a statement of the check that runs on it.
	gated *store.Store
	gate  *storetest.StatementGate
	fake  *clocktest.Fake
	guard Guard
	ended atomic.Int32
}

func newGuardRig(t *testing.T) *guardRig {
	t.Helper()
	db, gate, fake := storetest.Open(t), storetest.NewStatementGate(), clocktest.New(time.Now())
	r := &guardRig{db: db, gated: storetest.TracedStore(t, db, gate), gate: gate, fake: fake}
	r.guard.Clock = clocktest.TimeoutsAtGiveUp(t, fake)
	r.guard.OnRestricted(func() { r.ended.Add(1) })
	r.exec(t, `insert into projects (key, name, default_assignee) values ('FIRST', 'First', 'alice')`)
	return r
}

func (r *guardRig) exec(t *testing.T, sql string) {
	t.Helper()
	_, err := r.db.Pool.Exec(t.Context(), sql)
	require.NoError(t, err, sql)
}

func (r *guardRig) begin(t *testing.T, level pgx.TxIsoLevel) pgx.Tx {
	t.Helper()
	tx, err := r.db.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func (r *guardRig) requireOpenCheck(t *testing.T) {
	t.Helper()
	require.NoError(t, r.guard.Check(t.Context(), r.db))
	require.True(t, r.guard.HeldOpen(), "a check that found nothing restricted")
}

func isRequiredRead(data pgx.TraceQueryStartData) bool {
	return strings.Contains(data.SQL, RequiredSQL)
}

// A build that restricts access takes this lock and waits 35 seconds for answers of 30. With another lock the two builds
// order nothing, and a longer answer outlives the wait, so both values are part of what builds agree on.
func TestTheLockAndTheTimeAreThoseARestrictingBuildWaitsFor(t *testing.T) {
	require.Equal(t, `hashtext('dispatch-privacy-answer'), 0`, lockKey)
	require.Equal(t, 30*time.Second, ListenerLifetime)
	require.Equal(t, 5*time.Second, RefreshEvery)
}

func TestACheckWithoutTheLockRenewsNothing(t *testing.T) {
	r := newGuardRig(t)
	r.requireOpenCheck(t)
	holder := r.begin(t, pgx.ReadCommitted)
	_, err := holder.Exec(t.Context(), takeTheirLock)
	require.NoError(t, err)

	r.fake.Advance(20 * time.Second)
	require.NoError(t, r.guard.Check(t.Context(), r.db))
	r.fake.Advance(10*time.Second - time.Nanosecond)
	require.True(t, r.guard.HeldOpen(), "the answer from before the lock was taken")
	r.fake.Advance(time.Nanosecond)
	require.False(t, r.guard.HeldOpen(), "the check without the lock renewed the answer")
	require.Zero(t, r.ended.Load(), "an answer that is too old is no restriction")

	require.NoError(t, holder.Rollback(t.Context()))
	r.requireOpenCheck(t)
}

func TestACheckWithoutTheLockStillFindsARestriction(t *testing.T) {
	r := newGuardRig(t)
	r.requireOpenCheck(t)
	r.exec(t, makePrivate)
	_, err := r.begin(t, pgx.ReadCommitted).Exec(t.Context(), takeTheirLock)
	require.NoError(t, err)
	require.NoError(t, r.guard.Check(t.Context(), r.db))
	require.False(t, r.guard.HeldOpen())
	require.EqualValues(t, 1, r.ended.Load())
}

func TestACheckFindsARestrictionThatCommitsBetweenItsLockAndItsRead(t *testing.T) {
	r := newGuardRig(t)
	r.requireOpenCheck(t)
	var restricted error
	r.gate.Arm(isRequiredRead, func(ctx context.Context, _ *pgx.Conn) {
		_, restricted = r.db.Pool.Exec(ctx, makePrivate)
	})
	require.NoError(t, r.guard.Check(t.Context(), r.gated))
	require.NoError(t, restricted)
	require.False(t, r.guard.HeldOpen())
	require.EqualValues(t, 1, r.ended.Load())

	t.Run("control: a snapshot from before the restriction misses it", func(t *testing.T) {
		r := newGuardRig(t)
		early := r.begin(t, pgx.RepeatableRead)
		_, err := early.Exec(t.Context(), takeTheirLock)
		require.NoError(t, err)
		r.exec(t, makePrivate)
		required, err := Required(t.Context(), early)
		require.NoError(t, err)
		require.False(t, required)
	})
}

func TestASlowCheckHoldsItsAnswerFromItsStart(t *testing.T) {
	r := newGuardRig(t)
	reached, release := make(chan struct{}), make(chan struct{})
	r.gate.Arm(isRequiredRead, func(ctx context.Context, _ *pgx.Conn) {
		close(reached)
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	done := make(chan error, 1)
	go func() { done <- r.guard.Check(t.Context(), r.gated) }()
	testwait.Receive(t, "the slow check to reach its read", reached)
	const took = 10 * time.Second
	r.fake.Advance(took)
	close(release)
	require.NoError(t, testwait.Receive(t, "the slow check to end", done))
	fromItsEnd := &Guard{Clock: r.guard.Clock}
	fromItsEnd.holdOpen(r.fake.Now())

	r.fake.Advance(ListenerLifetime - took - time.Nanosecond)
	require.True(t, r.guard.HeldOpen())
	r.fake.Advance(time.Nanosecond)
	require.False(t, r.guard.HeldOpen())
	require.True(t, fromItsEnd.HeldOpen(), "control: an answer counted from the check's end still stands")
}

func TestAFailedCheckLeavesTheAnswerAsItIs(t *testing.T) {
	r := newGuardRig(t)
	r.requireOpenCheck(t)
	stopped, stop := context.WithCancel(t.Context())
	stop()
	r.fake.Advance(ListenerLifetime - time.Nanosecond)
	require.Error(t, r.guard.Check(stopped, r.db))
	require.True(t, r.guard.HeldOpen(), "a failed check ended an answer that still stood")
	r.fake.Advance(time.Nanosecond)
	require.False(t, r.guard.HeldOpen(), "a failed check renewed the answer")
	require.Zero(t, r.ended.Load())

	r.exec(t, makePrivate)
	require.NoError(t, r.guard.Check(t.Context(), r.db))
	require.EqualValues(t, 1, r.ended.Load(), "the first check that answers tells of a restriction, however old the open answer is")
}

func TestEachRestrictionEndsTheAnswerOnce(t *testing.T) {
	for _, restriction := range []struct{ name, set, unset string }{
		{"a private project", makePrivate, `update projects set visibility = 'public' where key = 'FIRST'`},
		{
			"a limited person", `insert into people (email, member_kind) values ('limited@example.com', 'restricted')`,
			`update people set member_kind = 'full' where email = 'limited@example.com'`,
		},
		{
			"a project in preparation", `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
				values ('FIRST', 1, 'preparing', 'alice', now())`,
			`insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
				values ('FIRST', 2, 'cancelled', 'alice', now())`,
		},
	} {
		t.Run(restriction.name, func(t *testing.T) {
			r := newGuardRig(t)
			r.requireOpenCheck(t)
			r.exec(t, restriction.set)
			for range 2 {
				require.NoError(t, r.guard.Check(t.Context(), r.db))
				require.False(t, r.guard.HeldOpen())
				require.EqualValues(t, 1, r.ended.Load(), "only the check that ends an open answer tells of it")
			}
			r.exec(t, restriction.unset)
			r.requireOpenCheck(t)
		})
	}
}

func TestRunChecksAtEachInterval(t *testing.T) {
	r := newGuardRig(t)
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		r.guard.Run(ctx, r.db)
	}()
	due := r.fake.Now().Add(RefreshEvery)
	for range 2 {
		r.fake.AwaitArmedAt(t, "the next check", due)
		r.fake.Set(due)
		due = due.Add(RefreshEvery)
	}
	r.fake.AwaitArmedAt(t, "the check after the second", due)
	require.True(t, r.guard.HeldOpen())
	r.fake.Set(due.Add(-RefreshEvery).Add(ListenerLifetime - time.Nanosecond))
	require.True(t, r.guard.HeldOpen(), "the second check renewed the answer of the first")
	stop()
	testwait.Receive(t, "the checks to end with their context", ended)
}

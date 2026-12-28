//go:build unix

package privacyanswer

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestStartupAndRawSQLRestrictionsPublishWithinOneCheck(t *testing.T) {
	for _, restriction := range []struct {
		name string
		sql  string
	}{
		{"limited member at startup", `insert into people(email, member_kind) values ('limited@example.com', 'restricted')`},
		{"raw SQL project restriction", `update projects set visibility = 'private' where key = 'FIRST'`},
	} {
		t.Run(restriction.name, func(t *testing.T) {
			r := newGuardRig(t)
			if restriction.name == "raw SQL project restriction" {
				require.NoError(t, r.guard.Check(t.Context(), r.db))
				answerOf(t, r.client, bus.PrivacyAnswerOpen)
			}
			_, err := r.db.Pool.Exec(t.Context(), restriction.sql)
			require.NoError(t, err)
			holder := beginGuardTx(t, r.db)
			require.NoError(t, store.ExecLockWait(t.Context(), holder, `select pg_advisory_xact_lock(`+lockKey+`)`))
			require.NoError(t, r.guard.Check(t.Context(), r.db))
			answerOf(t, r.client, bus.PrivacyAnswerRestricted)
		})
	}
}

func TestOpenCheckPausedBeforeLockUsesRestrictionCommittedDuringWait(t *testing.T) {
	r := newGuardRig(t)
	require.NoError(t, r.guard.Check(t.Context(), r.db))
	gate := storetest.NewStatementGate()
	reached, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "pg_try_advisory_xact_lock")
	}, func(ctx context.Context, _ *pgx.Conn) {
		close(reached)
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	checker := Guard{Client: r.client, Clock: clocktest.TimeoutsAtGiveUp(t, clocktest.New(time.Now()))}
	checked := &store.Store{Pool: storetest.Traced(t, r.db.Pool, gate, nil)}
	done := runGuardCall(func() error { return checker.Check(t.Context(), checked) })
	testwait.Receive(t, "the public check to pause just before taking the lock", reached)
	tx := beginGuardTx(t, r.db)
	restricting := runGuardCall(func() error { return r.guard.Restrict(t.Context(), tx) })
	r.fake.AwaitArmedAt(t, "a new restriction's wait", r.fake.Now().Add(35*time.Second))
	r.fake.Advance(35 * time.Second)
	require.NoError(t, testwait.Receive(t, "the restriction guard to finish", restricting))
	_, err := tx.Exec(t.Context(), `update projects set visibility = 'private' where key = 'FIRST'`)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(t.Context()))
	release <- struct{}{}
	require.NoError(t, testwait.Receive(t, "the delayed public check to reread the committed restriction", done))
	answerOf(t, r.client, bus.PrivacyAnswerRestricted)
}

type afterPrivacyRead struct {
	reads   atomic.Int32
	reached chan uint32
	release <-chan struct{}
}

type afterPrivacyReadKey struct{}

func (b *afterPrivacyRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "public.dispatch_privacy_active()") && b.reads.Add(1) == 2 {
		return context.WithValue(ctx, afterPrivacyReadKey{}, true)
	}
	return ctx
}

func (b *afterPrivacyRead) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(afterPrivacyReadKey{}) == nil || data.Err != nil {
		return
	}
	b.reached <- conn.PgConn().PID()
	select {
	case <-b.release:
	case <-ctx.Done():
	}
}

func TestOpenCheckLosesConnectionAfterDatabaseReadCannotPublishOpen(t *testing.T) {
	r := newGuardRig(t)
	require.NoError(t, r.guard.Check(t.Context(), r.db))
	release := make(chan struct{})
	defer close(release)
	barrier := &afterPrivacyRead{reached: make(chan uint32, 1), release: release}
	checked := &store.Store{Pool: storetest.Traced(t, r.db.Pool, barrier, nil)}
	checker := Guard{Client: r.client, Clock: clocktest.TimeoutsAtGiveUp(t, clocktest.New(time.Now()))}
	done := runGuardCall(func() error { return checker.Check(t.Context(), checked) })
	pid := testwait.Receive(t, "the open check's database read to finish while holding the lock", barrier.reached)
	var terminated bool
	require.NoError(t, r.db.Pool.QueryRow(t.Context(), `select pg_terminate_backend($1)`, pid).Scan(&terminated))
	require.True(t, terminated)
	tx := beginGuardTx(t, r.db)
	restricting := runGuardCall(func() error { return r.guard.Restrict(t.Context(), tx) })
	r.fake.AwaitArmedAt(t, "the restriction after the check lost its connection", r.fake.Now().Add(35*time.Second))
	r.fake.Advance(35 * time.Second)
	require.NoError(t, testwait.Receive(t, "the new restriction guard", restricting))
	_, err := tx.Exec(t.Context(), `update projects set visibility = 'private' where key = 'FIRST'`)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(t.Context()))
	restricted := answerOf(t, r.client, bus.PrivacyAnswerRestricted)
	release <- struct{}{}
	require.Error(t, testwait.Receive(t, "the check on the terminated connection to refuse", done))
	require.Equal(t, restricted, answerOf(t, r.client, bus.PrivacyAnswerRestricted))
}

func TestSettersWaitWithoutHoldingProjectOrMemberMutationLocks(t *testing.T) {
	for _, setter := range []string{"project", "member"} {
		t.Run(setter, func(t *testing.T) {
			r := newGuardRig(t)
			_, err := r.db.Pool.Exec(t.Context(), `insert into people(email, member_kind) values ('reader@example.com', 'full')`)
			require.NoError(t, err)
			storetest.TurnRowSecurityOn(t, r.db)
			tx := beginGuardTx(t, r.db)
			done := runGuardCall(func() error {
				if setter == "project" {
					_, _, err := access.SetVisibility(t.Context(), tx, events.NewBroker(), "FIRST", model.ProjectPrivate, model.BrowserActor("alice"), r.guard.Restrict)
					return err
				}
				_, err := access.SetMemberKind(t.Context(), tx, "reader@example.com", model.MemberRestricted, r.guard.Restrict)
				return err
			})
			r.fake.AwaitArmedAt(t, "the setter's guard to wait", r.fake.Now().Add(35*time.Second))
			answerOf(t, r.client, bus.PrivacyAnswerRestricted)
			other := beginGuardTx(t, r.db)
			_, err = access.SetMemberKind(t.Context(), other, "reader@example.com", model.MemberFull, nil)
			require.NoError(t, err)
			_, _, err = access.SetVisibility(t.Context(), other, events.NewBroker(), "FIRST", model.ProjectPublic, model.BrowserActor("alice"), nil)
			require.NoError(t, err)
			require.NoError(t, other.Commit(t.Context()))
			r.fake.Advance(35 * time.Second)
			require.NoError(t, testwait.Receive(t, "the restrictive setter after its full wait", done))
			require.NoError(t, tx.Commit(t.Context()))
			require.NoError(t, r.guard.Check(t.Context(), r.db))
			answerOf(t, r.client, bus.PrivacyAnswerRestricted)
		})
	}
}

func TestSecondRestrictionStaysRestrictedAfterFirstIsLifted(t *testing.T) {
	r := newGuardRig(t)
	_, err := r.db.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'FIRST'`)
	require.NoError(t, err)
	require.NoError(t, r.guard.Check(t.Context(), r.db))
	second := beginGuardTx(t, r.db)
	done := runGuardCall(func() error { return r.guard.Restrict(t.Context(), second) })
	r.fake.AwaitArmedAt(t, "the second restriction to publish before waiting", r.fake.Now().Add(35*time.Second))
	_, err = r.db.Pool.Exec(t.Context(), `update projects set visibility = 'public' where key = 'FIRST'`)
	require.NoError(t, err)
	other := bustest.Client(t, r.url, bus.WithEnvironment(testnats.SeedOnly("")))
	checker := Guard{Client: other, Clock: clocktest.TimeoutsAtGiveUp(t, r.fake)}
	require.NoError(t, checker.Check(t.Context(), r.db))
	answerOf(t, other, bus.PrivacyAnswerRestricted)
	r.fake.Advance(35 * time.Second)
	require.NoError(t, testwait.Receive(t, "the second restriction's full wait", done))
	_, err = second.Exec(t.Context(), `update projects set visibility = 'private' where key = 'SECOND'`)
	require.NoError(t, err)
	require.NoError(t, second.Commit(t.Context()))
	require.NoError(t, checker.Check(t.Context(), r.db))
	answerOf(t, other, bus.PrivacyAnswerRestricted)
}

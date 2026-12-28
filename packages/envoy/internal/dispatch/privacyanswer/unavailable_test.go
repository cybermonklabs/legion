//go:build unix

package privacyanswer

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCheckBoundsAnUnansweredHubAndRecovers(t *testing.T) {
	r := newGuardRig(t)
	restore := r.server.FreezeReplies(t)
	defer restore()
	checker := Guard{Client: r.client, Clock: r.fake}
	done := runGuardCall(func() error { return checker.Check(t.Context(), r.db) })
	r.fake.AwaitArmedAt(t, "the unanswered hub read's deadline", r.fake.Now().Add(time.Second))
	r.fake.Advance(time.Second)
	require.Error(t, testwait.Receive(t, "the unanswered hub check to return at its bound", done))
	restore()
	require.NoError(t, r.guard.Check(t.Context(), r.db))
	answerOf(t, r.client, bus.PrivacyAnswerOpen)
}

func TestCancelledRestrictionWaitingForLockDoesNotPublish(t *testing.T) {
	r := newGuardRig(t)
	first := beginGuardTx(t, r.db)
	firstDone := runGuardCall(func() error { return r.guard.Restrict(t.Context(), first) })
	r.fake.AwaitArmedAt(t, "the first restriction's wait", r.fake.Now().Add(35*time.Second))
	restricted := answerOf(t, r.client, bus.PrivacyAnswerRestricted)
	second := beginGuardTx(t, r.db)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	secondDone := runGuardCall(func() error { return r.guard.Restrict(ctx, second) })
	if err, early := storetest.WaitForQueuedBehindBackend(t, r.db, first.Conn().PgConn().PID(), second.Conn().PgConn().PID(), secondDone); early {
		t.Fatalf("the second restriction did not wait for the guard lock: %v", err)
	}
	cancel()
	require.Error(t, testwait.Receive(t, "the cancelled advisory lock waiter", secondDone))
	require.Equal(t, restricted, answerOf(t, r.client, bus.PrivacyAnswerRestricted))
	r.fake.Advance(35 * time.Second)
	require.NoError(t, testwait.Receive(t, "the first restriction guard to finish", firstDone))
	require.NoError(t, first.Rollback(t.Context()))
	require.NoError(t, r.guard.Check(t.Context(), r.db))
	answerOf(t, r.client, bus.PrivacyAnswerOpen)
}

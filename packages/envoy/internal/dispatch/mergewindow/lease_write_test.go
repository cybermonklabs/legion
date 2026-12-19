package mergewindow

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestLeaseWriteSurvivesPassCancellation(t *testing.T) {
	database := storetest.Open(t)
	const fingerprint = "pending-input"
	const updateRetry = `update merge_window_passes set retry_at=$2, failures=least(failures+1,8) where repo=$1`
	retryAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name         string
		cancelBefore bool
	}{
		{"before_begin", true},
		{"before_commit", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			lease, err := database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("acquire lease: %v", err)
			}
			defer lease.Release()
			repo := "o/" + tc.name
			if err := execLeaseWrite(ctx, lease, invalidateCompletedInput, repo, fingerprint, retryAt); err != nil {
				t.Fatalf("seed pass: %v", err)
			}

			passCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			want := passState{pending: fingerprint}
			var wantErr error
			if tc.cancelBefore {
				cancel()
				err = execLeaseWrite(passCtx, lease, updateRetry, repo, retryAt)
				wantErr = context.Canceled
			} else {
				err = inLeaseTx(passCtx, lease, func(txCtx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(txCtx, updateRetry, repo, retryAt)
					// Cancel here so the statement has returned but the commit has not started.
					cancel()
					return err
				})
				want.retryAt, want.failures = retryAt, 1
			}
			if lease.Conn().IsClosed() {
				t.Fatalf("pass cancellation closed the lease: %v", err)
			}
			if !errors.Is(err, wantErr) {
				t.Fatalf("lease write returned %v, want %v", err, wantErr)
			}

			e := &Evaluator{}
			read := func() passState {
				t.Helper()
				state, err := e.readPass(ctx, lease, repo, nil, retryAt)
				if err != nil {
					t.Fatalf("read pass on lease: %v", err)
				}
				return state
			}
			if got := read(); !got.retryAt.Equal(want.retryAt) || got.failures != want.failures || got.pending != want.pending || got.completed != want.completed {
				t.Fatalf("after lease write: got %+v, want %+v", got, want)
			}
			due := e.finishPass(lease, repo, fingerprint, false, time.Time{}, want.failures, nil)
			if got := read(); got.retryAt.IsZero() || !got.retryAt.Equal(due.Truncate(time.Microsecond)) || got.failures != want.failures+1 {
				t.Fatalf("after finishPass: retry_at=%v, failures=%d; want retry at %v with %d failures", got.retryAt, got.failures, due, want.failures+1)
			}
		})
	}
}

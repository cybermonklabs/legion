package cievents

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func isDeadlock(err error) bool {
	var pgErr *pgconn.PgError
	return err != nil && (errors.As(err, &pgErr) && pgErr.Code == "40P01" || strings.Contains(err.Error(), "SQLSTATE 40P01"))
}

func lockWaiters(t *testing.T, pool *store.Pool) (string, bool) {
	t.Helper()
	var waiting int
	err := pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity
		where datname = current_database() and wait_event_type = 'Lock' and pid <> pg_backend_pid()`).Scan(&waiting)
	return fmt.Sprintf("waiting=%d, err=%v", waiting, err), err == nil && waiting > 0
}

func commitIn(ctx context.Context, pool *store.Pool, apply func(tx pgx.Tx) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := apply(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// A single-message retry of a status and a batch holding the same status's head never deadlock:
// the retry takes its head's hold lock before it locks the status's row. The batch takes A's hold
// lock and stops before its status (A, ci/x), whose row does not exist yet; then the row is stored,
// with a status made before the activation, and the retry, a newer status of (A, ci/x), begins.
// Once the retry waits on a lock, the batch goes on. Both commit, and the retry is not parked.
// The control, the retry's apply without its head lock (applyOne), locks the row first, then waits
// for A's hold lock as it holds the head after the replaced status, while the batch waits for the
// row: Postgres ends one of them with its deadlock (SQLSTATE 40P01), or the retry parks as poison.
//
// Mutant (fails): a retry that takes no head lock before its rows (the first case deadlocks).
func TestARetryAndABatchOnOneStatusNeverDeadlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		control bool
		retry   func(ctx context.Context, tx pgx.Tx, registry *Registry, raw Raw) (Result, error)
	}{
		{name: "the retry as the intake applies it", retry: ApplyAlone},
		{name: "the retry's apply without its head lock, the control", control: true,
			retry: func(ctx context.Context, tx pgx.Tx, registry *Registry, raw Raw) (Result, error) {
				return applyOne(ctx, tx, registry, decodeRaw(raw), true)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := testPool(t)
			a := headSHA(98)
			replacing := func(id int64, seq uint64) Raw {
				return rawOf(t, statusAnswer(t, a, "ci/x", []testStatus{{sha: a, context: "ci/x", state: "failure", id: id, created: time.Now()}},
					1, time.Now(), seq))
			}
			paused, resume := make(chan struct{}), make(chan struct{})
			handler := StatusHandler()
			apply := handler.Apply
			handler.Apply = func(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
				if msg.StreamSeq == 20 {
					close(paused)
					select {
					case <-resume:
					case <-time.After(30 * time.Second):
					}
				}
				return apply(ctx, tx, msg)
			}
			batchDone := make(chan error, 1)
			go func() {
				batchDone <- commitIn(ctx, pool, func(tx pgx.Tx) error {
					_, err := ApplyBatch(ctx, tx, NewRegistry(handler), []Raw{replacing(990, 20)})
					return err
				})
			}()
			testwait.Receive(t, "the batch to hold A and stop before its status", paused)
			if _, err := pool.Exec(ctx, `insert into ci_commit_statuses (repo, repository_id, head_sha, context, status_id, state, created_at,
					first_stored_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
				values ($1, 1, $2, 'ci/x', 950, 'success', $3, now(), now(), now(), 2, $4, 'seeded-ci/x')`,
				testRepo, a, laneActivatedAt.Add(-time.Hour), testEpoch); err != nil {
				t.Fatalf("store A's ci/x made before the activation: %v", err)
			}
			type retried struct {
				result Result
				err    error
			}
			retryDone := make(chan retried, 1)
			go func() {
				var result Result
				err := commitIn(ctx, pool, func(tx pgx.Tx) error {
					var err error
					result, err = tc.retry(ctx, tx, NewRegistry(StatusHandler()), replacing(980, 10))
					return err
				})
				retryDone <- retried{result: result, err: err}
			}()
			testwait.Until(t, "the retry to wait on a lock", func() (string, bool) { return lockWaiters(t, pool) })
			close(resume)
			batchErr := testwait.Receive(t, "the batch to end", batchDone)
			retry := testwait.Receive(t, "the retry to end", retryDone)
			deadlocked := isDeadlock(batchErr) || isDeadlock(retry.err) || retry.result.Parked != "" && isDeadlock(retry.result.Err)
			if tc.control {
				if !deadlocked {
					t.Errorf("the control did not deadlock (batch: %v; retry: %v, parked %q: %v): it shows nothing",
						batchErr, retry.err, retry.result.Parked, retry.result.Err)
				}
				return
			}
			if batchErr != nil || retry.err != nil || retry.result.Parked != "" {
				t.Errorf("the batch ended %v and the retry %v, parked %q (%v); want both committed and nothing parked",
					batchErr, retry.err, retry.result.Parked, retry.result.Err)
			}
		})
	}
}

package legion

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A write of Legion observations waits for the observations' lock past the role's default
// statement_timeout and gives its transaction back the bound in force before
// (store.QueueLockWait): another write of observations ahead holds the lock to its commit. A
// daemon write's step waits for the fence's gate past that default behind a raise that holds the
// gate (TransactionStep), a raise waits for the gate behind a daemon write's step that holds it
// shared (RaiseFence's raiseGate), and a raise waits for the fence's activation lock behind the
// registration of a process of an earlier build, which the trigger on server_processes takes
// exclusively (RaiseFence's raiseActivation), each giving its transaction back the bound in force
// before (storetest.RequireLockWaitsPastTheRolesDefault). The step lifts the default for its gate
// alone: a statement of the write after the step that runs past the role's default is still cut
// there.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheLegionLockWaitsPastTheRolesDefault(t *testing.T) {
	const project = "LOCKWAIT"
	observations := func(ctx context.Context, tx pgx.Tx) error {
		batch := &pgx.Batch{}
		QueueLockObservations(batch)
		return tx.SendBatch(ctx, batch).Close()
	}
	step := func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select txid_current()`); err != nil {
			return err
		}
		return TransactionStep(project, 1, nil, nil)(ctx, tx)
	}
	raise := func(ctx context.Context, tx pgx.Tx) error {
		return store.ExecLockWait(ctx, tx, raiseGate, FenceGateNamespace, project)
	}
	registration := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select pg_catalog.pg_advisory_xact_lock($1, $2)`, FenceActivationNamespace, FenceActivationKey)
		return err
	}
	activation := func(ctx context.Context, tx pgx.Tx) error {
		return store.ExecLockWait(ctx, tx, raiseActivation, FenceActivationNamespace, FenceActivationKey)
	}
	database := storetest.Open(t)
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "the Legion observations (QueueLockObservations)", Hold: observations, Wait: observations},
		{Name: "the fence's gate in a daemon write's step (TransactionStep)", Hold: raise, Wait: step},
		{Name: "the fence's gate in a raise (RaiseFence)", Hold: step, Wait: raise},
		{Name: "the fence's activation lock in a raise (RaiseFence)", Hold: registration, Wait: activation},
	})
	t.Run("a statement after the step", func(t *testing.T) {
		ctx := context.Background()
		tx, err := storetest.Reopened(t, database, func(*pgxpool.Config) {}).Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the write's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if err := step(ctx, tx); err != nil {
			t.Fatalf("the step answered %v, want nil", err)
		}
		_, err = tx.Exec(ctx, `select pg_sleep($1)`, storetest.LockWaitPastTheDefault.Seconds())
		if pgErr := new(pgconn.PgError); !errors.As(err, &pgErr) || pgErr.Code != "57014" {
			t.Fatalf("a statement after the step that runs %s, past the role's default of %s, answered %v, want 57014: the step's lift ends with its gate",
				storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault, err)
		}
	})
}

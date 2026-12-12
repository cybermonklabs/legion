package processes

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAPrunePassEndsWithItsContextAtItsRollback ends a prune pass's context at the entry of the
// rollback of its transaction, which holds the registry's lock (prune), before pgx sends it
// (storetest.StatementGate), as a shutdown ends RunPrune's pass. The pass fails after it takes the
// lock with its connection still open: the row hands prune a beginner whose transactions answer
// the prune statement with an error the database never sees (failingPruneStatement). The row runs
// with the link of the pool prune begins on frozen at the rollback (storetest.LinkedStore), as a
// database that stops answering while a deploy stops the process, and with it carrying bytes. A
// rollback on a context the pass's end cannot end waits at the freeze until the test ends, so the
// frozen row fails at the shared wait for prune, and the carrying row fails on how the rollback
// ended: the database answers it, where the cancellation must end it unsent. Its row is its own
// rather than storetest.CancelAtRollback's: what the pass holds at its rollback is the registry's
// lock, not a transaction id, and what prune answers is its statement's failure.
func TestAPrunePassEndsWithItsContextAtItsRollback(t *testing.T) {
	t.Parallel()
	storetest.LinkRows(t, func(t *testing.T, frozen bool) {
		t.Parallel()
		database := storetest.Open(t)
		gate := storetest.NewStatementGate()
		through, link := storetest.LinkedStore(t, database, gate)
		pass, cancel := context.WithCancel(context.Background())
		defer cancel()
		// Written on prune's goroutine at the rollback, before prune answers, and read once it has.
		var atRollback registryRollback
		gate.Arm(storetest.IsRollback, func(_ context.Context, conn *pgx.Conn) {
			atRollback = readRegistryRollback(database, conn)
			if frozen {
				link.Freeze()
			}
			cancel()
		})
		failed := errors.New("the prune statement failed")
		answered, done := make(chan error, 1), make(chan struct{})
		go func() {
			defer close(done)
			_, err := prune(pass, failingPruneStatement{db: through.Pool, err: failed})
			answered <- err
		}()
		// Before the pools close (cleanups run last registered first): the restore lets a
		// rollback still waiting at the freeze reach the database, so a prune that never answered
		// returns.
		t.Cleanup(func() {
			link.Restore()
			testwait.Receive(t, "prune's goroutine to return once the link was restored", done)
		})

		err := testwait.Receive(t, "prune to answer once its context ended at its rollback", answered)
		if atRollback.conn == nil {
			t.Fatalf("prune answered %v with no rollback started", err)
		}
		atRollback.require(t, "the prune pass's")
		if !errors.Is(err, failed) {
			t.Fatalf("prune answered %v; want its statement's failure", err)
		}
		storetest.RequireUnsentRollback(t, database, gate, atRollback.conn, "the prune pass's rollback")
	})
}

// failingPruneStatement is a beginner whose transactions answer prune's statement (pruneStatement)
// with err, which the database never sees, and send every other statement to the transaction db
// begins: a pass that fails once it holds the registry's lock, with its connection still open and
// its transaction not aborted.
type failingPruneStatement struct {
	db  beginner
	err error
}

func (f failingPruneStatement) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := f.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return failingPruneTx{Tx: tx, err: f.err}, nil
}

// failingPruneTx is a transaction of failingPruneStatement.
type failingPruneTx struct {
	pgx.Tx
	err error
}

func (tx failingPruneTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if sql == pruneStatement {
		return failedRow{err: tx.err}
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}

// failedRow is a row whose Scan answers err.
type failedRow struct{ err error }

func (r failedRow) Scan(...any) error { return r.err }

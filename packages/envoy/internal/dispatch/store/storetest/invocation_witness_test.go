package storetest

import (
	"context"
	"errors"
	"testing"
)

// A call that waits for the held lock inside its transaction - it begins, waits for the lock as a
// transaction-level lock, and writes and commits under it - fails the witness's MovedWait on each
// of its checks of the writes: the transaction that waited is the one that wrote, and it began
// before the holder let go.
func TestTheInvocationWitnessRefusesAWaitInsideTheTransactionThatWrites(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	database := Open(t)
	const application = "dispatch-invocation-control"
	if _, err := database.Pool.Exec(t.Context(), `create table invocation_control (n int)`); err != nil {
		t.Fatal(err)
	}
	RecordInvocationWrites(t, database, "invocation_control")
	named := InvocationStore(t, database, application)
	err, invocation := WitnessInvocation(t, database, application, InvocationKey(`hashtext('invocation-control'), 0`), func(ctx context.Context) error {
		tx, err := named.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('invocation-control'), 0)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into invocation_control values (1)`); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	if err != nil {
		t.Fatalf("the call: %v", err)
	}
	t.Logf("%s", invocation)
	refused := invocation.MovedWait()
	for _, check := range []error{errWaitedInTheWrite, errWroteBeforeRelease} {
		if !errors.Is(refused, check) {
			t.Errorf("MovedWait answered %v, which does not fail its check that %v", refused, check)
		}
	}
}

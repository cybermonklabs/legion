package cievents

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func malformedRunRead(t *testing.T, sha string, id int64, seq uint64) Raw {
	t.Helper()
	return rawOf(t, repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubCheckRun, Repo: testRepo, ObjectID: id, HeadSHA: sha, Need: "4",
		Reason: contracts.RepairUnresolved, Boundary: 1, BoundaryEpoch: testEpoch, ReadAt: time.Now(), Status: 200,
		Phase: contracts.RepairPhaseObject, Body: json.RawMessage(`{"id":"not a number"}`),
	}, seq))
}

func runRowExists(t *testing.T, pool *store.Pool, id int64) bool {
	t.Helper()
	var exists bool
	if err := pool.QueryRow(t.Context(), `select exists (select 1 from ci_check_runs where check_run_id = $1)`, id).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

func applyWhileHeadHeld(t *testing.T, pool *store.Pool, repo, sha string, raw Raw, whileHeld func()) error {
	t.Helper()
	return applyWhileHeld(t, pool, headKeyLock, []any{repo, sha}, raw, whileHeld)
}

func applyWhileHeld(t *testing.T, pool *store.Pool, lock string, args []any, raw Raw, whileHeld func()) error {
	t.Helper()
	return applyBatchWhileHeld(t, pool, lock, args, []Raw{raw}, whileHeld)
}

func applyBatchWhileHeld(t *testing.T, pool *store.Pool, lock string, args []any, batch []Raw, whileHeld func()) error {
	t.Helper()
	ctx := t.Context()
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, lock, args...); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- commitIn(context.Background(), pool, func(tx pgx.Tx) error {
			_, err := ApplyBatch(context.Background(), tx, NewRegistry(CheckRunHandler(), CheckSuiteHandler(), StatusHandler()), batch)
			return err
		})
	}()
	returned := false
	var applyErr error
	testwait.Until(t, "the batch to wait for the head's hold lock, or to return", func() (string, bool) {
		select {
		case applyErr = <-done:
			returned = true
			return "returned", true
		default:
		}
		return lockWaiters(t, pool)
	})
	if returned {
		t.Errorf("the batch returned (%v) while another transaction held its head's hold lock, want it to wait for the lock first", applyErr)
	}
	whileHeld()
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if !returned {
		applyErr = testwait.Receive(t, "the batch to end once the lock is let go", done)
	}
	return applyErr
}

// A parked repair answer whose body does not parse still records its read on the run's row, so its
// batch takes the hold lock of the head its envelope names before any row: while another
// transaction holds A's lock, the batch of a check-run answer of A whose body names its id as text
// waits, and writes no row of the run; once the lock is let go, it parks the answer and records the
// read on a stub of the run.
//
// Mutant (fails): head locks only of what the kind's handler parses (the batch writes the stub at
// once).
func TestAParkedReadWhoseBodyDoesNotParseTakesItsHeadsLockFirst(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	a := headSHA(102)
	err := applyWhileHeadHeld(t, pool, testRepo, a, malformedRunRead(t, a, 1201, 10), func() {
		if runRowExists(t, pool, 1201) {
			t.Errorf("the batch wrote run 1201 while another transaction held A's hold lock")
		}
	})
	if err != nil {
		t.Fatalf("the batch: %v", err)
	}
	if !runRowExists(t, pool, 1201) {
		t.Errorf("after the batch run 1201 has no row, want the parked read recorded on a stub")
	}
}

// A receipt writes the debt of its head's raw copy, which changes what the head reads, so its batch
// takes the hold lock of the head the receipt names before any row: while another transaction holds
// that head's lock, the receipt's batch waits, and writes no debt; once the lock is let go, it writes
// the debt.
//
// Mutant (fails): head locks only of messages a handler is registered for (the receipt writes its
// debt at once).
func TestAReceiptTakesItsHeadsLockFirst(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	debts := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(t.Context(), `select count(*) from ci_receipt_debts where delivery_guid = 'receipt-locked'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	err := applyWhileHeadHeld(t, pool, "octo-org/octo-repo", readerSHA, splitReceipt(t, 93, "receipt-locked", 700, 33, 1, 900), func() {
		if n := debts(); n != 0 {
			t.Errorf("the receipt wrote %d debts while another transaction held its head's hold lock", n)
		}
	})
	if err != nil {
		t.Fatalf("the batch: %v", err)
	}
	if n := debts(); n != 1 {
		t.Errorf("after the batch the receipt holds %d debts, want 1", n)
	}
}

// A parked repair answer whose envelope names no commit has no head to lock before its write, so it
// is parked and records no read: a check-run answer with no head_sha and a body that does not parse
// parks as poison, and the record holds no row of its run.
//
// Mutant (fails): the read recorded on a stub with no head (the run has a row).
func TestAParkedReadThatNamesNoHeadRecordsNothing(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	results := applyCommitted(t, pool, NewRegistry(CheckRunHandler()), malformedRunRead(t, "", 1301, 10))
	if len(results) != 1 || results[0].Parked != ParkedPoison {
		t.Fatalf("the answer applied as %+v, want it parked as poison", results)
	}
	if runRowExists(t, pool, 1301) {
		t.Errorf("run 1301 has a row, want none: its answer names no head to lock")
	}
}

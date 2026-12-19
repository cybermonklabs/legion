package delivery

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The lock of a merged head's kept CI runs as the build before this one takes it, inside its
// transaction, and the statement this build's hold waits on before its transaction begins. The
// text is copied rather than built from this build's key, so a key that takes another lock than
// the deployed build's, or waits on another statement, fails here.
const (
	beforeMergedHeadLock = `select pg_advisory_xact_lock(hashtext('ci-merged-head:' || lower($1) || ':' || $2))`
	mergedHeadHold       = `select pg_advisory_lock(hashtext('ci-merged-head:' || lower($1) || ':' || $2))`
)

// TestTheKeptCIRunsOfAMergedHeadWaitForTheHeadsLockOutsideTheirTransaction holds the lock of a
// merged head's kept runs, as the build before this one takes it, under another spelling of the
// repository, past several session-level tries once RecordMergedHeadCI of that head queues behind
// it. The write runs on a connection of its own, and every sample of that backend shows the hold's
// statement and no transaction older than one try (storetest.HoldPastTries): a write that begins
// first and takes the lock inside its transaction holds no transaction id for the wait, so only
// the transaction's age tells the two apart. Once the lock is given back the write keeps the
// record's runs, as it does with no holder.
func TestTheKeptCIRunsOfAMergedHeadWaitForTheHeadsLockOutsideTheirTransaction(t *testing.T) {
	// Not parallel: storetest.HoldPastTries checks storetest.HeldWaitTransactionBound, a
	// wall-clock bound of 2.25 s, over the 5.5 s HeldWaitSpan.
	pool, ctx := deliveryTestPool(t)
	head := sha("c")
	storeMarksHead(t, ctx, pool, "Acme/Widgets", 7, head, "merged", "")
	record := cistore.State{Checks: map[string]cistore.Check{
		"unit": {Name: "unit", CheckRunID: 9001, URL: "https://github.com/Acme/Widgets/runs/9001", Status: "completed",
			Conclusion: "success", ObservedAt: "2026-12-01T09:00:00Z", AppID: keptAppID},
	}}
	writer, pid := oneConnectionPool(t, pool)
	held := storetest.HeldWaitLock{
		Take: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, beforeMergedHeadLock, "Acme/Widgets", head)
			return err
		},
		Statement: mergedHeadHold,
		Writes:    "ci_merged_head_runs",
	}
	err, samples := storetest.HoldPastTries(t, &store.Store{Pool: pool}, pid, held, func() error {
		return RecordMergedHeadCI(context.Background(), writer, "acme/widgets", 7, head, record, mergedHeadSourceMerge)
	})
	samples.RequireOutside(t, mergedHeadHold)
	if err != nil {
		t.Fatalf("keep the runs of merged #7 once the lock was given back: %v", err)
	}
	wantKept(t, "once the lock was given back", keptRuns(t, ctx, pool, head), record, 7, mergedHeadSourceMerge)
}

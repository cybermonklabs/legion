package graphcensus

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheBackfillsRowLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	document := seedIssueDocument(t, database, "FENCE", "00000000-0000-4000-8000-0000000000f1", "Held.")
	seedAskBatchAsks(t, database)
	fence := func(ctx context.Context, tx pgx.Tx) error { return lockBlockIndexRow(ctx, tx, document.artifactID) }
	asks := func(ctx context.Context, tx pgx.Tx) error {
		return lockOwedAsks(ctx, tx, []string{coreAskID, acmeAskID})
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a document's block index row (lockBlockIndexRow)", Hold: fence, Wait: fence},
		{Name: "the asks a batch still owes (lockOwedAsks)", Hold: asks, Wait: asks},
	})
}

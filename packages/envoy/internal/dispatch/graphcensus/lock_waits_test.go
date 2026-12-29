package graphcensus

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// Each row lock the backfill's batches take waits for its holder past the role's default
// statement_timeout and gives its transaction back the bound in force before
// (store.ExecLockWait): a block-index pass or a settlement of the document ahead holds its
// document_block_versions row, and an answer of the ask ahead its asks row, through its whole
// transaction (storetest.RequireLockWaitsPastTheRolesDefault). The document is one of an issue at
// version 1, which gives it its document_block_versions row, and the asks are two open asks that
// name no node.
//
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

package docs

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each lock a writer of a document takes waits for its holder past the role's default
// statement_timeout and gives its transaction back the bound in force before (a row's lock through
// store.WriteBatch.QueueLockWait, an advisory lock as every take of the registry that waits,
// advisorystore's lockwait.go, and the owner lock's own, lockArtifactOwner through
// store.LockOwnerAndRead): a settlement, a live write, an upload or a block-index pass ahead holds
// it through its whole transaction (storetest.RequireLockWaitsPastTheRolesDefault). The revision
// fence's row is the document_block_versions row the document's first version gave it.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheDocumentWritersLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	room := func(ctx context.Context, tx pgx.Tx) error { return lockDocumentRoom(ctx, tx, artifactID) }
	owner := func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := lockArtifactOwner(ctx, tx, artifactID)
		return err
	}
	projectArtifacts := func(ctx context.Context, tx pgx.Tx) error { return LockProjectArtifacts(ctx, tx, "WAIT") }
	copies := func(ctx context.Context, tx pgx.Tx) error {
		return lockProjectCopies(ctx, tx, artifactOwner{Project: "WAIT"})
	}
	queue := func(ctx context.Context, tx pgx.Tx) error { return lockConditionalEditQueue(ctx, tx, artifactID) }
	fence := func(ctx context.Context, tx pgx.Tx) error { return lockSettlementFence(ctx, tx, artifactID) }
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a document's room (lockDocumentRoom)", Hold: room, Wait: room},
		{Name: "a document's owner (lockArtifactOwner)", Hold: owner, Wait: owner},
		{Name: "a project's documents (LockProjectArtifacts)", Hold: projectArtifacts, Wait: projectArtifacts},
		{Name: "a project's copied asks (lockProjectCopies)", Hold: copies, Wait: copies},
		{Name: "a document's conditional edit queue (lockConditionalEditQueue)", Hold: queue, Wait: queue},
		{Name: "a document's revision fence (lockSettlementFence)", Hold: fence, Wait: fence},
	})
}

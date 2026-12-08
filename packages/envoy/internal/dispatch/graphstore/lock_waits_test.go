package graphstore

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The scope fill's lock of the nodes whose scope it fills (FillScopes, lockScopeNodes) waits for
// its holder past the role's default statement_timeout and gives its transaction back the bound
// in force before (store.WriteBatch.QueueLockWait): a writer of the node ahead holds its row
// through its whole transaction (storetest.RequireLockWaitsPastTheRolesDefault). The node is one
// issue node the test writes first.
func TestTheScopeFillsLockWaitsPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
	ctx := context.Background()
	database := storetest.Open(t)
	node := IssueNode("WAIT-1", "WAIT", model.Actor{Kind: "user", ID: "alice"}, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	writeNode(t, ctx, database, node)
	nodes := func(ctx context.Context, tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			lockScopeNodes(b, []string{node.Kind}, []string{node.ID})
			return nil
		})
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "the nodes whose scope the fill fills (lockScopeNodes)", Hold: nodes, Wait: nodes},
	})
}

// The locks the writers of the reasoning nodes take wait for their holder past the role's
// default statement_timeout and give their transaction back the bound in force before
// (storetest.RequireLockWaitsPastTheRolesDefault): a node's row (takeNodeRow, the lock of a run's
// interaction node, LockInteraction, and of the node a retarget moves a pointer of, planRetarget),
// which a frame, the sweep or a retarget of the node ahead holds through its whole transaction;
// a lens kind's transaction lock (lockLensKind), which an add of that kind ahead holds; and the
// rows of the lenses whose kind a write states (queueLensLock), which a writer of the lens ahead
// holds. The node is one issue node the test writes first, and the lens one row the test inserts,
// since the lock reads no more of it than its key.
func TestTheNodeAndLensLocksWaitPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
	ctx := context.Background()
	database := storetest.Open(t)
	node := IssueNode("WAIT-2", "WAIT", model.Actor{Kind: "user", ID: "alice"}, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	writeNode(t, ctx, database, node)
	const lens = "00000000-0000-4000-8000-0000000017a1"
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ($1, $2, $1, 'project', 'live', '{}', now(), '{"kind": "user", "id": "alice"}', 0)`, KindLens, lens); err != nil {
		t.Fatalf("seed the lens's node row: %v", err)
	}
	nodeRow := func(ctx context.Context, tx pgx.Tx) error {
		locked, err := takeNodeRow(ctx, tx, node.Kind, node.ID)
		if err == nil && !locked {
			t.Errorf("takeNodeRow took no row of node %s/%s, which the store holds", node.Kind, node.ID)
		}
		return err
	}
	lensKind := func(ctx context.Context, tx pgx.Tx) error { return lockLensKind(ctx, tx, "wait-kind") }
	lenses := func(ctx context.Context, tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			queueLensLock(b, "lock the lens", []string{lens})
			return nil
		})
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a node's row (takeNodeRow)", Hold: nodeRow, Wait: nodeRow},
		{Name: "a lens kind (lockLensKind)", Hold: lensKind, Wait: lensKind},
		{Name: "the lenses whose kind a write states (queueLensLock)", Hold: lenses, Wait: lenses},
	})
}

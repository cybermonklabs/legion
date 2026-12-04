package graphstore

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The scope fill's lock of the nodes whose scope it fills (FillScopes, lockScopeNodes) waits for
// its holder past the role's default statement_timeout and gives its transaction back the bound
// in force before (store.ExecLockWait): a writer of the node ahead holds its row through its whole
// transaction (storetest.RequireLockWaitsPastTheRolesDefault). The node is one issue node the
// test writes first.
func TestTheScopeFillsLockWaitsPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
	ctx := context.Background()
	database := storetest.Open(t)
	node := IssueNode("WAIT-1", "WAIT", model.Actor{Kind: "user", ID: "alice"}, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	writeNode(t, ctx, database, node)
	nodes := func(ctx context.Context, tx pgx.Tx) error {
		return lockScopeNodes(ctx, tx, []string{node.Kind}, []string{node.ID})
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "the nodes whose scope the fill fills (lockScopeNodes)", Hold: nodes, Wait: nodes},
	})
}

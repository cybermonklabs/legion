package versions_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push a statement past.
func TestThePassWaitsForItsIssuesSlotPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	document := seedDocument(t, database, "ROM", "ROM-1", 1, "slot")
	slot := func(ctx context.Context, tx pgx.Tx) error {
		return versions.TakeIssueSlotForTest(ctx, tx, store.ExecLockWait, document)
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "the search upkeep's slot of a document's issue (takeIssueSlot)", Hold: slot, Wait: slot},
	})
}

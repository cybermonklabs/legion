package projectowners

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
)

// TestMovedWritesKeepTheirChecks changes the state each moved write of the boot's owner fill
// checks while the write waits for its lock outside its transaction, and requires the answer the
// changed state calls for (storetest.RunCheckCase).
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	t.Run("store/S10", func(t *testing.T) {
		db, c := ownerFillCheck(t)
		storetest.RunCheckCase(t, db, c)
	})
}

// ownerFillCheck: the boot's grant of project LOST, which has no owner, to the fallback waits for
// the project's owner lock, whose holder, another grant, gives LOST to first@example.com meanwhile.
// The grant reads the owner again under the lock and writes nothing.
func ownerFillCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := ownerlessStore(t)
	if _, err := db.Pool.Exec(context.Background(), `insert into people (email, member_kind) values ('first@example.com', 'full')`); err != nil {
		t.Fatalf("seed the other grant's owner: %v", err)
	}
	return db, storetest.CheckCase{
		Row:  "store/S10",
		Form: "BeginHolding",
		Lock: heldOwnerlessProject,
		Write: func(ctx context.Context) string {
			err := EnsureProjectOwners(poolguard.WithTransactionTracking(ctx), db.Pool, ownerFallback, giveOwnerless)
			var owner string
			if readErr := db.Pool.QueryRow(ctx, `select coalesce(owner, '') from projects where key = $1`, heldOwnerless).Scan(&owner); readErr != nil {
				return fmt.Sprintf("err=%s owner=%s", storetest.CheckErr(err), storetest.CheckErr(readErr))
			}
			return fmt.Sprintf("err=%s owner=%s", storetest.CheckErr(err), owner)
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update projects set owner = 'first@example.com' where key = $1`, heldOwnerless)
			return err
		},
		Want: "err=nil owner=first@example.com",
	}
}

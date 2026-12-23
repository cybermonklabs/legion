package graphstore

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMovedWritesKeepTheirChecks changes the state each moved write of the package checks while
// the write waits for its lock outside its transaction, and requires the answer the changed state
// calls for (storetest.RunCheckCase).
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	t.Run("docs/23", func(t *testing.T) {
		db, c := lensKindAddCheck(t)
		storetest.RunCheckCase(t, db, c)
	})
}

// lensKindAddCheck: lens-kind-add's write of a kind, holding the kind's id lock before its
// transaction begins as the command does (cmd/dispatch's addLensKind), waits for that lock, whose
// holder, another add of the same id, adds the kind meanwhile. AddLensKind reads the id under the
// lock, finds it held, and adds nothing.
func lensKindAddCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := storetest.Open(t)
	kind := LensKind{ID: "checked-kind", Words: "a kind two adds name", Source: "The source each add names", Reference: "its reference"}
	key := LensKindKey(kind.ID)
	return db, storetest.CheckCase{
		Row:  "docs/23",
		Form: "BeginHolding",
		Lock: storetest.HeldKey(key),
		Write: func(ctx context.Context) string {
			err := func() error {
				tx, err := db.Pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldKeys(key))
				if err != nil {
					return err
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				if _, err := AddLensKind(ctx, tx, kind, time.Now().UTC()); err != nil {
					return err
				}
				return tx.Commit(ctx)
			}()
			answer := storetest.CheckErr(err)
			if errors.Is(err, ErrLensKindHeld) {
				answer = "held"
			}
			var kinds int
			if readErr := db.Pool.QueryRow(ctx, `select count(*) from graph_nodes where kind = $1 and id = $2`, KindLensKind, kind.ID).Scan(&kinds); readErr != nil {
				return fmt.Sprintf("err=%s kinds=%s", answer, storetest.CheckErr(readErr))
			}
			return fmt.Sprintf("err=%s kinds=%d", answer, kinds)
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := AddLensKind(ctx, tx, kind, time.Now().UTC())
			return err
		},
		Want: "err=held kinds=1",
	}
}

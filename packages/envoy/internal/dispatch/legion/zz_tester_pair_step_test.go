package legion

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestZZTesterPairTheFenceHoldsOnTheRequestPool(t *testing.T) {
	t.Parallel()
	database := fenceRig(t)
	requests := storetest.Request(t, database).Pool
	viewed := store.WithViewer(context.Background(), store.Viewer{Open: true})
	raised, err := RaiseFence(viewed, requests, "FENCEA", 2, "legion-daemon:FENCEA", RaiseHooks{})
	t.Logf("OBS a raise through the request pool: raised %v, epoch %d, %v", raised.Raised, raised.Fence.Epoch, err)
	if err != nil || !raised.Raised || readFence(t, database, "FENCEA").Epoch != 2 {
		t.Errorf("a raise through the request pool answered %+v, %v; want the fence raised to 2", raised, err)
		mustRaise(t, database, "FENCEA", 2)
	}
	for n, row := range []struct {
		name    string
		epoch   int64
		refused bool
	}{
		{"below the fence", 1, true},
		{"with no epoch", 0, true},
		{"at the fence", 2, false},
	} {
		ctx := store.WithFenceStep(viewed, TransactionStep("FENCEA", row.epoch, nil, nil))
		var role string
		err := pgx.BeginFunc(ctx, requests, func(tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `insert into fence_writes (n) values ($1)`, n)
			return err
		})
		var stored int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from fence_writes where n = $1`, n).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		t.Logf("OBS a write %s as %s: %v; stored %d", row.name, role, err, stored)
		if role != store.RequestRole {
			t.Errorf("the write %s ran as %s, want %s, so this shows nothing of the request pool", row.name, role, store.RequestRole)
		}
		if row.refused && (!errors.As(err, new(*StaleEpochError)) || !errors.As(err, new(*store.BeforeCommitError)) || stored != 0) {
			t.Errorf("the write %s answered %v and stored %d rows, want the fence's refusal and none", row.name, err, stored)
		}
		if !row.refused && (err != nil || stored != 1) {
			t.Errorf("the write %s answered %v and stored %d rows, want it stored", row.name, err, stored)
		}
	}
}

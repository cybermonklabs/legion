package processes

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMovedWritesKeepTheirChecks changes the state each moved write of the server process registry
// checks while the write waits for the registry's lock outside its transaction, and requires the
// answer the changed state calls for (storetest.RunCheckCase).
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	for _, check := range []struct {
		row  string
		make func(t *testing.T) (*store.Store, storetest.CheckCase)
	}{
		{"store/PR1", registerCheck},
		{"store/PR2", renewCheck},
		{"store/PR3", pruneCheck},
	} {
		t.Run(check.row, func(t *testing.T) {
			database, c := check.make(t)
			storetest.RunCheckCase(t, database, c)
		})
	}
}

// processRows answers how many registry rows id has, as a case's answer names it.
func processRows(ctx context.Context, database *store.Store, id string) string {
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from server_processes where instance = $1::uuid`, id).Scan(&rows); err != nil {
		return "rows=" + storetest.CheckErr(err)
	}
	return fmt.Sprintf("rows=%d", rows)
}

// registerCheck: an admission of a process holding K0 waits for the registry's lock, whose holder
// registers a live process signing with a key K0's process does not hold meanwhile. The admission
// reads the live processes under the lock and refuses itself.
func registerCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	database := storetest.Open(t)
	instance := instanceHolding(t, "c1", "K0", nil)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into dashboard_builds (build, entry, owner_lock_protocol) values ($1, '', $2)`,
		instance.DashboardBuild, store.OwnerLockProtocol); err != nil {
		t.Fatalf("publish test build %s: %v", instance.DashboardBuild, err)
	}
	id := uuid.NewString()
	return database, storetest.CheckCase{
		Row:  "store/PR1",
		Form: "BeginHolding",
		Lock: heldRegistry,
		Write: func(ctx context.Context) string {
			refusal, err := tryRegister(ctx, database.Pool, id, instance, nil)
			refused := fmt.Sprint(refusal)
			if errors.Is(refusal, ErrKeySetMismatch) {
				refused = "key-set-mismatch"
			}
			return fmt.Sprintf("refusal=%s err=%s %s", refused, storetest.CheckErr(err), processRows(ctx, database, id))
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				insert into server_processes (instance, signing_keys, owner_lock_protocol)
				values (gen_random_uuid(), '{unshared-key}', $1)`, store.OwnerLockProtocol)
			return err
		},
		Want: "refusal=key-set-mismatch err=nil rows=0",
	}
}

// renewCheck: a heartbeat's renew waits for the registry's lock, whose holder finds the process's
// heartbeat lapsed meanwhile. The renew reads the heartbeat under the lock and admits the process
// again rather than stamp a row that no longer counts as live.
func renewCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	database := storetest.Open(t)
	registration := stoppedHeartbeat(t, database)
	return database, storetest.CheckCase{
		Row:  "store/PR2",
		Form: "BeginHolding",
		Lock: heldRegistry,
		Write: func(ctx context.Context) string {
			refusal, err := registration.renew(ctx)
			var fresh bool
			if readErr := database.Pool.QueryRow(ctx, `select clock_timestamp() - heartbeat_at < interval '1 second' from server_processes where instance = $1::uuid`, registration.ID).Scan(&fresh); readErr != nil {
				return fmt.Sprintf("refusal=%v err=%s fresh=%s", refusal, storetest.CheckErr(err), storetest.CheckErr(readErr))
			}
			return fmt.Sprintf("refusal=%v err=%s fresh=%t", refusal, storetest.CheckErr(err), fresh)
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update server_processes set heartbeat_at = now() - interval '1 hour' where instance = $1::uuid`, registration.ID)
			return err
		},
		Want: "refusal=<nil> err=nil fresh=true",
	}
}

// pruneCheck: a prune pass, as RunPrune runs it, waits for the registry's lock, whose holder, a
// heartbeat, renews the stale process meanwhile. The prune's statement reads the heartbeat under
// the lock and deletes nothing.
func pruneCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	database := storetest.Open(t)
	stale := stoppedHeartbeat(t, database)
	ageHeartbeat(t, database, stale.ID, PruneAge+time.Minute)
	return database, storetest.CheckCase{
		Row:  "store/PR3",
		Form: "RunHolding",
		Lock: heldRegistry,
		Write: func(ctx context.Context) string {
			var pruned int64
			err := database.Pool.RunHolding(ctx, pgx.TxOptions{}, []store.HoldStep{store.HoldKeys(registryKey)}, func(tx pgx.Tx) error {
				var err error
				pruned, err = prune(ctx, tx)
				return err
			})
			return fmt.Sprintf("err=%s pruned=%d %s", storetest.CheckErr(err), pruned, processRows(ctx, database, stale.ID))
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update server_processes set heartbeat_at = now() where instance = $1::uuid`, stale.ID)
			return err
		},
		Want: "err=nil pruned=0 rows=1",
	}
}

package dashboard

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMovedWritesKeepTheirChecks changes the state each moved write of the dashboard checks while
// the write waits for its lock outside its transaction, and requires the answer the changed state
// calls for (storetest.RunCheckCase).
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	for _, check := range []struct {
		row  string
		make func(t *testing.T) (*store.Store, storetest.CheckCase)
	}{
		{"store/D1", publishCheck},
		{"store/D2", pruneCheck},
	} {
		t.Run(check.row, func(t *testing.T) {
			database, c := check.make(t)
			storetest.RunCheckCase(t, database, c)
		})
	}
}

// publishCheck: a publish waits for the dashboard assets' lock, which a prune of an earlier build
// holds, and a prune of this build queues behind the publish's wait. The publish finds
// assets/shared-0.js stored with its own bytes, which no build links, links it rather than writes
// it, and holds the lock from that check to its link: the prune behind it deletes the asset only
// once the publish has linked it, which it then no longer does.
func publishCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	database := storetest.Open(t)
	pool := database.Pool
	shared := []byte("shared")
	unlinked := publishNumbered(t, pool, 0, time.Hour, shared)
	if _, err := pool.Exec(context.Background(), `delete from dashboard_builds where build = $1`, unlinked.Build); err != nil {
		t.Fatalf("leave build %s's assets stored and unlinked: %v", unlinked.Build, err)
	}
	entry := "/assets/index-n1.js"
	dist := writeDist(t, map[string][]byte{
		"index.html":           page(entry, "1"),
		"assets/index-n1.js":   []byte("console.log(1)"),
		"assets/shared-0.js":   shared,
		"assets/own-1.js":      []byte("export default 1"),
		"source-maps/own-1.js": []byte("{}"),
	})
	return database, storetest.CheckCase{
		Row:  "store/D1",
		Form: "holdLock",
		Lock: storetest.HeldWaitLock{
			Take: func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, pruneAssetsKey.Xact, pruneAssetsKey.Args...)
				return err
			},
			Statement: lockShared,
		},
		Write: func(ctx context.Context) string {
			published, err := Publish(ctx, pool, dist)
			return fmt.Sprintf("err=%s written=%d", storetest.CheckErr(err), published.Written)
		},
		Contend: func(ctx context.Context) error {
			_, err := Prune(ctx, pool)
			return err
		},
		Want: "err=nil written=3",
	}
}

// pruneCheck: a prune waits for the server process registry's lock, whose holder registers a
// process serving an old build meanwhile. The prune reads the live builds under the lock and keeps
// that build.
func pruneCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	database := storetest.Open(t)
	pool := database.Pool
	old := publishNumbered(t, pool, 0, 24*time.Hour, []byte("shared"))
	if _, err := pool.Exec(context.Background(), `
		insert into dashboard_builds (build, entry, owner_lock_protocol)
		select 'filler-' || n, '', $2 from generate_series(1, $1) n`, KeepNewest, store.OwnerLockProtocol); err != nil {
		t.Fatal(err)
	}
	return database, storetest.CheckCase{
		Row:  "store/D2",
		Form: "BeginHolding",
		Lock: storetest.HeldWaitLock{
			Take:      func(ctx context.Context, tx pgx.Tx) error { return processes.LockRegistry(ctx, tx) },
			Statement: processes.RegistryKey().Session,
		},
		Write: func(ctx context.Context) string {
			pruned, err := Prune(ctx, pool)
			var kept int
			if readErr := pool.QueryRow(ctx, `select count(*) from dashboard_builds where build = $1`, old.Build).Scan(&kept); readErr != nil {
				return fmt.Sprintf("err=%s builds=%d kept=%s", storetest.CheckErr(err), pruned.Builds, storetest.CheckErr(readErr))
			}
			return fmt.Sprintf("err=%s builds=%d kept=%d", storetest.CheckErr(err), pruned.Builds, kept)
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				insert into server_processes (instance, dashboard_build, signing_keys, owner_lock_protocol)
				values (gen_random_uuid(), $1, '{shared-key}', $2)`, old.Build, store.OwnerLockProtocol)
			return err
		},
		Want: "err=nil builds=0 kept=1",
	}
}

package dashboard

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAPruneWaitsForTheRegistryOutsideItsTransaction: another session holds the registry's lock,
// as a registration or a heartbeat does, for storetest.HeldWaitSpan once the prune's backend queues
// behind it. Every sample of that backend shows it waiting on the registry hold's statement with
// no transaction older than storetest.HeldWaitTransactionBound, and the wait and the prune's
// delete of the old build run in different virtualtransactions. Once the lock is let go the old
// build is pruned.
//
//nolint:paralleltest // it holds HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over a hold of 5.5 s.
func TestAPruneWaitsForTheRegistryOutsideItsTransaction(t *testing.T) {
	database := storetest.Open(t)
	pool := database.Pool
	old := publishNumbered(t, pool, 0, 24*time.Hour, []byte("shared"))
	if _, err := pool.Exec(context.Background(), `
		insert into dashboard_builds (build, entry, owner_lock_protocol)
		select 'filler-' || n, '', $2 from generate_series(1, $1) n`, KeepNewest, store.OwnerLockProtocol); err != nil {
		t.Fatal(err)
	}
	key := processes.RegistryKey()
	held := storetest.HeldWaitLock{
		Take:      func(ctx context.Context, tx pgx.Tx) error { return processes.LockRegistry(ctx, tx) },
		Statement: key.Session,
	}.Writing("dashboard_builds")
	pruneErr, samples := storetest.HoldPastTries(t, database, 0, held, func() error {
		_, err := Prune(context.Background(), pool)
		return err
	})
	samples.RequireOutside(t, held.Statement)
	if pruneErr != nil {
		t.Fatalf("prune once the lock was let go: %v", pruneErr)
	}
	if n := count(t, pool, `select count(*) from dashboard_builds where build = $1`, old.Build); n != 0 {
		t.Fatalf("the prune kept the old build %s, which no live process names", old.Build)
	}
}

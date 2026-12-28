package processes

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// FenceProtocol is the Legion fence protocol this build registers in server_process_fence_protocols
// (migration 20261202165325_legion_fences; admit): 1, a build that checks the Legion fence of each
// daemon write (legion.TransactionStep). A process with no row there at 1 is of a build before this
// one, which registers no fence protocol and writes a deposed daemon's writes unchecked: a raise to
// a higher epoch answers 503 FENCE_NOT_CHECKED while one is in the registry (EarlierFenceBuilds),
// and the database refuses its insert into server_processes once a fence stands (the trigger of
// migration 20261208055908).
const FenceProtocol = 1

const selectEarlierFenceBuilds = `
	select instance::text, commit, heartbeat_at
	from server_processes
	where not exists (select from server_process_fence_protocols f where f.instance = server_processes.instance and f.fence_protocol = $1)
	order by started_at, instance`

// EarlierFenceBuild is a process in the registry whose build does not check the Legion fence.
type EarlierFenceBuild struct {
	ID          string
	Commit      string
	HeartbeatAt time.Time
}

// Build names the build p serves, as Process.Build does.
func (p EarlierFenceBuild) Build() string { return Process{Commit: p.Commit}.Build() }

// EarlierFenceBuilds returns every process of a build before FenceProtocol in the registry: each
// server_processes row with no row in server_process_fence_protocols at FenceProtocol, live or
// lapsed, until it is deregistered or pruned (PruneAge), the oldest first. A lapsed process may
// still serve, its registry's one connection cut while its request pool commits, so a raise of a
// fence counts it until its row is gone (legion.RaiseFence, which reads this through its own
// transaction after the fence's activation lock).
func EarlierFenceBuilds(ctx context.Context, db store.Queryer) ([]EarlierFenceBuild, error) {
	rows, err := db.Query(ctx, selectEarlierFenceBuilds, FenceProtocol)
	if err != nil {
		return nil, fmt.Errorf("read the server processes of a build that does not check the Legion fence: %w", err)
	}
	earlier, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (EarlierFenceBuild, error) {
		var p EarlierFenceBuild
		err := row.Scan(&p.ID, &p.Commit, &p.HeartbeatAt)
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the server processes of a build that does not check the Legion fence: %w", err)
	}
	return earlier, nil
}

// Prune is one pass of RunPrune (pruneStatement), on the shared pool, or a connection or
// transaction its caller holds, and answers how many processes it pruned. A test of another package
// calls it to prune at a moment of its own beside a registration's heartbeat, in a transaction it
// holds open as a barrier where it needs one (api's fence tests of a checking build's registration).
func Prune(ctx context.Context, db store.Queryer) (int64, error) {
	return prune(ctx, db)
}

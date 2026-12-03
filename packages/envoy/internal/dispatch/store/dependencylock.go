package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// DependencyLockProtocol is the protocol this build registers in server_processes and publishes
// in dashboard_builds: 1 is the tree-lock protocol. An earlier build omits the column and reads
// as protocol 0, which takes the project dependency locks and then the deployment dependency lock.
const DependencyLockProtocol = 1

// A heartbeat of an earlier build counts for processes.PruneAge (ten minutes). The arrival mark
// counts for an hour to cover boot between the dashboard publish and registration. The migration
// seeds the mark from a publish within the same hour.
const (
	DependencyLockRowWindow  = 10 * time.Minute
	DependencyLockMarkWindow = time.Hour
)

type afterFirstFleetReadKey struct{}

// EarlierDependencyLockFleet reports whether a dependency write must take the earlier protocol's
// locks. With no earlier build visible it tries the gate shared without waiting. A failed try
// means an arrival holds the gate or is queued for it. After a grant, the second read gets a fresh
// snapshot under READ COMMITTED and sees arrivals that committed before the grant. An arrival
// after the grant cannot commit until tx ends. Call this before any savepoint that may roll back.
func EarlierDependencyLockFleet(ctx context.Context, tx pgx.Tx) (bool, error) {
	earlier, err := readEarlierDependencyLockFleet(ctx, tx)
	if err != nil || earlier {
		return earlier, err
	}
	if hook, ok := ctx.Value(afterFirstFleetReadKey{}).(func()); ok {
		hook()
	}
	granted, err := advisorystore.TryDependencyLockGate().Try(ctx, tx)
	if err != nil {
		return false, fmt.Errorf("try the dependency lock gate: %w", err)
	}
	if !granted {
		return true, nil
	}
	return readEarlierDependencyLockFleet(ctx, tx)
}

func readEarlierDependencyLockFleet(ctx context.Context, tx pgx.Tx) (bool, error) {
	var earlier bool
	if err := tx.QueryRow(ctx, `select public.dependency_lock_fleet_read($1, $2)`,
		DependencyLockRowWindow.Seconds(), DependencyLockMarkWindow.Seconds()).Scan(&earlier); err != nil {
		return false, fmt.Errorf("read the dependency lock fleet: %w", err)
	}
	return earlier, nil
}

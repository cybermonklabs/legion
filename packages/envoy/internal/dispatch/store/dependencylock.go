package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// DependencyLockProtocol is the protocol this build registers in server_processes and publishes
// in dashboard_builds: 1 is the tree-lock protocol. An earlier build omits the column and reads
// as protocol 0, which takes the project dependency locks and then the deployment dependency lock.
const DependencyLockProtocol = 1

// DependencyLockGateNamespace and DependencyLockGateKey name the arrival gate ("DEPG", 0).
// EarlierDependencyLockFleet tries it shared; the arrival triggers take it exclusively. The
// constants also let tests find the gate in pg_locks by the same keys.
//
// Neither this namespace nor DependencyTreeLockNamespace equals another two-key namespace in
// OwnerLockNamespace's list, including Postgres's hashtext of 'dispatch-issue-dependencies'
// (-1186252814) or 'dispatch-issue-dependencies-deployment' (-1286584795).
const (
	DependencyLockGateNamespace int32 = 0x44455047
	DependencyLockGateKey       int32 = 0
)

// DependencyTreeLockNamespace names the tree locks ("TREE"). Their second key is the hashtext of
// the tree root's issue key.
const DependencyTreeLockNamespace int32 = 0x54524545

// A heartbeat of an earlier build counts for processes.PruneAge (ten minutes). The arrival mark
// counts for an hour to cover boot between the dashboard publish and registration. The migration
// seeds the mark from a publish within the same hour. These are variables so tests can shorten
// the windows.
var (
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
	var granted bool
	if err := tx.QueryRow(ctx, `select pg_catalog.pg_try_advisory_xact_lock_shared($1, $2)`,
		DependencyLockGateNamespace, DependencyLockGateKey).Scan(&granted); err != nil {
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

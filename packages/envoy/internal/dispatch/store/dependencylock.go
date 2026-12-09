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
// Migration 20261202050203_dependency_lock_protocol adds dependency_lock_protocol
// integer not null default 0 to both tables with a constant default and no row rewrite.
// Its protocol-0 BEFORE INSERT triggers also run on ON CONFLICT publishes and
// registrations and on readmission of a lapsed row. They take the dependency gate
// (1145393223, 0) exclusively and advance the singleton dependency_lock_earlier_mark,
// seeded from the latest earlier publish within an hour.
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
// The fleet includes a protocol-0 heartbeat within ten minutes or an arrival mark
// within an hour, not merely the registry's ordinary 15-second live window.
// The grant lasts through transaction end and stays outside tree-round savepoints.
// This gate belongs to the dependency protocol, not the separate owner-lock gate.
// A publish waits up to its own deadline, registration waits at most five seconds
// for the gate, and lapsed readmission is also bounded by the heartbeat's two seconds.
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

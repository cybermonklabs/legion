package processes

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// StandInForTest writes instance's row in the registry under a new id, on pool, its heartbeat
// stamped ahead past the database's now(), and answers leave, which deletes that row. It is for
// tests alone, and no production code calls it: a test records with it a process it stands in for
// and does not run, such as a process of another build serving the same database during a roll
// (processestest.StandIn). The row is the one Register writes (writeRow), but no Registration
// holds it: nothing checks its keys against the live processes, no heartbeat beats on it, and
// no lock is taken. Live counts it until the database's now() passes its stamp by LiveWindow,
// whatever the test's own clock does meanwhile. The row carries this build's owner lock protocol
// and Legion state intake (writeRow), so it stands in only for a process of a build that shares
// them, never for an earlier build's process that writes those columns at 0.
func StandInForTest(ctx context.Context, pool *store.Pool, instance Instance, ahead time.Duration) (leave func(context.Context) error, err error) {
	id := uuid.NewString()
	if err := writeRow(ctx, pool, id, instance, ahead); err != nil {
		return nil, fmt.Errorf("write stand-in server process %s: %w", id, err)
	}
	return func(ctx context.Context) error {
		if err := deleteRow(ctx, pool, id); err != nil {
			return fmt.Errorf("delete stand-in server process %s: %w", id, err)
		}
		return nil
	}, nil
}

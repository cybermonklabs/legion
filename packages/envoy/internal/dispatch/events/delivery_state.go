package events

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// SeedDeliveryState commits at most size legacy records below the proven event horizon.
// A later call resumes the stored cursor; false means another bounded pass is needed. A page that met an event another
// transaction holds answers a store.DeliverySeedBusyError.
func SeedDeliveryState(ctx context.Context, database *store.Store, horizon *Horizon, size int) (bool, error) {
	if size <= 0 || size > 1000 {
		return false, fmt.Errorf("seed event delivery state: batch size must be between 1 and 1000")
	}
	var seeded bool
	if err := database.Pool.QueryRow(ctx, `select seeded from event_delivery_rollout where one`).Scan(&seeded); err != nil {
		return false, fmt.Errorf("seed event delivery state: read progress: %w", err)
	}
	if seeded {
		return true, nil
	}
	safe, err := horizon.Safe(ctx)
	if err != nil {
		return false, fmt.Errorf("seed event delivery state: %w", err)
	}
	return database.SeedDeliveryState(ctx, safe, size)
}

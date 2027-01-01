package rolestore

import (
	"context"
	"fmt"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

// HasOtherStores says whether the hub has a store of the role service beside the two that say who serves a
// role. A hub that has one has a role service, whatever became of those two. The login needs the right to ask
// STREAM.INFO of each stream of natsgrant.RoleServiceStores.
func HasOtherStores(ctx context.Context, conn *nats.Conn) (bool, error) {
	for _, stream := range natsgrant.RoleServiceStores() {
		if slices.Contains(groupBuckets[:], stream[len("KV_"):]) {
			continue
		}
		switch _, err := streamInfo(ctx, conn, stream, ""); {
		case err == nil:
			return true, nil
		case !bus.BucketMissing(err):
			return false, fmt.Errorf("ask whether the hub has a role service: %w", err)
		}
	}
	return false, nil
}

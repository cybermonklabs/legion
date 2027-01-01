package rolestore

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// HasOtherStores says whether the hub has a store of the role service beside the two that say who serves a
// role. A hub that has one has a role service, whatever became of those two. The login needs the right to ask
// STREAM.INFO of each stream of natsgrant.RoleServiceStores.
func HasOtherStores(ctx context.Context, conn *nats.Conn) (bool, error) {
	others := slices.DeleteFunc(slices.Clone(natsgrant.RoleServiceStores()), func(stream string) bool {
		return slices.Contains(groupBuckets[:], stream[len("KV_"):])
	})
	var asked sync.WaitGroup
	said := make([]error, len(others))
	for i, stream := range others {
		asked.Go(func() {
			_, err := askStreamInfo(ctx, conn, stream, "")
			// A hub without a role service has none of these streams, and each listener asks it every few seconds.
			if !bus.BucketMissing(err) {
				eventline.APIError("HasOtherStores", "STREAM.INFO", err)
			}
			said[i] = err
		})
	}
	asked.Wait()
	if slices.Contains(said, nil) {
		return true, nil
	}
	if i := slices.IndexFunc(said, func(err error) bool { return !bus.BucketMissing(err) }); i >= 0 {
		return false, fmt.Errorf("ask whether the hub has a role service: %w", said[i])
	}
	return false, nil
}

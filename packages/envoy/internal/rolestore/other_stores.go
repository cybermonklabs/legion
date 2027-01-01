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

func askForStores(ctx context.Context, conn *nats.Conn, streams []string) []error {
	var asked sync.WaitGroup
	said := make([]error, len(streams))
	for i, stream := range streams {
		asked.Go(func() {
			_, err := askStreamInfo(ctx, conn, stream, "")
			// A hub without a role service has none of these streams, and each listener asks it every few seconds.
			if !bus.BucketMissing(err) {
				eventline.APIError("askForStores", "STREAM.INFO", err)
			}
			said[i] = err
		})
	}
	asked.Wait()
	return said
}

// HasOtherStores says whether the hub has a store of the role service beside the two that say who serves a
// role. A hub that has one has a role service, whatever became of those two. Where nobody can say, the error is Silent
// only if no stream gave any other answer than that it is missing. The login needs the right to ask STREAM.INFO of each
// stream of natsgrant.RoleServiceStores.
func HasOtherStores(ctx context.Context, conn *nats.Conn) (bool, error) {
	said := askForStores(ctx, conn, slices.DeleteFunc(slices.Clone(natsgrant.RoleServiceStores()), func(stream string) bool {
		return slices.Contains(groupBuckets[:], stream[len("KV_"):])
	}))
	if slices.Contains(said, nil) {
		return true, nil
	}
	unclear := slices.DeleteFunc(said, bus.BucketMissing)
	if len(unclear) == 0 {
		return false, nil
	}
	answer := slices.IndexFunc(unclear, func(err error) bool { return !Silent(err) })
	return false, fmt.Errorf("ask whether the hub has a role service: %w", unclear[max(0, answer)])
}

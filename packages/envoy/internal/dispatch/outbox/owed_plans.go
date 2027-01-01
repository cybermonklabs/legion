package outbox

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func memoizedPlanDependents(read func(context.Context, store.Queryer, []string) (map[string][]string, error)) func(context.Context, store.Queryer, []string) (map[string][]string, error) {
	cached := map[string][]string{}
	return func(ctx context.Context, q store.Queryer, sources []string) (map[string][]string, error) {
		found := make(map[string][]string, len(sources))
		var missing []string
		for _, source := range sources {
			if _, seen := found[source]; seen {
				continue
			}
			issues, known := cached[source]
			if !known {
				missing = append(missing, source)
			}
			found[source] = issues
		}
		if len(missing) == 0 {
			return found, nil
		}
		answered, err := read(ctx, q, missing)
		if err != nil {
			return nil, err
		}
		for _, source := range missing {
			cached[source], found[source] = answered[source], answered[source]
		}
		return found, nil
	}
}

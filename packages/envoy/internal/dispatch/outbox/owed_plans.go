package outbox

import (
	"context"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type owedPlanRead struct {
	done   chan struct{}
	issues []string
	err    error
}

func memoizedPlanDependents(read func(context.Context, store.Queryer, []string) (map[string][]string, error)) func(context.Context, store.Queryer, []string) (map[string][]string, error) {
	var mu sync.Mutex
	cached := map[string]*owedPlanRead{}
	return func(ctx context.Context, q store.Queryer, sources []string) (map[string][]string, error) {
		var missing []string
		entries := make(map[string]*owedPlanRead, len(sources))
		mu.Lock()
		for _, source := range sources {
			entry := cached[source]
			if entry == nil {
				entry = &owedPlanRead{done: make(chan struct{})}
				cached[source] = entry
				missing = append(missing, source)
			}
			entries[source] = entry
		}
		mu.Unlock()
		if len(missing) > 0 {
			found, err := read(ctx, q, missing)
			mu.Lock()
			for _, source := range missing {
				entry := cached[source]
				entry.issues, entry.err = found[source], err
				close(entry.done)
			}
			mu.Unlock()
		}
		found := make(map[string][]string, len(entries))
		for source, entry := range entries {
			select {
			case <-entry.done:
				if entry.err != nil {
					return nil, entry.err
				}
				found[source] = entry.issues
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return found, nil
	}
}

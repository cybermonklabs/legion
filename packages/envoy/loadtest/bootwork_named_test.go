package main

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/bootwork"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func requireBootWorkSettled(t *testing.T, ctx context.Context, q store.Queryer, names ...string) {
	t.Helper()
	for _, name := range names {
		work, ok := bootWorkNamed(name)
		if !ok {
			t.Fatalf("no Work of bootwork.Works is named %s", name)
		}
		if n, err := work.Owed(ctx, q); err != nil || n != 0 {
			t.Errorf("the database owes %s (%d, %v), which seed-finish waits for", name, n, err)
		}
	}
}

func bootWorkNamed(name string) (bootwork.Work, bool) {
	for _, work := range bootwork.Works {
		if work.Name == name {
			return work, true
		}
	}
	return bootwork.Work{}, false
}

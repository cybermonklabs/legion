//go:build testhooks

package store_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

func init() { store.ActivateSearchUpkeepForTest = activateSearchUpkeep }

func activateSearchUpkeep(t *testing.T, database *store.Store) {
	t.Helper()
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.ForAll(upkeep.LeaseCallers()...)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		upkeep.Run(ctx, upkeep.Config{Leases: leases})
	}()
	defer func() {
		stop()
		testwait.Receive(t, "the search upkeep worker to stop", done)
	}()
	testwait.Until(t, "the search upkeep worker to activate", func() (upkeep.Gate, bool) {
		gate, err := upkeep.ReadGate(t.Context(), database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		return gate, gate.On
	})
}

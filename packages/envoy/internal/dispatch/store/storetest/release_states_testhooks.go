//go:build testhooks

package storetest

import (
	"context"
	"log/slog"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// AsFilled runs the key fill to its end and turns row security on.
func AsFilled(t testing.TB, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	changeState(t, database, `update public.key_fill_control set paused = false`)
	if err := database.FillKeys(ctx, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("run the key fill to its end: %v", err)
	}
	var tables, open int
	if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (where done_at is null) from public.key_fills`).Scan(&tables, &open); err != nil {
		t.Fatalf("read how far the key fill has got: %v", err)
	}
	if tables == 0 || open != 0 {
		t.Fatalf("the key fill has %d of its %d tables left, want none", open, tables)
	}
	TurnRowSecurityOn(t, database)
}

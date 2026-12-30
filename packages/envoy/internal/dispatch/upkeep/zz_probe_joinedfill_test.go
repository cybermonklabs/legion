package upkeep_test

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func init() {
	joinedFill = func(ctx context.Context, database *store.Store) (string, error) {
		if _, err := database.Pool.Exec(ctx, `delete from key_fills`); err != nil {
			return "start again", err
		}
		return "whole fill", database.FillKeys(ctx, slog.New(slog.DiscardHandler))
	}
}

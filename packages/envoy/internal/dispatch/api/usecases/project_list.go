package usecases

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/projects"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (h projectHandlers) list(ctx context.Context, in *projects.ListInput) (*projects.ListAnswer, error) {
	var page []projects.ProjectV2
	var total int
	err := h.server().StoreOf(ctx).Pool.InSnapshot(ctx, func(tx pgx.Tx) (err error) {
		page, total, err = apiaccess.ListProjects(ctx, tx, in.Limit, in.Offset, slices.Contains(in.Include, "default_assignee"))
		return err
	})
	if err != nil {
		return nil, err
	}
	return &projects.ListAnswer{Body: routing.NewPage(page, total, in.Query())}, nil
}

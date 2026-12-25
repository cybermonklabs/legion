package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func skillScenariosAnchorBlock(ctx context.Context, s *server, anchor *model.Anchor) (model.AnchorPosition, error) {
	return s.anchorBlock(ctx, anchor)
}

package api

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func skillScenariosAnchorBlock(ctx context.Context, s *server, anchor *model.Anchor) (model.AnchorPosition, error) {
	position, ended := s.anchorBlock(ctx, anchor)
	if ended {
		return model.AnchorPosition{}, fmt.Errorf("anchorBlock's read ended: %w", ctx.Err())
	}
	return position, nil
}

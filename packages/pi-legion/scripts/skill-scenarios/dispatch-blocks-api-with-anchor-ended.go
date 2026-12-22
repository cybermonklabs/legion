// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the
// anchor-position glue, the form for a commit whose api package declares
// anchorBlock(ctx context.Context, anchor *model.Anchor) (position model.AnchorPosition, ended bool),
// which says by ended alone that the read failed once ctx had ended and leaves the error to its
// caller. dispatch-blocks-glue.ts anchorPositionGlue selects this form from that declaration, and
// dispatch-blocks.ts buildDispatchBlocks adds it to the api package (`go build -overlay`);
// dispatch-blocks-api-with-anchor-error.go is the other form. It answers that end as an error that
// wraps ctx's own, as the other form's commits answer it, so SkillScenariosAnchorPosition answers
// alike at either commit.

package api

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// skillScenariosAnchorBlock is anchorBlock's answer for anchor from s under ctx, or, where the
// read failed once ctx had ended, no position and an error naming that end.
func skillScenariosAnchorBlock(ctx context.Context, s *server, anchor *model.Anchor) (model.AnchorPosition, error) {
	position, ended := s.anchorBlock(ctx, anchor)
	if ended {
		return model.AnchorPosition{}, fmt.Errorf("anchorBlock's read ended: %w", ctx.Err())
	}
	return position, nil
}

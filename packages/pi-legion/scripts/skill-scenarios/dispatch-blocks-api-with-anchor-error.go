// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the
// anchor-position glue, through which dispatch-blocks-api.go's SkillScenariosAnchorPosition
// places an anchor's block as a single comment read places it, the form for a commit whose api
// package declares
// anchorBlock(ctx context.Context, anchor *model.Anchor) (model.AnchorPosition, error).
// dispatch-blocks-glue.ts anchorPositionGlue selects this form from that declaration, and
// dispatch-blocks.ts buildDispatchBlocks adds it to the api package (`go build -overlay`);
// dispatch-blocks-api-with-anchor-ended.go is the other form. It holds the call of Dispatch's own
// step alone.

package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// skillScenariosAnchorBlock is anchorBlock's answer for anchor from s under ctx, and its error,
// ctx's own where the read failed once ctx had ended.
func skillScenariosAnchorBlock(ctx context.Context, s *server, anchor *model.Anchor) (model.AnchorPosition, error) {
	return s.anchorBlock(ctx, anchor)
}

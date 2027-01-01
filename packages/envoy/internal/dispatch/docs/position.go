package docs

import (
	"context"
	"errors"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

// RefusalCode is the code of a refusal that says a document cannot be read, and false for any other
// error.
func RefusalCode(err error) (apicode.Code, bool) {
	switch {
	case errors.Is(err, ErrServiceUnavailable):
		return apicode.DocServiceUnavailable, true
	case errors.Is(err, ErrDocumentUnloadable):
		return apicode.DocumentUnloadable, true
	case errors.Is(err, ErrDocNewerContent):
		return apicode.DocNewerContent, true
	case errors.Is(err, ErrDocSchema):
		return apicode.DocSchema, true
	}
	return apicode.InternalError, false
}

// PositionOf reads where in its document the block of an anchor stands now. A document that cannot
// be read gives the code in place of the position, since the post that holds the anchor reads
// without it. A read at a past time has no position, and leaves it out of the answer at place;
// undated says that no record dates the anchor's block there.
func PositionOf(ctx context.Context, documents API, anchor *model.Anchor, place string, undated bool) (model.AnchorPosition, error) {
	namesBlock := anchor != nil && anchor.BlockID != nil && *anchor.BlockID != ""
	if _, atCut := asof.CutFrom(ctx); atCut {
		if undated || namesBlock {
			asof.LeaveOut(ctx, place+"/anchor_block")
		}
		return model.AnchorPosition{}, nil
	}
	if !namesBlock {
		return model.AnchorPosition{}, nil
	}
	path, err := documents.BlockPath(WithoutRecoveryWait(ctx), anchor.ArtifactID, *anchor.BlockID)
	if err == nil {
		return model.AnchorPosition{AnchorBlock: &path}, nil
	}
	if ctx.Err() != nil {
		return model.AnchorPosition{}, ctx.Err()
	}
	code, refused := RefusalCode(err)
	if code != apicode.DocServiceUnavailable && errors.Is(err, pmdoc.ErrTargetNotFound) {
		return model.AnchorPosition{}, nil
	}
	if !refused {
		code = apicode.InternalError
	}
	slog.Warn("dispatch: answer a comment or ask read without its anchor's block position",
		"artifact", anchor.ArtifactID, "block", *anchor.BlockID, "anchor_block_error", code.V1Name(), "error", LoggedError(err))
	return model.AnchorPosition{AnchorBlockError: code.V1Name()}, nil
}

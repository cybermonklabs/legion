package docs

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// LostOptionWords is why options cannot replace those of the block blockID in markdown, a stored document
// (ErrAskBlockUnrepresentable). Where codec gave no answer, it is that error (doctext.ErrNoAnswer).
func LostOptionWords(ctx context.Context, codec doctext.Codec, markdown, blockID string, options []model.AskOption) error {
	tree, _, err := doctext.ReadStored(ctx, codec, markdown, nil)
	if err != nil {
		return fmt.Errorf("parse the document: %w", err)
	}
	block, _, err := askBlockToEdit(tree, blockID)
	if err != nil {
		return err
	}
	edited, err := editAsk(ctx, codec, block, AskBlockEdit{Options: &options})
	if err != nil {
		return err
	}
	return edited.refuseLostOptionWords(ctx)
}

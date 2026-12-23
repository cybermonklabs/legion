package docs

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func LostOptionWords(markdown, blockID string, options []model.AskOption) error {
	// The document is read as a document: a code language it holds may be written in character
	// references that only the document readers decode (pmdoc.ParseRendering).
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		return fmt.Errorf("parse the document: %w", err)
	}
	block, _, err := askBlockToEdit(tree, blockID)
	if err != nil {
		return err
	}
	return refuseLostOptionWords(block, AskBlockEdit{Options: &options})
}

package docs

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func LostOptionWords(markdown, blockID string, options []model.AskOption) error {
	schema := pmdoc.CurrentSchemaContext()
	tree, err := schema.Parse(markdown)
	if err != nil {
		return fmt.Errorf("parse the document: %w", err)
	}
	block, _, err := askBlockToEdit(schema, tree, blockID)
	if err != nil {
		return err
	}
	return refuseLostOptionWords(block, AskBlockEdit{Options: &options})
}

package docs

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func validateWrittenAskBlocks(schema pmdoc.SchemaContext, tree *pmdoc.Node) error {
	return validateAskBlocks(schema, tree, pmdoc.AskWrittenContentError)
}

func validateStoredAskBlocks(schema pmdoc.SchemaContext, tree *pmdoc.Node) error {
	return validateAskBlocks(schema, tree, pmdoc.AskContentError)
}

func validateAskBlocks(schema pmdoc.SchemaContext, tree *pmdoc.Node, content func(*pmdoc.Node) error) error {
	if err := content(tree); err != nil {
		return err
	}
	var refusal error
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if refusal != nil {
			return false
		}
		if !schema.TypeWaitsOnPerson(node.Type) {
			return true
		}
		block, err := parseAskBlockLenientlyForSchema(schema, node)
		if err != nil {
			return true
		}
		refusal = askWordingTooLong(block)
		return refusal == nil
	})
	return refusal
}

// AskWordingUnits is how much of its bound an ask's wording spends: its question and every
// option's label and description, in UTF-16 units, each part's own text with nothing counted
// between them. The routes and document ask blocks use it for the same combined bound.
func AskWordingUnits(question string, options []model.AskOption) int {
	units := text.Units16(question)
	for _, option := range options {
		units += text.Units16(option.Label) + text.Units16(option.Description)
	}
	return units
}

func askWordingTooLong(block askBlock) error {
	units := AskWordingUnits(block.question, block.options)
	if units <= contracts.DispatchEventBodyMax {
		return nil
	}
	return fmt.Errorf("ask block %q is %d characters over the %d-character limit on its question and options (%d/%d)",
		block.id, units-contracts.DispatchEventBodyMax, contracts.DispatchEventBodyMax, units, contracts.DispatchEventBodyMax)
}

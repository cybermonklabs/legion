package docs

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The bound an ask's wording stands inside, in one place for the two doors into it: a document's
// ask blocks, which the writes of this package are held to (readAskBlockStrictly,
// validateWrittenAskBlocks), and the ask routes, which measure a question and its options the
// same way (AskWordingUnits, read by api/asks.go and api/reviews.go).

// validateWrittenAskBlocks is why the asks of tree may not be written, nil where they may: the
// content rule for markdown written in whole over every ask in it, then each ask's wording
// against the shared question-and-options bound. The wording is read leniently
// (parseAskBlockLeniently): an ask with no question is the content rule's refusal and the
// parse's, not this bound's.
func validateWrittenAskBlocks(tree *pmdoc.Node) error {
	return validateAskBlocks(tree, pmdoc.AskWrittenContentError)
}

// validateStoredAskBlocks is validateWrittenAskBlocks held to the tree rule instead: what a
// document's own stored markdown is read by, where an ask whose question a person's edit emptied
// is kept and repaired through that question (refuseEmptyQuestionEdit) rather than refused, since
// a document the product stores must be one a rebuild can restore. The wording bound is the same
// at both doors.
func validateStoredAskBlocks(tree *pmdoc.Node) error {
	return validateAskBlocks(tree, pmdoc.AskContentError)
}

func validateAskBlocks(tree *pmdoc.Node, content func(*pmdoc.Node) error) error {
	if err := content(tree); err != nil {
		return err
	}
	var refusal error
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if refusal != nil {
			return false
		}
		if !pmdoc.TypeWaitsOnPerson(node.Type) {
			return true
		}
		block, err := parseAskBlockLeniently(node)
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

// askWordingTooLong is why block's wording passes contracts.DispatchEventBodyMax, nil where it
// stands inside it. The answer event carries the block's wording too.
func askWordingTooLong(block askBlock) error {
	units := AskWordingUnits(block.question, block.options)
	if units <= contracts.DispatchEventBodyMax {
		return nil
	}
	return fmt.Errorf("ask block %q is %d characters over the %d-character limit on its question and options (%d/%d)",
		block.id, units-contracts.DispatchEventBodyMax, contracts.DispatchEventBodyMax, units, contracts.DispatchEventBodyMax)
}

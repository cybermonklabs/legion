package docs

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func validateWrittenAskBlocks(tree *pmdoc.Node) error {
	return validateAskBlocks(tree, pmdoc.AskWrittenContentError)
}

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

func askWordingTooLong(block askBlock) error {
	units := asks.WordingUnits(block.question, block.options)
	if units <= contracts.DispatchEventBodyMax {
		return nil
	}
	return fmt.Errorf("ask block %q is %d characters over the %d-character limit on its question and options (%d/%d)",
		block.id, units-contracts.DispatchEventBodyMax, contracts.DispatchEventBodyMax, units, contracts.DispatchEventBodyMax)
}

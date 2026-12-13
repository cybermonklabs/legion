// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the
// ask-comparison glue through which dispatch-blocks.go finds which ask blocks an upload changed,
// the form for a commit whose docs package declares refuseChangedAsks(before, after *pmdoc.Node,
// check func(*pmdoc.Node) error, compare askComparisons) error and the comparisons an upload
// makes, uploadAskComparisons. dispatch-blocks-glue.ts askComparisonGlue selects this form from
// those declarations, and dispatch-blocks.ts buildDispatchBlocks adds it to the docs package
// (`go build -overlay`); dispatch-blocks-docs-with-ask-fingerprint.go is the other form. It holds
// the call of Dispatch's own function alone.

package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

// skillScenariosRefuseChangedAsks is ReplaceText's refusal of each ask block of target that the
// upload changed from live and that check refuses: refuseChangedAsks, with uploadAskComparisons.
func skillScenariosRefuseChangedAsks(live, target *pmdoc.Node, check func(*pmdoc.Node) error) error {
	return refuseChangedAsks(live, target, check, uploadAskComparisons)
}

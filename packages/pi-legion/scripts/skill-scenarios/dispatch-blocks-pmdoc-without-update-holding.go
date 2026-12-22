// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the fork-copy glue
// through which dispatch-blocks-docs-anchor.go copies a held tree into the empty fork it marks a
// quote on, the form for a commit whose pmdoc package declares no UpdateHolding, whose one write of
// a tree into a fragment is Update. dispatch-blocks-glue.ts forkCopyGlue selects this form from
// that declaration, and dispatch-blocks.ts buildDispatchBlocks adds it to the pmdoc package
// (`go build -overlay`); dispatch-blocks-pmdoc-with-update-holding.go is the other form. It holds
// the call of Dispatch's own function alone.

package pmdoc

import "github.com/reearth/ygo/crdt"

// SkillScenariosForkCopy writes live into fragment, an empty fork's (Update).
func SkillScenariosForkCopy(txn *crdt.Transaction, fragment *crdt.YXmlFragment, live *Node) error {
	return Update(txn, fragment, live)
}

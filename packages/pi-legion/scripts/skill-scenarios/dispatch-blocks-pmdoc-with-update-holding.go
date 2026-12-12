// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the fork-copy glue
// through which dispatch-blocks-docs-anchor.go copies a held tree into the empty fork it marks a
// quote on, the form for a commit whose pmdoc package declares UpdateHolding(txn
// *crdt.Transaction, frag *crdt.YXmlFragment, want, held *Node) error, a write judged against the
// document it starts from rather than against the fragment it writes into.
// dispatch-blocks-glue.ts forkCopyGlue selects this form from that declaration, and
// dispatch-blocks.ts buildDispatchBlocks adds it to the pmdoc package (`go build -overlay`);
// dispatch-blocks-pmdoc-without-update-holding.go is the other form. It holds the call of
// Dispatch's own function alone.

package pmdoc

import "github.com/reearth/ygo/crdt"

// SkillScenariosForkCopy writes live into fragment, an empty fork's, judged against live itself
// (UpdateHolding): the copy sets nothing live does not hold, so it keeps every element and value
// live holds, one this build reads but cannot write yet among them.
func SkillScenariosForkCopy(txn *crdt.Transaction, fragment *crdt.YXmlFragment, live *Node) error {
	return UpdateHolding(txn, fragment, live, live)
}

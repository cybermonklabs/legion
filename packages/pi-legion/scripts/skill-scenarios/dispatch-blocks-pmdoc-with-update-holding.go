package pmdoc

import "github.com/reearth/ygo/crdt"

// SkillScenariosForkCopy writes live into fragment, an empty fork's, judged against live itself
// (UpdateHolding): the copy sets nothing live does not hold, so it keeps every element and value
// live holds, one this build reads but cannot write yet among them.
func SkillScenariosForkCopy(txn *crdt.Transaction, fragment *crdt.YXmlFragment, live *Node) error {
	return UpdateHolding(txn, fragment, live, live)
}

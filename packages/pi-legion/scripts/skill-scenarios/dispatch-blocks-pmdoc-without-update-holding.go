package pmdoc

import "github.com/reearth/ygo/crdt"

// SkillScenariosForkCopy writes live into fragment, an empty fork's (Update).
func SkillScenariosForkCopy(txn *crdt.Transaction, fragment *crdt.YXmlFragment, live *Node) error {
	return Update(txn, fragment, live)
}

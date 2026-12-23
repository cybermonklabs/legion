package pmdoc

// SkillScenariosBlockID is node's block id (Node.ID): "" where it holds none.
func SkillScenariosBlockID(node *Node) string {
	return node.ID()
}

// SkillScenariosSetBlockID gives node the block id id (Node.SetID), in place of any it holds, a
// malformed one among them.
func SkillScenariosSetBlockID(node *Node, id string) {
	node.SetID(id)
}

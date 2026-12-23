package pmdoc

// SkillScenariosBlockID is node's block id: the string its attributes map BlockIDAttr to, "" where
// they map it to nothing or to a value that is no string.
func SkillScenariosBlockID(node *Node) string {
	id, _ := node.Attrs[BlockIDAttr].(string)
	return id
}

// SkillScenariosSetBlockID gives node the block id id, in place of any value its attributes map
// BlockIDAttr to.
func SkillScenariosSetBlockID(node *Node, id string) {
	node.Attrs[BlockIDAttr] = id
}

package pmdoc

func SkillScenariosBlockID(node *Node) string {
	id, _ := node.Attrs[BlockIDAttr].(string)
	return id
}

func SkillScenariosSetBlockID(node *Node, id string) {
	node.Attrs[BlockIDAttr] = id
}

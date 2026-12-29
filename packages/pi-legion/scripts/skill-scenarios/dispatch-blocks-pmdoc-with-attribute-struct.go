package pmdoc

func SkillScenariosBlockID(node *Node) string {
	return node.ID()
}

func SkillScenariosSetBlockID(node *Node, id string) {
	node.SetID(id)
}

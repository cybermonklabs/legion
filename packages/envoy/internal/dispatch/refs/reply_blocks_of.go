package refs

func ReplyBlockOwner(nodeID string) ItemKind {
	if kind, _, _, ok := ParseItemBlockNode(nodeID); ok {
		return kind
	}
	return ItemComment
}

func ItemBodyBlock(kind ItemKind) bool {
	return kind == ItemComment || kind == ItemMessage
}

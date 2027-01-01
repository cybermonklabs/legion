package refs

var _ = declareNodeKind("ask_block", resolvedKind(loadAskBlockNodes).withAccess(itemBlockSourceReadable(ItemAsk)).withCountTest(referencedByItemBlockTest(ItemAsk)))

func loadAskBlockNodes(read *nodeRead, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	return loadItemBlockNodes(read, ItemAsk, kind, ids, nodes)
}

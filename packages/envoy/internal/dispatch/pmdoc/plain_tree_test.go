package pmdoc

func splice(doc *Node, r Range, with *Node) (*Node, error) {
	if err := spliceShape(doc, r, with); err != nil {
		return nil, err
	}
	valid, err := ValidateDocument(doc, "Splice")
	if err != nil {
		return nil, err
	}
	return valid.Splice(r, with)
}

func blockBoundary(doc *Node, target Range, after bool) (int, error) {
	valid, err := ValidateDocument(doc, "BlockBoundary")
	if err != nil {
		return 0, err
	}
	boundary, err := valid.BlockBoundary(target, after)
	return boundary.Position, err
}

func listBoundary(doc *Node, target Range, after bool) (int, error) {
	valid, err := ValidateDocument(doc, "ListBoundary")
	if err != nil {
		return 0, err
	}
	boundary, err := valid.ListBoundary(target, after)
	return boundary.Position, err
}

func blockIndex(doc *Node, target Range) (int, error) {
	valid, err := ValidateDocument(doc, "BlockIndexes")
	if err != nil {
		return 0, err
	}
	index, _, _, err := childBlock(valid.Node(), 0, target, nodeSize)
	return index, err
}

func blockRange(doc *Node, blockID string) (Range, error) {
	valid, err := ValidateDocument(doc, "BlockRange")
	if err != nil {
		return Range{}, err
	}
	return valid.BlockRange(blockID)
}

func MarkerAt(doc *Node, position int) (BlockMarker, bool) {
	return ValidDocument{doc: doc}.MarkerAt(position)
}

func deleteTextblock(doc *Node, r Range) (*Node, bool, error) {
	valid, err := ValidateDocument(doc, "DeleteTextblock")
	if err != nil {
		return nil, false, err
	}
	return valid.DeleteTextblock(r)
}

func insertTableRows(doc *Node, target Range, markdown string, after bool, budget *WriteBudget) (*Node, bool, error) {
	valid, err := ValidateDocument(doc, "InsertTableRows")
	if err != nil {
		return nil, false, err
	}
	return valid.InsertTableRows(target, markdown, after, nil, budget)
}

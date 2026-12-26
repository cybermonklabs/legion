package pmdoc

// BaseBytes is the markdown the release before linked images and the writers' spellings stores
// tree as: BaseForm's tree, each of the five writers written as that release writes it - a title's
// line feeds raw, a language's lines after its first in the code, front matter and an HTML value as
// their text, a code span's line feeds raw, and a heading setext only where it holds a hard break.
// It is only ever weighed (docs' admission of a write a bound refuses in this build's spelling),
// never stored: those bytes do not read back as the tree.
func BaseBytes(tree *Node) (string, error) {
	markdown, _, err := BaseBytesWithOffsets(tree)
	return markdown, err
}

// BaseBytesWithOffsets is BaseBytes with the span its render writes for each block that carries an
// id: the release before's bytes for that block, which a block's fallback (Spell) is no longer than.
func BaseBytesWithOffsets(tree *Node) (string, []BlockOffset, error) {
	r, err := renderDocumentWith(BaseForm.Tree(tree), maxSpanCells, true, false, renderBase, nil)
	if err != nil {
		return "", nil, err
	}
	return r.b.String(), r.blockOffsets, nil
}

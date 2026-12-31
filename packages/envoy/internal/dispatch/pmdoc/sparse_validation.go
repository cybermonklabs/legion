package pmdoc

import "fmt"

// ValidateSparseDocument validates read blocks and uses the layout's measured
// provenance for unread top-level blocks.
func (l *Layout) ValidateSparseDocument(doc *SparseDocument, operation string) (ValidSparseDocument, error) {
	if l == nil || l.Schema().manifest == nil {
		return ValidSparseDocument{}, fmt.Errorf("%w: a sparse document needs its rendering's schema", ErrSchema)
	}
	if l.Schema() != ServedSchema() {
		return ValidSparseDocument{}, ErrSchemaMoved
	}
	root := doc.node()
	if root == nil || root.Type != "doc" {
		return ValidSparseDocument{}, wantsDocument(operation)
	}
	if err := validateNodeWithLayout(root, 0, l); err != nil {
		return ValidSparseDocument{}, err
	}
	if l.Schema() != ServedSchema() {
		return ValidSparseDocument{}, ErrSchemaMoved
	}
	return ValidSparseDocument{valid: ValidDocument{doc: root, layout: l}, doc: doc}, nil
}

func (l *Layout) validateStandIn(block *Node) error {
	index := block.standInIndex()
	if l == nil || index < 0 || index >= len(l.ends) {
		return fmt.Errorf("%w: unread block %d has no rendering provenance", ErrStandIn, index)
	}
	if l.HoldsDocumentTotals() && l.partial.totals.Blocks == int64(len(l.ends)) {
		return nil
	}
	if !l.BlocksMeasured() || l.measurements().at(index) == nil {
		return fmt.Errorf("%w: unread block %d needs its rendering's measured blocks", ErrStandIn, index)
	}
	return nil
}

// ParseSparseFragment parses a write beside the current sparse document without
// reading its untouched blocks, including their already-present staged elements.
func (l *Layout) ParseSparseFragment(markdown string, opensDocument bool, parent string, budget *WriteBudget, live *SparseDocument) (*Node, error) {
	if l == nil {
		return nil, fmt.Errorf("%w: a sparse fragment needs its document's layout", ErrStandIn)
	}
	if l.Schema().manifest == nil {
		return nil, fmt.Errorf("%w: a sparse fragment needs its rendering's schema", ErrSchema)
	}
	if l.Schema() != ServedSchema() {
		return nil, ErrSchemaMoved
	}
	parsed, err := parseForWriteHoldingLayout(markdown, nil, live.node(), opensDocument && parent == "", parent, keepLeadingMark, budget, l)
	if l.Schema() != ServedSchema() {
		return nil, ErrSchemaMoved
	}
	return parsed, err
}

// ParseSparseInlineReferring is ParseInlineReferring beside a document that is read in part.
func (l *Layout) ParseSparseInlineReferring(markdown string, labels []string, budget *WriteBudget, live *SparseDocument) ([]*Node, error) {
	return parseInlineReferring(markdown, labels, budget, live.node(), l)
}

// ParseSparseFragmentReferring keeps the batch's forward footnote definitions in the parser's
// context without decoding the blocks those definitions belong to.
func (l *Layout) ParseSparseFragmentReferring(markdown string, opensDocument bool, parent string, labels []string, budget *WriteBudget, live *SparseDocument) (*Node, bool, error) {
	doc, err := parseReferring(markdown, labels, budget, func(markdown string, budget *WriteBudget) (*Node, error) {
		return l.ParseSparseFragment(markdown, opensDocument, parent, budget, live)
	})
	return doc, budget.ReadLinkDefinition(), err
}

func (l *Layout) heldUncreatable(doc *Node, present map[Element]bool) error {
	if doc == nil {
		return nil
	}
	if l.HoldsDocumentTotals() {
		return l.heldUncreatableFromTotals(doc, present)
	}
	for _, block := range doc.Children {
		if !block.unfilled() {
			continue
		}
		if err := l.validateStandIn(block); err != nil {
			return err
		}
		for _, element := range l.measurements().at(block.standInIndex()).uncreatable {
			present[element] = true
		}
	}
	return nil
}

func (l *Layout) heldUncreatableFromTotals(doc *Node, present map[Element]bool) error {
	unread := make(map[int]struct{})
	for _, block := range doc.Children {
		if !block.unfilled() {
			continue
		}
		if err := l.validateStandIn(block); err != nil {
			return err
		}
		index := block.standInIndex()
		if _, duplicate := unread[index]; duplicate {
			return fmt.Errorf("%w: unread block %d stands in the document twice", ErrStandIn, index)
		}
		unread[index] = struct{}{}
	}
	if len(unread) == 0 {
		return nil
	}
	held := l.partial.totals.clone()
	for index, block := range l.partial.blocks {
		if index < 0 || index >= len(l.ends) {
			return fmt.Errorf("%w: measured block %d has no rendering provenance", ErrStandIn, index)
		}
		if _, stands := unread[index]; !stands {
			block.stored.block = int32(index)
			held.add(block, l.writtenAt(index), -1)
		}
	}
	if held.Blocks != int64(len(unread)) || !held.validWithOrdinals(int64(len(l.ends))) {
		return fmt.Errorf("%w: the totals hold %d unmeasured blocks and the document %d unread blocks", ErrStandIn, held.Blocks, len(unread))
	}
	for _, count := range held.UncreatableElements {
		present[count.Element] = true
	}
	return nil
}

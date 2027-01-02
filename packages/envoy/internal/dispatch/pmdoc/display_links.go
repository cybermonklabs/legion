package pmdoc

import "github.com/yuin/goldmark/ast"

// MaxDisplayLinkBytes is the most bytes of link and image addresses and titles that one display read draws, as the
// text writes them. An address that is its own text is not counted.
const MaxDisplayLinkBytes = 3 << 20

func (b *WriteBudget) spendDisplayLinks(root ast.Node) bool {
	carried := 0
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		switch link := node.(type) {
		case *ast.Link:
			own := len(link.Destination) + len(link.Title)
			if !entering {
				carried -= own
				break
			}
			carried += own
			if !link.HasChildren() {
				b.elements.linkBytes += own
			}
		case *ast.Image:
			if !entering {
				break
			}
			b.elements.linkBytes += len(link.Destination) + len(link.Title)
			if !link.HasChildren() {
				b.elements.linkBytes += carried
			}
		default:
			if entering && node.Type() == ast.TypeInline && !node.HasChildren() && !joinsTextBefore(node) {
				b.elements.linkBytes += carried
			}
		}
		if b.elements.linkBytes > b.elements.linkLimit {
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	return b.elements.linkBytes <= b.elements.linkLimit
}

func joinsTextBefore(node ast.Node) bool {
	_, text := node.(*ast.Text)
	before, follows := node.PreviousSibling().(*ast.Text)
	return text && follows && !before.HardLineBreak()
}

// spendDisplayMarks refuses a part of a text whose marks a display read does not draw: marks open at
// one place past the bound, marks that crowd its pieces past what the elements read so far leave of
// the limit, or annotation spans whose attributes, drawn with each piece, pass the bound of its
// links. A refused part spends nothing.
func (b *WriteBudget) spendDisplayMarks(root ast.Node, source []byte) error {
	crowding, bytes := b.elements.displayMarks, b.elements.linkBytes
	var refusal error
	eachTextblock(root, func(block ast.Node) bool {
		eachOpenMark(block, source, 0, nil, func(node ast.Node, marks int, anchors *openAnchorMark) bool {
			if marks > maxInlineNesting {
				refusal = openMarksError(block, source)
				return false
			}
			if !isPiece(node) {
				return true
			}
			crowding += crowdingWeight(marks)
			if !joinsTextBefore(node) {
				bytes += anchors.attributeBytes()
			}
			if b.elements.made+crowding > b.elements.limit || bytes > b.elements.linkLimit {
				refusal = ErrTooManyElements
				return false
			}
			return true
		})
		return refusal == nil
	})
	if refusal == nil {
		b.elements.displayMarks, b.elements.linkBytes = crowding, bytes
	}
	return refusal
}

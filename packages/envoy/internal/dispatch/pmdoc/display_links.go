package pmdoc

import "github.com/yuin/goldmark/ast"

// MaxDisplayLinkBytes is the most bytes of link and image addresses and titles that one display read draws, as the
// text writes them. An address that is its own text is not counted.
// The attributes of the annotation spans on each piece of text have a limit of the same size of their own.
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

package pmdoc

import "github.com/yuin/goldmark/ast"

// MaxDisplayLinkBytes is the most bytes of link and image addresses and titles that one display read draws, as the
// text writes them.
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
				b.linkBytes += own
			}
		case *ast.Image:
			if entering {
				b.linkBytes += len(link.Destination) + len(link.Title)
			}
		default:
			if entering && node.Type() == ast.TypeInline && !node.HasChildren() && !joinsTextBefore(node) {
				b.linkBytes += carried
			}
		}
		if b.linkBytes > b.linkLimit {
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	return b.linkBytes <= b.linkLimit
}

// joinsTextBefore reports whether the tree holds node and the text before it as one piece (joinTexts).
func joinsTextBefore(node ast.Node) bool {
	_, text := node.(*ast.Text)
	before, follows := node.PreviousSibling().(*ast.Text)
	return text && follows && !before.HardLineBreak()
}

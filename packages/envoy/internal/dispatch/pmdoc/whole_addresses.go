package pmdoc

import (
	"github.com/yuin/goldmark/ast"
	gmtext "github.com/yuin/goldmark/text"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func keepAddressesWhole(run []ast.Node, source []byte) {
	holds := false
	for _, node := range run {
		_, isLink := node.(*ast.AutoLink)
		holds = holds || isLink
	}
	if !holds {
		return
	}
	value, pieces := runText(run, source, false)
	spans := text.DispatchSpans(value)
	span := 0
	for _, piece := range pieces {
		link, isLink := piece.node.(*ast.AutoLink)
		if !isLink {
			continue
		}
		for span < len(spans) && spans[span][1] <= piece.start {
			span++
		}
		if span == len(spans) {
			return
		}
		if spans[span][0] <= piece.start {
			parent := link.Parent()
			parent.ReplaceChild(parent, link, unlinkedText(link, source))
		}
	}
}

func literalAutolink(link *ast.AutoLink, source []byte) bool {
	return source[link.Pos()] != '<'
}

func unlinkedText(link *ast.AutoLink, source []byte) *ast.Text {
	segment := gmtext.NewSegment(link.Pos(), link.Pos()+len(link.Label(source)))
	if _, decoded := link.AttributeString(decodedLabelAttr); decoded {
		return ast.NewTextSegment(segment)
	}
	return ast.NewRawTextSegment(segment)
}

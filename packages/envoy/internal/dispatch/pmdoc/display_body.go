package pmdoc

import (
	"context"
	"strings"
)

// Stored trees have no Markdown to parse again. Their HTML values take the same value transform
// as the browser's rawHtml:text read, without reading their literal text as Markdown.
func bodyRawHTML(value string) string {
	if strings.Contains(value, "<!--") {
		value = withoutHTMLComments(value)
	}
	return strings.TrimFunc(value, jsWhitespace)
}

func withoutHTMLComments(value string) string {
	e, err := engine()
	if err != nil {
		panic(err)
	}
	result, err := e.WithoutHTMLComments(context.Background(), value)
	if err != nil {
		panic(err)
	}
	scanWork.Add(result.ScanWork)
	return result.Value
}

// readAsBody rewrites doc's raw HTML in place as a body shows it, the step DisplayBody adds to
// DisplayLatest (ReadForDisplay): every `html` node holds what a body shows for its value
// (bodyRawHTML), and one that shows nothing is dropped. The engine's body reading (its `rawHtml:
// text` policy, displayPolicy) runs the browser's rewrite (raw-html.ts) over remark's tree before
// the tree is built, so a block of HTML that shows nothing is gone already and every value this
// reaches reads the same again: the step keeps a body's tree to the rule whatever reading it took.
//
// The text on either side of a dropped node is left as it was written: `with an <!-- c -->
// comment` reads `with an  comment`, two spaces, as it does in the browser. Two runs of text the
// node stood between are joined where their marks match (joinTexts), since ProseMirror joins them
// in the browser's tree too, when the parser adds the second (Milkdown's addText) and when the
// dashboard builds a node from the server's tree (Fragment.fromArray).
//
// A node none of whose children is dropped keeps the slice it had (a kept `html` child has its
// value rewritten in place): this runs over every node of every body read, and almost every body
// holds no raw HTML at all.
func readAsBody(node *Node) {
	var kept []*Node
	for index, child := range node.Children {
		if child.Type != "html" {
			readAsBody(child)
			if kept != nil {
				kept = append(kept, child)
			}
			continue
		}
		value := attrsOf[HTMLAttrs](child.Attrs.Core).Value.Value()
		shown := bodyRawHTML(value)
		if shown == "" {
			if kept == nil {
				kept = append(make([]*Node, 0, len(node.Children)), node.Children[:index]...)
			}
			continue
		}
		if shown != value {
			child.Attrs.Core = HTMLAttrs{Value: Some(shown)}
		}
		if kept != nil {
			kept = append(kept, child)
		}
	}
	if kept != nil {
		node.Children = joinTexts(kept)
	}
}

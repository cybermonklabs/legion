//go:build engineparity

package pmdoc

import "github.com/sjawhar/envoy/internal/dispatch/mdengine"

// The places of raw HTML in the engine's own syntax tree, read as FindDecisionCard reads a body:
// what the html-unquoted-slash class finds its tags by (html-slash.ts). A revision without the
// engine leaves this file out, and the class then counts no text of its run.
func init() {
	parityFacts["html_ranges"] = func(markdown string) (any, error) {
		policy := serverRead
		policy.TypedBlocks = mdengine.TypedBlocksNone
		policy.SyntaxOnly = true
		reading, err := readMarkdown(markdown, readOptions{policy: policy, frontmatter: true, at: fromStart, syntax: true})
		if err != nil {
			return nil, err
		}
		type place struct {
			From int `json:"from"`
			To   int `json:"to"`
		}
		places := []place{}
		var walk func(node *mdengine.SyntaxNode)
		walk = func(node *mdengine.SyntaxNode) {
			if node.Type == "html" && node.From >= 0 && node.To > node.From {
				places = append(places, place{From: node.From, To: node.To})
			}
			for index := range node.Children {
				walk(&node.Children[index])
			}
		}
		if reading.syntax != nil {
			walk(reading.syntax)
		}
		return places, nil
	}
}

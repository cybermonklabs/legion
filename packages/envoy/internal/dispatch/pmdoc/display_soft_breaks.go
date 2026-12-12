package pmdoc

import (
	"encoding/json"

	"github.com/yuin/goldmark/ast"
)

// DisplayJSONWithSoftBreaks exposes the display reader's line mode to the test hook without
// sharing the display cache, whose entries always read soft breaks as spaces. Unlike DisplayJSON,
// it also answers an empty input's tree so the hook can compare that reading with the browser's.
func DisplayJSONWithSoftBreaks(markdown string, mode DisplayMode, lines bool) (json.RawMessage, error) {
	text := nulAsReplacement(LineFeeds(markdown))
	doc := displayDocument(text, mode, unvisitedDisplay{}, lines)
	return json.Marshal(displayModeSteps(doc, mode).toDisplayJSON())
}

// The option belongs to this read's AST, never the shared parser, so concurrent reads and the
// block-by-block display read keep their own choice through conversion.
var softBreakLinesAttr = []byte("pmdoc-soft-breaks-as-lines")

// Code keeps its line endings as code in both readings, as the browser's line reading leaves an
// inlineCode value whole.
func softBreaksAsLines(node ast.Node, marks []Mark) bool {
	for _, mark := range marks {
		if mark.Type == "inlineCode" {
			return false
		}
	}
	root := node.OwnerDocument()
	if root == nil {
		return false
	}
	_, lines := root.Attribute(softBreakLinesAttr)
	return lines
}

func lineBreak() *Node {
	return &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
}

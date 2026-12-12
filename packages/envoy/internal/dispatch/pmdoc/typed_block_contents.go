package pmdoc

import "strings"

// TypedBlockContent is where one container directive's content stands in the markdown read:
// Block is where the directive starts, its opening line's first byte, and From and To are its
// content.
type TypedBlockContent struct {
	Block    int
	From, To int
}

// TypedBlockContents is the content of every container directive of markdown, at every depth, in
// document order, as the schema-free syntax reader reads it from the directive's fence lines
// (ReadSyntax and the engine's DirectiveFacts): from the start of the line after the opening line
// to the end of the last line before the closing fence's line, the line ending before that fence
// left out, and empty where the fence follows the opening line. A directive no fence of its own
// closes runs to the end the syntax reader gives it. The reader applies no typed-block schema, so
// a document reader must still apply its own schema before it answers the range.
//
// Each CR LF and each lone carriage return ends a line (LineFeeds), and each offset is mapped back
// to the bytes markdown holds.
func TypedBlockContents(markdown string) ([]TypedBlockContent, error) {
	normalized := LineFeeds(markdown)
	syntax, err := ReadSyntax(normalized)
	if err != nil {
		return nil, err
	}
	stored := storedOffsets(markdown, normalized)
	var contents []TypedBlockContent
	WalkSyntax(syntax, func(node *SyntaxNode) bool {
		if node.Type != "containerDirective" || node.Data == nil || node.Data.Directive == nil {
			return true
		}
		facts := node.Data.Directive
		from := min(facts.Opening.End+1, len(normalized))
		to := max(from, node.To)
		if facts.Closing != nil {
			to = max(from, strings.LastIndexByte(normalized[:facts.Closing.Start], '\n'))
		}
		contents = append(contents, TypedBlockContent{Block: stored(node.From), From: stored(from), To: stored(to)})
		return true
	})
	return contents, nil
}

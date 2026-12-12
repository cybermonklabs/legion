package pmdoc

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// TypedBlockContent is where one container directive's content stands in the markdown read:
// Block is where the directive starts, its opening line's first byte, and From and To are its
// content.
type TypedBlockContent struct {
	Block    int
	From, To int
}

// TypedBlockContents is the content of every container directive of markdown, at every depth, in
// document order, as the parser read it from the directive's fence lines (the engine's
// DirectiveFacts): from the start of the line after the opening line to the end of the last line
// before the closing fence's line, the line ending before that fence left out, and empty where
// the fence follows the opening line. A directive no fence of its own closes runs to its end as
// the parser reads it. So a reader cuts a typed block's text without reading an opening line or a
// fence itself.
//
// It reads markdown as VersionSource does: each CR LF and each lone carriage return ends a line
// (LineFeeds), the strict reader's stored read, the read-back's budget, and each offset mapped back
// to the bytes markdown holds.
func TypedBlockContents(markdown string) ([]TypedBlockContent, error) {
	normalized := LineFeeds(markdown)
	policy := serverRead
	policy.Stored = true
	reading, err := readMarkdown(normalized, readOptions{policy: policy, frontmatter: true, budget: readBackBudget(), at: fromStart, syntax: true})
	if err != nil {
		return nil, err
	}
	stored := storedOffsets(markdown, normalized)
	var contents []TypedBlockContent
	walkSyntax(reading.syntax, func(node *mdengine.SyntaxNode) bool {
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

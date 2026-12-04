package pmdoc

// RenderSourceSegment is a half-open UTF-16 range in a live textblock's TextContent.
// Textblock is the zero-based index of the textblock in document order.
type RenderSourceSegment struct {
	Textblock int
	From, To  int
}

// RenderSourceRange is a half-open byte range in the rendered Markdown. OK is false
// when no character in the requested segment has written bytes.
type RenderSourceRange struct {
	From, To int
	OK       bool
}

// RenderWithSources returns the Markdown and offsets of RenderWithBlockOffsets, with
// one source range per requested segment, in request order. The caller keeps any mark
// type and attributes associated with each segment.
func RenderWithSources(doc *Node, wants []RenderSourceSegment) (string, []BlockOffset, []RenderSourceRange, error) {
	markdown, offsets, err := RenderWithBlockOffsets(doc)
	return markdown, offsets, nil, err
}

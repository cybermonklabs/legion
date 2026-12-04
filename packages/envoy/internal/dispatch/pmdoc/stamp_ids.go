package pmdoc

// AnchorMarkSegment is a live anchor mark and the Markdown bytes its characters draw.
type AnchorMarkSegment struct {
	Mark  Mark
	Range RenderSourceRange
}

func StampTopLevelBlockIDs(served *Node, sources DisplaySources, blocks []BlockOffset, warn func(string, ...any)) {
}

func StampAnchorMarks(served *Node, sources DisplaySources, segments []AnchorMarkSegment, warn func(string, ...any)) {
}

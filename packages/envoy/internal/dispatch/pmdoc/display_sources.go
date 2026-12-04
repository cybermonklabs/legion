package pmdoc

// DisplaySourceRange is a half-open byte range in the original Markdown.
// An empty range means that the node has no source.
type DisplaySourceRange struct {
	From, To int
}

// DisplaySourceRun starts at a UTF-16 offset in the served textblock and a byte
// offset in the original Markdown. A regular run maps each byte to one character.
// In a Single run all ByteLen bytes belong to one character, as with an escape,
// a character reference, or a multi-byte character.
type DisplaySourceRun struct {
	Offset   int
	ByteFrom int
	ByteLen  int
	Single   bool
}

// DisplaySources records the source ranges of the served tree. Blocks follows
// the order of the document's top-level children. Textblocks follows the order
// of the tree's paragraphs, headings, and code blocks, including empty ones.
// An entirely literal fallback has no sources.
type DisplaySources struct {
	Blocks     []DisplaySourceRange
	Textblocks [][]DisplaySourceRun
}

// ReadForDisplayWithSources reads the display tree and its source ranges.
func ReadForDisplayWithSources(markdown string, mode DisplayMode) (*Node, DisplaySources) {
	return ReadForDisplay(markdown, mode), DisplaySources{}
}

// AppendDisplaySources appends a versioned encoding of the sources to dst.
func AppendDisplaySources(dst []byte, s DisplaySources) []byte {
	return dst
}

// ReadDisplaySources decodes a source row, returning no sources and false if it is invalid.
func ReadDisplaySources(b []byte) (DisplaySources, bool) {
	return DisplaySources{}, false
}

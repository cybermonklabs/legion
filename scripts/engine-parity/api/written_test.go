//go:build engineparity

package pmdoc

// The write of a whole document: an upload or an agent's write over no live document
// (ParseWritten), the most permissive replacement (ParseWrittenAsReplacement), and the rendering
// such a write stores.
func init() {
	parityReaders["written"] = func(markdown string) (*Node, error) {
		tree, _, err := ParseWritten(markdown, nil)
		return tree, err
	}
	parityReaders["written_replacement"] = func(markdown string) (*Node, error) {
		tree, _, err := ParseWrittenAsReplacement(markdown)
		return tree, err
	}
	parityFacts["written_rendering"] = func(markdown string) (any, error) {
		_, read, err := ParseWritten(markdown, nil)
		return read.Markdown, err
	}
}

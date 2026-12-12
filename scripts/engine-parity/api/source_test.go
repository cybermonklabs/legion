//go:build engineparity

package pmdoc

// The source facts of a whole document's read: each top-level block's start
// (ParseWithSourceStarts), a rendering's headings and typed blocks (RenderingOutline) and a
// version's blocks with their typed openers as written (VersionSource).
func init() {
	parityFacts["source_starts"] = func(markdown string) (any, error) {
		_, starts, err := ParseWithSourceStarts(markdown)
		return starts, err
	}
	parityFacts["outline"] = func(markdown string) (any, error) {
		return RenderingOutline(markdown)
	}
	parityFacts["version_source"] = func(markdown string) (any, error) {
		return VersionSource(markdown)
	}
}

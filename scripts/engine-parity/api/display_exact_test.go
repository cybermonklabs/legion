//go:build engineparity

package pmdoc

// Whether Parse takes the text whole (DisplayExact, which sets priority description_tree_exact
// and tells the dashboard whether a writer's editor may be filled from the markdown).
func init() {
	parityFacts["display_exact"] = func(markdown string) (any, error) {
		return DisplayExact(TextSum(markdown), markdown), nil
	}
}

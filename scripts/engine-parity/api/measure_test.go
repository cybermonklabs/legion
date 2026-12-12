//go:build engineparity

package pmdoc

// A whole document's size as an upload's parse counts it (MeasureDocument).
func init() {
	parityFacts["measure"] = func(markdown string) (any, error) {
		return MeasureDocument(markdown), nil
	}
}

//go:build engineparity

package pmdoc

// The fragment writes: written after a document's start, where it begins one, and inside a typed
// block that holds blocks of its own.
func init() {
	parityReaders["fragment"] = func(markdown string) (*Node, error) {
		return ParseFragment(markdown, false, NewWriteBudget())
	}
	parityReaders["fragment_open"] = func(markdown string) (*Node, error) {
		return ParseFragment(markdown, true, NewWriteBudget())
	}
	for _, parent := range []string{"ask", "decision"} {
		parityReaders["fragment_into_"+parent] = func(markdown string) (*Node, error) {
			return ParseFragmentInto(markdown, parent, NewWriteBudget(), nil)
		}
	}
}

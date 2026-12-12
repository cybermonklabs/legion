//go:build engineparity

package pmdoc

// A stored rendering's task items (CountTasksMarkdown).
func init() {
	parityFacts["tasks"] = func(markdown string) (any, error) {
		return CountTasksMarkdown(markdown)
	}
}

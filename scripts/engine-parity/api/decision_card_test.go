//go:build engineparity

package pmdoc

// Where the reader draws a body's first decision card (FindDecisionCard).
func init() {
	parityFacts["decision_card"] = func(markdown string) (any, error) {
		card, found := FindDecisionCard(markdown)
		return map[string]any{"card": card, "found": found}, nil
	}
}

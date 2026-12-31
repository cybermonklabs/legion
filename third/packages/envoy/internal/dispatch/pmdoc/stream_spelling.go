package pmdoc

import "unicode"

// SpellingOf recovers the markup a matched markdown needle supplied over r,
// reading only the selected textblock's range.
func (at TextblockAt) SpellingOf(r Range, needle string) (Spelling, bool) {
	runs, err := inlineRange(at.Node, at.Content.From-1, r.From, r.To)
	if err != nil {
		return Spelling{}, false
	}
	rendered, marked := renderedMarkdownQuote(needle)
	if !marked {
		return Spelling{}, false
	}
	stream := markdownStreamOf(&rendered, unicode.IsSpace(lastRune(needle)))
	if stream == nil {
		return Spelling{}, false
	}
	text := documentText{held: []*Node{{Type: "paragraph", Children: runs}}, start: r.From - 1}
	matches := text.matches(stream)
	if text.err != nil {
		return Spelling{}, false
	}
	for _, match := range matches {
		if match.Range == r {
			return text.flattened().spelling(match), true
		}
	}
	return Spelling{}, false
}

package pmdoc

import "strings"

// BlocksQuote reads the words of the top-level blocks of doc from index first to index last, as a
// quote finds them: every text of the blocks in order, with one space between two texts that do
// not touch. It answers the range those words span, and false when the blocks hold no text.
func BlocksQuote(doc *Node, first, last int) (string, Range, bool) {
	var quote strings.Builder
	span := Range{From: -1}
	lastEnd := -1
	walk(doc, func(node *Node, path []int, pos, end int) bool {
		if node.Type != "text" || len(path) == 0 || path[0] < first || path[0] > last {
			return true
		}
		if lastEnd >= 0 && lastEnd != pos {
			quote.WriteByte(' ')
		}
		quote.WriteString(nulAsReplacement(node.Text))
		if span.From < 0 {
			span.From = pos
		}
		span.To, lastEnd = end, end
		return true
	})
	return quote.String(), span, span.From >= 0 && span.To > span.From
}

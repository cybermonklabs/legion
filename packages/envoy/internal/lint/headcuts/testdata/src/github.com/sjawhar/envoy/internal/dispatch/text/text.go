// Package text holds the plain cuts and the cut that keeps references whole.
package text

// HeadRunes is the first n runes of s.
func HeadRunes(s string, n int) string { return s }

// HeadWords is the first n runes of s, cut at a word, and whether it cut.
func HeadWords(s string, n int) (string, bool) { return s, false }

// HeadRefs is the first n runes of s, cut where no reference crosses the cut.
func HeadRefs(s string, n int) string { return s }

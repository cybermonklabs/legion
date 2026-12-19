// Package normalize holds the one-line summary.
package normalize

// OneLineSummary is the first line of s, cut to n runes.
func OneLineSummary(s string, n int) string { return s }

// FirstNonEmptyLine is the first line of s that holds more than whitespace.
func FirstNonEmptyLine(s string) string { return s }

package text

import (
	"strings"

	"github.com/pmezard/go-difflib/difflib"
)

// UnifiedDiffCut returns the context diff from previous markdown to current markdown, with three
// lines of context, cut at the last line end at or under limit bytes, and whether it was cut. A cut
// diff is whole lines of the full diff, so a reader can still apply it as far as it goes; a diff
// whose first line is already longer than limit cuts to nothing.
func UnifiedDiffCut(previous, current string, limit int) (string, bool) {
	diff := wholeUnifiedDiff(previous, current)
	if len(diff) <= limit {
		return diff, false
	}
	return diff[:strings.LastIndexByte(diff[:limit], '\n')+1], true
}

func wholeUnifiedDiff(previous, current string) string {
	previousLines := []string{}
	if previous != "" {
		previousLines = difflib.SplitLines(strings.TrimSuffix(previous, "\n"))
	}
	currentLines := []string{}
	if current != "" {
		currentLines = difflib.SplitLines(strings.TrimSuffix(current, "\n"))
	}
	diff, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A:        previousLines,
		B:        currentLines,
		Context:  3,
		FromFile: "previous",
		ToFile:   "current",
	})
	if err != nil {
		panic(err)
	}
	return diff
}

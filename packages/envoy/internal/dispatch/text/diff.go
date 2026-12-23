package text

import (
	"strings"
	"unicode/utf8"
)

const (
	maxUnifiedDiffBytes = 4 << 10
	truncatedDiffLine   = "\n… (truncated)\n"
)

func UnifiedDiff(previous, current string) string {
	diff := wholeUnifiedDiff(previous, current)
	if len(diff) <= maxUnifiedDiffBytes {
		return diff
	}
	prefix := diff[:maxUnifiedDiffBytes-len(truncatedDiffLine)]
	for !utf8.ValidString(prefix) {
		prefix = prefix[:len(prefix)-1]
	}
	return prefix + truncatedDiffLine
}

func UnifiedDiffCut(previous, current string, limit int) (string, bool) {
	diff := wholeUnifiedDiff(previous, current)
	if len(diff) <= limit {
		return diff, false
	}
	return diff[:strings.LastIndexByte(diff[:limit], '\n')+1], true
}

// wholeUnifiedDiff is the unified diff github.com/pmezard/go-difflib's GetUnifiedDiffString writes
// from previous to current, each cut into lines by its SplitLines with its final line feed taken
// off and the empty text holding none, with three lines of context, from "previous" to "current",
// byte for byte (unifiedDiffOf).
func wholeUnifiedDiff(previous, current string) string {
	return unifiedDiffOf(previous, current)
}

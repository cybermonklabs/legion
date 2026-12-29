package text

import (
	"strings"
	"unicode/utf8"

	"github.com/pmezard/go-difflib/difflib"
)

const (
	maxUnifiedDiffBytes = 4 << 10
	maxMatchedLines     = 1_000
	truncatedDiffLine   = "\n… (truncated)\n"
)

func UnifiedDiff(previous, current string) string {
	whole := wholeUnifiedDiff(previous, current)
	if len(whole) <= maxUnifiedDiffBytes {
		return whole
	}
	prefix := whole[:maxUnifiedDiffBytes-len(truncatedDiffLine)]
	for !utf8.ValidString(prefix) {
		prefix = prefix[:len(prefix)-1]
	}
	return prefix + truncatedDiffLine
}

func UnifiedDiffCut(previous, current string, limit int) (string, bool) {
	whole := wholeUnifiedDiff(previous, current)
	if len(whole) <= limit {
		return whole, false
	}
	return whole[:strings.LastIndexByte(whole[:limit], '\n')+1], true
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
	if max(len(previousLines), len(currentLines)) > maxMatchedLines {
		anchored := anchoredDiff("previous", []byte(strings.Join(previousLines, "")), "current", []byte(strings.Join(currentLines, "")))
		_, unified, _ := strings.Cut(string(anchored), "\n")
		return unified
	}
	matched, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A:        previousLines,
		B:        currentLines,
		Context:  3,
		FromFile: "previous",
		ToFile:   "current",
	})
	if err != nil {
		panic(err)
	}
	return matched
}

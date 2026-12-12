//go:build engineparity

package pmdoc

import (
	"strings"
	"unicode"
)

const (
	paritySnippetStart = "\uE000"
	paritySnippetStop  = "\uE001"
)

// paritySnippetHit is a search hit's line (from 1) and the answer SearchSnippet gives for it.
type paritySnippetHit struct {
	Line   int
	Answer string
}

// parityFenceHeadlines picks, from the bytes alone, up to three search headlines: the first
// non-blank line after each fence-marker line that comes after a line opening with `<`, with its
// first run of letters or digits as the hit. A rule on the bytes, not a reading, so both revisions
// answer the same headlines, each through its own SearchSnippet.
func parityFenceHeadlines(markdown string) (lines []int, headlines []string) {
	sawHTML, afterFence := false, false
	for index, line := range strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if strings.HasPrefix(trimmed, "<") {
			sawHTML = true
		}
		if sawHTML && (strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")) {
			afterFence = true
			continue
		}
		if !afterFence || trimmed == "" {
			continue
		}
		start, end := -1, -1
		for offset, r := range line {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				if start < 0 {
					start = offset
				}
				end = offset + len(string(r))
			} else if start >= 0 {
				break
			}
		}
		if start < 0 {
			continue
		}
		afterFence = false
		lines = append(lines, index+1)
		headlines = append(headlines, line[:start]+paritySnippetStart+line[start:end]+paritySnippetStop+line[end:])
		if len(lines) == 3 {
			break
		}
	}
	return lines, headlines
}

// The search snippet (SearchSnippet, latest display) of each such headline; null where a text has
// none.
func init() {
	parityFacts["snippet_fence_hits"] = func(markdown string) (any, error) {
		lines, headlines := parityFenceHeadlines(markdown)
		if len(lines) == 0 {
			return nil, nil
		}
		hits := make([]paritySnippetHit, len(lines))
		for index, headline := range headlines {
			value, err := parityResult(SearchSnippet, headline, markdown, paritySnippetStart, paritySnippetStop, DisplayLatest)
			if err != nil {
				return nil, err
			}
			hits[index] = paritySnippetHit{Line: lines[index], Answer: value.(string)}
		}
		return hits, nil
	}
}

//go:build engineparity

package pmdoc

import (
	"regexp"
	"strings"
	"unicode"
)

// parityReferenceFence is a fence line, past its containers' markers, whose info string's first
// word holds a character reference.
var parityReferenceFence = regexp.MustCompile("^(?:[ \t>*+-]|[0-9]+[.)])*(?:```+|~~~+)[ \t]*[^\\s`]*&(?:#[0-9]{1,7}|#[xX][0-9A-Fa-f]{1,6}|[A-Za-z][A-Za-z0-9]{1,31});")

// The search snippet (SearchSnippet, latest display) of the last non-blank line before and the
// first non-blank line after each fence line whose info string holds a character reference, with
// the line's first run of letters or digits as the hit, up to three; null where a text has none.
// A rule on the bytes, so both revisions answer the same headlines.
func init() {
	parityFacts["fence_info_snippet_hits"] = func(markdown string) (any, error) {
		lines := strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")
		var picked []int
		pick := func(index int) {
			if len(picked) < 3 && (len(picked) == 0 || picked[len(picked)-1] < index) {
				picked = append(picked, index)
			}
		}
		for index, line := range lines {
			if !parityReferenceFence.MatchString(line) {
				continue
			}
			for before := index - 1; before >= 0; before-- {
				if strings.TrimSpace(lines[before]) != "" {
					pick(before)
					break
				}
			}
			for after := index + 1; after < len(lines); after++ {
				if strings.TrimSpace(lines[after]) != "" {
					pick(after)
					break
				}
			}
		}
		var hits []paritySnippetHit
		for _, index := range picked {
			line := lines[index]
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
			headline := line[:start] + paritySnippetStart + line[start:end] + paritySnippetStop + line[end:]
			value, err := parityResult(SearchSnippet, headline, markdown, paritySnippetStart, paritySnippetStop, DisplayLatest)
			if err != nil {
				return nil, err
			}
			hits = append(hits, paritySnippetHit{Line: index + 1, Answer: value.(string)})
		}
		if len(hits) == 0 {
			return nil, nil
		}
		return hits, nil
	}
}

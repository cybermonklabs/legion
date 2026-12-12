//go:build engineparity

package pmdoc

import (
	"strings"
	"unicode"
)

// The search snippet (SearchSnippet, latest display) of up to three lines that hold U+FEFF right
// before `_`, with the first run of letters or digits after that U+FEFF as the hit; null where a
// text has none. A rule on the bytes, so both revisions answer the same headlines.
func init() {
	parityFacts["feff_snippet_hits"] = func(markdown string) (any, error) {
		var hits []paritySnippetHit
		for index, line := range strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n") {
			at := strings.Index(line, "\uFEFF_")
			if at < 0 {
				continue
			}
			start, end := -1, -1
			for offset, r := range line[at:] {
				if unicode.IsLetter(r) || unicode.IsDigit(r) {
					if start < 0 {
						start = at + offset
					}
					end = at + offset + len(string(r))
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
			if len(hits) == 3 {
				break
			}
		}
		if len(hits) == 0 {
			return nil, nil
		}
		return hits, nil
	}
}

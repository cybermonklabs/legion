package textreaders

import (
	"regexp"
	"strings"
)

const fullTime = `\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`

var (
	capturedStamp  = regexp.MustCompile(`(^\s*|['"` + "`" + `]|\\n)(time=` + fullTime + `)(?:\s|$)`)
	formattedStamp = regexp.MustCompile(`(^\s*|['"` + "`" + `]|\\n)(time=(?:` + fullTime + `|%[-+# 0-9.]*[a-zA-Z]))(?:\s|$)`)
	patternSyntax  = regexp.MustCompile(`\\[sSdDwWbB.]|[.\])][*+?]|\[\^|\(\?|\([^()]*\|[^()]*\)|\$$`)
)

func capturedSpans(line string, stamp *regexp.Regexp) [][2]int {
	var spans [][2]int
	for _, match := range stamp.FindAllStringSubmatchIndex(line, -1) {
		opener, start, stampEnd := match[2], match[3], match[5]
		end := len(line)
		if quote := line[opener:start]; quote == `'` || quote == `"` || quote == "`" {
			escapes := backslashesBefore(line, opener)
			for at := start; at < len(line); at++ {
				if line[at] == quote[0] && backslashesBefore(line, at) == escapes {
					end = at
					break
				}
			}
		}
		if !patternSyntax.MatchString(strings.TrimRight(line[stampEnd:end], " \t\r")) {
			spans = append(spans, [2]int{start, end})
		}
	}
	return spans
}

func backslashesBefore(line string, at int) int {
	count := 0
	for at-count > 0 && line[at-count-1] == '\\' {
		count++
	}
	return count
}

package textreaders

import (
	"regexp"
	"strings"
)

// fullTime is a whole stamp's time: a date and a time to the second, with an optional fraction and
// its zone, as slog writes it.
const fullTime = `\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`

var (
	// capturedStamp matches the start of a captured line: at the start of a line, after the quote
	// that opens a string or after a string's escaped newline, a whole time= stamp, then a space.
	capturedStamp = regexp.MustCompile(`(^\s*|['"` + "`" + `]|\\n)(time=` + fullTime + `)(?:\s|$)`)
	// formattedStamp matches the start of a captured line that fmt.Sprintf or fmt.Errorf writes:
	// a whole stamp, or a verb in its place.
	formattedStamp = regexp.MustCompile(`(^\s*|['"` + "`" + `]|\\n)(time=(?:` + fullTime + `|%[-+# 0-9.]*[a-zA-Z]))(?:\s|$)`)
	// patternSyntax matches a regular expression's own syntax, which no line of a log holds: a class
	// escape or an escaped dot, a dot, class or group under a quantifier, a negated class, a
	// group's flags, an alternation within a group, or an anchor that ends the line.
	patternSyntax = regexp.MustCompile(`\\[sSdDwWbB.]|[.\])][*+?]|\[\^|\(\?|\([^()]*\|[^()]*\)|\$$`)
)

// capturedSpans are the spans of line, as [start, end), that are captured lines: each from a stamp
// that stamp matches to the end of the string its quote opens (the next like quote with as many
// backslashes before it), or to the end of the line, that holds no pattern's syntax after its
// stamp.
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

// backslashesBefore is the number of backslashes just before at in line.
func backslashesBefore(line string, at int) int {
	count := 0
	for at-count > 0 && line[at-count-1] == '\\' {
		count++
	}
	return count
}

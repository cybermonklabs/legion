package main

import (
	"regexp"
	"slices"
	"strings"
)

// codeOwners is the rules of a CODEOWNERS file, read as GitHub reads them: the last rule that matches a path names its
// owners, and GitHub skips a line that negates its pattern or uses a character range.
type codeOwners struct {
	rules []codeOwnersRule
}

type codeOwnersRule struct {
	pattern *regexp.Regexp
	owners  []string
}

func parseCodeOwners(content string) codeOwners {
	var c codeOwners
	for line := range strings.Lines(content) {
		for i := range len(line) {
			if line[i] == '#' && (i == 0 || line[i-1] != '\\') {
				line = line[:i]
				break
			}
		}
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "!") || strings.ContainsAny(fields[0], "[]") {
			continue
		}
		pattern, err := regexp.Compile(codeOwnersPattern(fields[0]))
		if err != nil {
			continue
		}
		c.rules = append(c.rules, codeOwnersRule{pattern: pattern, owners: fields[1:]})
	}
	return c
}

func codeOwnersPattern(pattern string) string {
	segments := strings.Split(pattern, "/")
	if segments[0] == "" {
		segments = segments[1:]
	} else if (len(segments) == 1 || len(segments) == 2 && segments[1] == "") && segments[0] != "**" {
		segments = append([]string{"**"}, segments...)
	}
	if len(segments) > 1 && segments[len(segments)-1] == "" {
		segments[len(segments)-1] = "**"
	}
	var re strings.Builder
	re.WriteString(`\A`)
	last := len(segments) - 1
	slash := false
	for i, segment := range segments {
		switch {
		case segment == "**" && i == 0 && i == last:
			re.WriteString(`.+`)
		case segment == "**" && i == 0:
			re.WriteString(`(?:.+/)?`)
			slash = false
		case segment == "**" && i == last:
			re.WriteString(`/.*`)
		case segment == "**":
			re.WriteString(`(?:/.+)?`)
			slash = true
		case segment == "*":
			if slash {
				re.WriteString(`/`)
			}
			re.WriteString(`[^/]+`)
			slash = true
		default:
			if slash {
				re.WriteString(`/`)
			}
			escaped := false
			for _, ch := range segment {
				switch {
				case escaped:
					escaped = false
					re.WriteString(regexp.QuoteMeta(string(ch)))
				case ch == '\\':
					escaped = true
				case ch == '*':
					re.WriteString(`[^/]*`)
				case ch == '?':
					re.WriteString(`[^/]`)
				default:
					re.WriteString(regexp.QuoteMeta(string(ch)))
				}
			}
			if i == last {
				re.WriteString(`(?:/.*)?`)
			}
			slash = true
		}
	}
	re.WriteString(`\z`)
	return re.String()
}

func (c codeOwners) Owners(path string) []string {
	for _, line := range slices.Backward(c.rules) {
		if line.pattern.MatchString(path) {
			if len(line.owners) == 0 {
				return nil
			}
			return line.owners
		}
	}
	return nil
}

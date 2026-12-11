// Package setunset provides normalization and wire-protocol recording for database checks.
package setunset

import (
	"os"
	"regexp"
	"strconv"
	"strings"
)

// timestamp is a date and time of day as Postgres and Go write one, with a fraction and a zone or
// without.
var timestamp = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}(?::?\d{2})?)?`)

// hexRun is a run of eight or more lower-case hex digits; normalize replaces one that no letter or
// digit adjoins.
var hexRun = regexp.MustCompile(`[0-9a-f]{8,}`)

// Normalize replaces generated identifier suffixes and quoted hex tokens of at least eight digits
// with <hex>, dates and times with <time>, and the current process's pid inside a single-quoted SQL
// literal with <pid>. SQL comments keep their pid-shaped numbers. Unquoted numbers, including
// migration versions and statement limits, stay unchanged.
func Normalize(text string) string { return normalize(text, os.Getpid()) }

// normalize is Normalize for the process whose pid is pid.
func normalize(text string, pid int) string {
	text = timestamp.ReplaceAllString(text, "<time>")
	text = replaceHexRuns(text)
	if pid > 0 {
		text = replaceQuotedNumber(text, strconv.Itoa(pid), "<pid>")
	}
	return text
}

// replaceHexRuns replaces generated suffixes after underscores and whole quoted hex tokens.
func replaceHexRuns(text string) string {
	var b strings.Builder
	last := 0
	for _, at := range hexRun.FindAllStringIndex(text, -1) {
		if at[0] == 0 || text[at[0]-1] != '_' && text[at[0]-1] != '\'' || at[1] < len(text) && alphanumeric(text[at[1]]) {
			continue
		}
		b.WriteString(text[last:at[0]])
		b.WriteString("<hex>")
		last = at[1]
	}
	if last == 0 {
		return text
	}
	b.WriteString(text[last:])
	return b.String()
}

// replaceQuotedNumber replaces each whole occurrence of number inside a single-quoted SQL literal
// by with. Line comments and nested block comments keep every byte. Double-quoted identifiers and
// the proxy's Go-quoted values open no comment or SQL literal.
func replaceQuotedNumber(text, number, with string) string {
	var b strings.Builder
	last := 0
	for i := 0; i < len(text); {
		switch {
		case strings.HasPrefix(text[i:], "--"):
			i += 2
			for i < len(text) && text[i] != '\n' && text[i] != '\r' {
				i++
			}
		case strings.HasPrefix(text[i:], "/*"):
			i += 2
			for depth := 1; depth > 0 && i < len(text); {
				switch {
				case strings.HasPrefix(text[i:], "/*"):
					depth++
					i += 2
				case strings.HasPrefix(text[i:], "*/"):
					depth--
					i += 2
				default:
					i++
				}
			}
		case text[i] == '\'' || text[i] == '"':
			quote := text[i]
			escaped := quote == '"' || i > 0 && (text[i-1] == 'e' || text[i-1] == 'E')
			from := i + 1
			i++
			for i < len(text) {
				if escaped && text[i] == '\\' {
					i = min(i+2, len(text))
					continue
				}
				if text[i] == quote {
					if i+1 >= len(text) || text[i+1] != quote {
						break
					}
					i++
				}
				i++
			}
			if i == len(text) {
				continue
			}
			end := i
			i++
			if quote != '\'' {
				continue
			}
			for from < end {
				at := strings.Index(text[from:end], number)
				if at < 0 {
					break
				}
				start, to := from+at, from+at+len(number)
				from = to
				if digit(text[start-1]) || to < end && digit(text[to]) {
					continue
				}
				b.WriteString(text[last:start])
				b.WriteString(with)
				last = to
			}
		default:
			i++
		}
	}
	if last == 0 {
		return text
	}
	b.WriteString(text[last:])
	return b.String()
}

func digit(c byte) bool { return '0' <= c && c <= '9' }

func alphanumeric(c byte) bool { return digit(c) || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' }

package textreaders

import (
	"regexp"
	"slices"
	"strings"
)

// accessLine is the access line's message, in any form.
const accessLine = "dispatch: request"

// accessRoot is the start of a route= or path= value that only the server's access line holds:
// one under a root of the server's own routes (/api/, /ws/, /auth/, /debug/), one of its
// probes and its metrics (/healthz, /readyz, /livez, /metrics), or / alone, never a prefix of
// another path, since the daemon's and the listener's lines hold paths under /v1/; each slash may
// be escaped.
const accessRoot = `\\*/(?:(?:api|ws|auth|debug)\\*/|(?:healthz|readyz|livez|metrics)(?:[^-\w]|$)|(?:\\*['"` + "`" + `]|\s|\$(?:[^{(\w]|$)|$))`

// keyStart is what may come before a key of the access line, as the pattern's first group, so the
// key starts where the group ends: the start of a line, any character but -, ., a word character,
// {, a comma, [ or + (after which the key is a flag, a JSON member, a metric's label or a query
// parameter), or a pattern's boundary escape (\b, \B or \A).
const keyStart = `(^|[^-.\w{,\[+]|\\[bBA])`

var (
	// accessRoute matches the access line's route= and path= with a value that accessRoot starts,
	// and route= with the router's own route values, unmatched and refused: either alone reads the
	// request line by its text attributes.
	accessRoute = regexp.MustCompile(keyStart + `(?:(?:route|path)=` + accessRoot + `|route=(?:unmatched|refused)(?:[^-\w]|$))`)
	// accessAttribute matches the access line's method= with an HTTP method and status= with a code
	// or a pattern of one (a digit, a class, a group, a dot, or a class escape such as \d or \S);
	// what a shell ($?) or a format (%d) fills in is none. The daemon's own lines hold such keys
	// too, so they read the request line only on a line that names it (accessLine).
	accessAttribute = regexp.MustCompile(keyStart + `(?:method=(?:GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\b|status=(?:\d|[\[(.]|\\+[dDsSwW]))`)
	// shellDeclaration matches what comes before a key on a line that declares it in a shell
	// (readonly route=/api/...): a variable's value, which names no line.
	shellDeclaration = regexp.MustCompile(`^\s*(?:readonly|local|export|declare)\s+$`)
)

// rawReadOf matches slog's text form of the lines of messages: the msg= key, which starts where the
// pattern's first group ends, not a member of another name (after a pattern's boundary escape, \b,
// \B or \A, it is no member), any run of quotes, backslashes, question marks and dots (a pattern's
// stand-in for the quote), and one of the messages.
func rawReadOf(messages []Message) *regexp.Regexp {
	return regexp.MustCompile(`(^|[^.\w]|\\[bBA])msg=[\\"?.]*(?:` + alternation(messages) + `)`)
}

// rawReads are the offsets in value, a string the code holds, of the key of each raw read of the
// server's text form it holds, in order: on a line of value, each match of rawRead, of accessRoute
// that no shell's declaration comes before, or of accessAttribute on a line that names the access
// line, whose key no captured line holds where test, whether value is a test file's, holds that a
// captured line is a line the test feeds a reader. formatted is whether fmt writes value, whose
// stamp may then be a verb.
func rawReads(rawRead *regexp.Regexp, value string, formatted, test bool) []int {
	stamp := capturedStamp
	if formatted {
		stamp = formattedStamp
	}
	var keys []int
	offset := 0
	for _, line := range strings.Split(value, "\n") {
		var spans [][2]int
		if test {
			spans = capturedSpans(line, stamp)
		}
		take := func(pattern *regexp.Regexp, holds func(key int) bool) {
			for _, match := range pattern.FindAllStringSubmatchIndex(line, -1) {
				key := match[3]
				captured := slices.ContainsFunc(spans, func(span [2]int) bool { return span[0] <= key && key < span[1] })
				if !captured && holds(key) {
					keys = append(keys, offset+key)
				}
			}
		}
		always := func(int) bool { return true }
		take(rawRead, always)
		take(accessRoute, func(key int) bool { return !shellDeclaration.MatchString(line[:key]) })
		if strings.Contains(line, accessLine) {
			take(accessAttribute, always)
		}
		offset += len(line) + 1
	}
	slices.Sort(keys)
	return keys
}
